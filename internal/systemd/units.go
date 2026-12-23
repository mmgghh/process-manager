package systemd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/godbus/dbus/v5"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

// Resolver resolves a process's systemd unit membership.
type Resolver interface {
	Resolve(ctx context.Context, pid int) model.UnitMembership
}

type dbusManager interface {
	GetUnitByPID(ctx context.Context, pid int) (string, error)
	GetServiceMainPID(ctx context.Context, objectPath string) (int, error)
	RestartUnit(ctx context.Context, unit, mode string) error
	Close() error
}

type managerFactory interface {
	System(ctx context.Context) (dbusManager, error)
	User(ctx context.Context) (dbusManager, error)
}

var errNoUnit = errors.New("systemd: no unit for pid")

// NewDBusResolver resolves units through the system bus and the user manager's
// private socket, falling back to labeled cgroup membership when unavailable.
func NewDBusResolver() Resolver {
	return newDBusResolver(realFactory{}, procfs.Root("/proc"))
}

func newDBusResolver(factory managerFactory, root procfs.Root) Resolver {
	if root == "" {
		root = procfs.Root("/proc")
	}
	return &dbusResolver{factory: factory, root: root}
}

type dbusResolver struct {
	factory managerFactory
	root    procfs.Root
}

func (r *dbusResolver) Resolve(ctx context.Context, pid int) model.UnitMembership {
	if ctx != nil && ctx.Err() != nil {
		return model.UnitMembership{State: model.Incomplete, Reason: "cancelled"}
	}
	if pid <= 0 {
		return model.UnitMembership{State: model.Unavailable, Reason: "invalid process id"}
	}

	var systemErr, userErr error
	var systemMembership, userMembership *model.UnitMembership

	system, err := r.factory.System(ctx)
	if err != nil {
		systemErr = err
	} else {
		membership, resolveErr := resolveWithManager(ctx, system, pid, model.UnitManagerSystem)
		_ = system.Close()
		if resolveErr == nil {
			systemMembership = &membership
		} else {
			systemErr = resolveErr
		}
	}

	if ctx != nil && ctx.Err() != nil {
		return model.UnitMembership{State: model.Incomplete, Reason: "cancelled"}
	}
	user, err := r.factory.User(ctx)
	if err != nil {
		userErr = err
	} else {
		membership, resolveErr := resolveWithManager(ctx, user, pid, model.UnitManagerUser)
		_ = user.Close()
		if resolveErr == nil {
			userMembership = &membership
		} else {
			userErr = resolveErr
		}
	}

	// A confirmed service owner wins. Otherwise the user manager is more
	// specific for user-session units, while system manager results cover
	// system services, scopes, and slices.
	if systemMembership != nil && systemMembership.Relationship == model.UnitRelationshipOwner {
		return *systemMembership
	}
	if userMembership != nil && userMembership.Relationship == model.UnitRelationshipOwner {
		return *userMembership
	}
	if userMembership != nil {
		return *userMembership
	}
	if systemMembership != nil {
		return *systemMembership
	}

	prefix := "systemd unavailable; cgroup membership"
	if errors.Is(systemErr, errNoUnit) || errors.Is(userErr, errNoUnit) {
		prefix = "no systemd unit; cgroup membership"
	} else if ctx != nil && ctx.Err() != nil {
		return model.UnitMembership{State: model.Incomplete, Reason: "cancelled"}
	}
	return r.resolveCgroup(ctx, pid, prefix)
}

func resolveWithManager(ctx context.Context, mgr dbusManager, pid int, manager model.UnitManager) (model.UnitMembership, error) {
	path, err := mgr.GetUnitByPID(ctx, pid)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return model.UnitMembership{}, ctx.Err()
		}
		if isNoUnitError(err) {
			return model.UnitMembership{}, errNoUnit
		}
		return model.UnitMembership{}, err
	}
	unit, unitType, ok := parseUnitPath(path)
	if !ok {
		return model.UnitMembership{}, errNoUnit
	}
	membership := model.UnitMembership{
		State:        model.Measured,
		Source:       model.UnitSourceSystemd,
		Manager:      manager,
		Unit:         unit,
		UnitType:     unitType,
		Relationship: model.UnitRelationshipMember,
	}
	if unitType != "service" {
		return membership, nil
	}
	mainPID, err := mgr.GetServiceMainPID(ctx, path)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return model.UnitMembership{}, ctx.Err()
		}
		membership.Reason = "service main pid unavailable"
		return membership, nil
	}
	membership.MainPID = mainPID
	if mainPID == pid {
		membership.Relationship = model.UnitRelationshipOwner
	}
	return membership, nil
}

func isNoUnitError(err error) bool {
	var dbusErr dbus.Error
	if errors.As(err, &dbusErr) {
		switch dbusErr.Name {
		case "org.freedesktop.systemd1.NoSuchProcess",
			"org.freedesktop.systemd1.NoUnitForPID",
			"org.freedesktop.DBus.Error.UnknownObject":
			return true
		}
		if strings.HasSuffix(dbusErr.Name, ".NoSuchProcess") ||
			strings.HasSuffix(dbusErr.Name, ".NoUnitForPID") {
			return true
		}
	}
	return false
}

// NewCgroupFallback constructs a resolver that derives labeled membership
// from /proc/<pid>/cgroup without claiming service ownership. An optional root
// selects a fixture procfs root; the default is /proc.
func NewCgroupFallback(roots ...procfs.Root) Resolver {
	root := procfs.Root("/proc")
	if len(roots) > 0 && roots[0] != "" {
		root = roots[0]
	}
	return &cgroupResolver{root: root}
}

type cgroupResolver struct {
	root procfs.Root
}

func (r *cgroupResolver) Resolve(ctx context.Context, pid int) model.UnitMembership {
	return r.resolve(ctx, pid, "cgroup membership (systemd unavailable)")
}

func (r *dbusResolver) resolveCgroup(ctx context.Context, pid int, prefix string) model.UnitMembership {
	cg := &cgroupResolver{root: r.root}
	return cg.resolve(ctx, pid, prefix)
}

func (r *cgroupResolver) resolve(ctx context.Context, pid int, prefix string) model.UnitMembership {
	if ctx != nil && ctx.Err() != nil {
		return model.UnitMembership{State: model.Incomplete, Reason: "cancelled"}
	}
	if pid <= 0 {
		return model.UnitMembership{State: model.Unavailable, Reason: "invalid process id"}
	}
	data, err := os.ReadFile(r.root.Path(strconv.Itoa(pid), "cgroup"))
	if err != nil {
		state := model.Unavailable
		reason := "cgroup unavailable"
		if os.IsPermission(err) {
			state = model.Denied
			reason = "cgroup permission denied"
		}
		return model.UnitMembership{
			State:        state,
			Reason:       reason,
			Source:       model.UnitSourceCgroup,
			Relationship: model.UnitRelationshipUnknown,
		}
	}
	cgroupPath, ok := parseCgroupPath(data)
	if !ok {
		return model.UnitMembership{
			State:        model.Unavailable,
			Reason:       "cgroup path unavailable",
			Source:       model.UnitSourceCgroup,
			Relationship: model.UnitRelationshipUnknown,
		}
	}
	unit, unitType, ok := unitFromCgroupPath(cgroupPath)
	if !ok {
		return model.UnitMembership{
			State:        model.Unavailable,
			Reason:       prefix + "; no unit in cgroup",
			Source:       model.UnitSourceCgroup,
			Relationship: model.UnitRelationshipMember,
		}
	}
	return model.UnitMembership{
		State:        model.Measured,
		Reason:       prefix,
		Unit:         unit,
		UnitType:     unitType,
		Relationship: model.UnitRelationshipMember,
		Source:       model.UnitSourceCgroup,
	}
}

func parseCgroupPath(data []byte) (string, bool) {
	var fallback string
	hasFallback := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		if parts[0] == "0" && parts[1] == "" {
			return parts[2], true
		}
		if strings.Contains(parts[1], "name=systemd") {
			fallback = parts[2]
			hasFallback = true
		}
	}
	return fallback, hasFallback
}

func unitFromCgroupPath(path string) (string, string, bool) {
	path = strings.TrimSpace(path)
	if path == "" || path == "/" {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		part := parts[i]
		if part == "" {
			continue
		}
		if idx := strings.LastIndex(part, "."); idx > 0 && idx < len(part)-1 {
			ext := part[idx+1:]
			if isUnitType(ext) {
				return part, ext, true
			}
		}
	}
	return "", "", false
}

func isUnitType(ext string) bool {
	switch ext {
	case "service", "scope", "slice", "socket", "mount", "swap",
		"target", "path", "timer", "automount", "device":
		return true
	default:
		return false
	}
}

const unitObjectPathPrefix = "/org/freedesktop/systemd1/unit/"

func parseUnitPath(path string) (string, string, bool) {
	if !strings.HasPrefix(path, unitObjectPathPrefix) {
		return "", "", false
	}
	raw := strings.TrimPrefix(path, unitObjectPathPrefix)
	if raw == "" || strings.Contains(raw, "/") {
		return "", "", false
	}
	unit := decodeUnitComponent(raw)
	if unit == "" {
		return "", "", false
	}
	unitType := ""
	if idx := strings.LastIndex(unit, "."); idx > 0 && idx < len(unit)-1 {
		unitType = unit[idx+1:]
	}
	return unit, unitType, true
}

func decodeUnitComponent(raw string) string {
	var out []byte
	for i := 0; i < len(raw); i++ {
		if raw[i] == '_' && i+2 < len(raw) {
			value, err := strconv.ParseUint(raw[i+1:i+3], 16, 8)
			if err == nil {
				out = append(out, byte(value))
				i += 2
				continue
			}
		}
		out = append(out, raw[i])
	}
	return string(out)
}

type realFactory struct{}

func (realFactory) System(ctx context.Context) (dbusManager, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	conn, err := dbus.SystemBusPrivate()
	if err != nil {
		return nil, errors.New("systemd: system bus unavailable")
	}
	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()
		return nil, errors.New("systemd: system bus authentication failed")
	}
	if err := conn.Hello(); err != nil {
		_ = conn.Close()
		return nil, errors.New("systemd: system bus hello failed")
	}
	return &connManager{conn: conn}, nil
}

func (realFactory) User(ctx context.Context) (dbusManager, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	path, ok := userManagerSocketPath()
	if !ok {
		return nil, errors.New("systemd: user manager socket unavailable")
	}
	conn, err := dbus.Dial("unix:path=" + path)
	if err != nil {
		return nil, errors.New("systemd: user manager connection failed")
	}
	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()
		return nil, errors.New("systemd: user manager authentication failed")
	}
	// The user manager's private socket is a direct peer connection, not a
	// message bus, so no Hello call is sent here.
	return &connManager{conn: conn}, nil
}

func userManagerSocketPath() (string, bool) {
	candidates := make([]string, 0, 2)
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		candidates = append(candidates, filepath.Join(dir, "systemd", "private"))
	}
	candidates = append(candidates, filepath.Join("/run/user", strconv.Itoa(os.Geteuid()), "systemd", "private"))
	for _, candidate := range candidates {
		info, err := os.Lstat(candidate)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSocket != 0 {
			return candidate, true
		}
	}
	return "", false
}

type connManager struct {
	conn *dbus.Conn
}

func (m *connManager) GetUnitByPID(ctx context.Context, pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("systemd: invalid pid")
	}
	var path dbus.ObjectPath
	call := m.conn.Object("org.freedesktop.systemd1", dbus.ObjectPath("/org/freedesktop/systemd1")).
		CallWithContext(ctx, "org.freedesktop.systemd1.Manager.GetUnitByPID", 0, uint32(pid))
	if call.Err != nil {
		return "", call.Err
	}
	if err := call.Store(&path); err != nil {
		return "", err
	}
	return string(path), nil
}

func (m *connManager) GetServiceMainPID(ctx context.Context, objectPath string) (int, error) {
	var variant dbus.Variant
	call := m.conn.Object("org.freedesktop.systemd1", dbus.ObjectPath(objectPath)).
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0,
			"org.freedesktop.systemd1.Service", "MainPID")
	if call.Err != nil {
		return 0, call.Err
	}
	if err := call.Store(&variant); err != nil {
		return 0, err
	}
	switch value := variant.Value().(type) {
	case uint32:
		return int(value), nil
	case int32:
		return int(value), nil
	case uint64:
		if value > uint64(^uint(0)>>1) {
			return 0, errors.New("systemd: invalid main pid")
		}
		return int(value), nil
	case int:
		return value, nil
	default:
		return 0, errors.New("systemd: invalid main pid property")
	}
}

func (m *connManager) RestartUnit(ctx context.Context, unit, mode string) error {
	if !model.ValidServiceUnitName(unit) {
		return errors.New("systemd: invalid unit name")
	}
	if mode != restartModeReplace {
		return errors.New("systemd: invalid restart mode")
	}
	call := m.conn.Object("org.freedesktop.systemd1", dbus.ObjectPath("/org/freedesktop/systemd1")).
		CallWithContext(ctx, "org.freedesktop.systemd1.Manager.RestartUnit", 0, unit, mode)
	if call.Err != nil {
		return call.Err
	}
	var job dbus.ObjectPath
	if err := call.Store(&job); err != nil {
		return err
	}
	return nil
}

func (m *connManager) Close() error {
	if m == nil || m.conn == nil {
		return nil
	}
	return m.conn.Close()
}
