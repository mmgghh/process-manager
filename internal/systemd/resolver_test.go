package systemd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

type fakeManager struct {
	unitPath  string
	unitErr   error
	mainPID   int
	mainErr   error
	getCalls  int
	mainCalls int
	closed    bool
	lastPID   int
	lastPath  string
}

func (m *fakeManager) GetUnitByPID(ctx context.Context, pid int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.getCalls++
	m.lastPID = pid
	if m.unitErr != nil {
		return "", m.unitErr
	}
	return m.unitPath, nil
}

func (m *fakeManager) GetServiceMainPID(ctx context.Context, objectPath string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mainCalls++
	m.lastPath = objectPath
	if m.mainErr != nil {
		return 0, m.mainErr
	}
	return m.mainPID, nil
}

func (m *fakeManager) RestartUnit(ctx context.Context, unit, mode string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (m *fakeManager) Close() error {
	m.closed = true
	return nil
}

type fakeFactory struct {
	system      *fakeManager
	user        *fakeManager
	systemErr   error
	userErr     error
	systemCalls int
	userCalls   int
}

func (f *fakeFactory) System(ctx context.Context) (dbusManager, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.systemCalls++
	if f.systemErr != nil {
		return nil, f.systemErr
	}
	return f.system, nil
}

func (f *fakeFactory) User(ctx context.Context) (dbusManager, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.userCalls++
	if f.userErr != nil {
		return nil, f.userErr
	}
	return f.user, nil
}

func noSuchProcessError() error {
	return dbus.Error{Name: "org.freedesktop.systemd1.NoSuchProcess"}
}

func TestGetUnitByPIDQueriesSystemAndUserManagers(t *testing.T) {
	system := &fakeManager{unitErr: noSuchProcessError()}
	user := &fakeManager{unitPath: "/org/freedesktop/systemd1/unit/nginx_2eservice", mainPID: 4321}
	factory := &fakeFactory{system: system, user: user}
	resolver := newDBusResolver(factory, procfs.Root("testdata/proc"))

	got := resolver.Resolve(context.Background(), 4321)
	if got.State != model.Measured {
		t.Fatalf("state = %v (%s), want Measured", got.State, got.Reason)
	}
	if got.Source != model.UnitSourceSystemd {
		t.Errorf("source = %q, want systemd", got.Source)
	}
	if got.Manager != model.UnitManagerUser {
		t.Errorf("manager = %q, want user", got.Manager)
	}
	if got.Unit != "nginx.service" || got.UnitType != "service" {
		t.Errorf("unit/type = %q/%q, want nginx.service/service", got.Unit, got.UnitType)
	}
	if got.Relationship != model.UnitRelationshipOwner || got.MainPID != 4321 {
		t.Errorf("relationship/mainPID = %q/%d, want owner/4321", got.Relationship, got.MainPID)
	}
	if factory.systemCalls != 1 || factory.userCalls != 1 {
		t.Errorf("factory calls system=%d user=%d, want 1/1", factory.systemCalls, factory.userCalls)
	}
	if system.getCalls != 1 || system.lastPID != 4321 {
		t.Errorf("system GetUnitByPID calls=%d pid=%d, want 1/4321", system.getCalls, system.lastPID)
	}
	if user.getCalls != 1 || user.lastPID != 4321 {
		t.Errorf("user GetUnitByPID calls=%d pid=%d, want 1/4321", user.getCalls, user.lastPID)
	}
	if user.mainCalls != 1 || user.lastPath != user.unitPath {
		t.Errorf("user MainPID calls=%d path=%q", user.mainCalls, user.lastPath)
	}
	if !system.closed || !user.closed {
		t.Errorf("DBus manager connections not closed: system=%v user=%v", system.closed, user.closed)
	}
}

func TestResolverTagsUserManagerMembership(t *testing.T) {
	system := &fakeManager{unitErr: noSuchProcessError()}
	user := &fakeManager{unitPath: "/org/freedesktop/systemd1/unit/session_2d1_2escope", mainPID: 4321}
	resolver := newDBusResolver(&fakeFactory{system: system, user: user}, procfs.Root("testdata/proc"))

	got := resolver.Resolve(context.Background(), 4321)
	if got.State != model.Measured || got.Source != model.UnitSourceSystemd {
		t.Fatalf("state/source = %v/%q (%s), want Measured/systemd", got.State, got.Source, got.Reason)
	}
	if got.Manager != model.UnitManagerUser {
		t.Errorf("manager = %q, want user", got.Manager)
	}
	if got.Unit != "session-1.scope" || got.UnitType != "scope" {
		t.Errorf("unit/type = %q/%q, want session-1.scope/scope", got.Unit, got.UnitType)
	}
	if got.Relationship != model.UnitRelationshipMember {
		t.Errorf("relationship = %q, want member", got.Relationship)
	}
}

func TestUnitOwnerOnlyWhenMainPIDMatches(t *testing.T) {
	cases := []struct {
		name     string
		mainPID  int
		mainErr  error
		wantRel  model.UnitRelationship
		wantMain int
	}{
		{name: "matching main pid", mainPID: 123, wantRel: model.UnitRelationshipOwner, wantMain: 123},
		{name: "different main pid", mainPID: 456, wantRel: model.UnitRelationshipMember, wantMain: 456},
		{name: "main pid unavailable", mainErr: errors.New("property denied"), wantRel: model.UnitRelationshipMember, wantMain: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			system := &fakeManager{
				unitPath: "/org/freedesktop/systemd1/unit/worker_2eservice",
				mainPID:  tc.mainPID,
				mainErr:  tc.mainErr,
			}
			user := &fakeManager{unitErr: noSuchProcessError()}
			resolver := newDBusResolver(&fakeFactory{system: system, user: user}, procfs.Root("testdata/proc"))
			got := resolver.Resolve(context.Background(), 123)
			if got.Unit != "worker.service" || got.UnitType != "service" {
				t.Errorf("unit = %q/%q, want worker.service/service", got.Unit, got.UnitType)
			}
			if got.Relationship != tc.wantRel {
				t.Errorf("relationship = %q, want %q", got.Relationship, tc.wantRel)
			}
			if got.MainPID != tc.wantMain {
				t.Errorf("MainPID = %d, want %d", got.MainPID, tc.wantMain)
			}
			if got.Source != model.UnitSourceSystemd || got.State != model.Measured {
				t.Errorf("source/state = %q/%v (%s)", got.Source, got.State, got.Reason)
			}
			if got.Manager != model.UnitManagerSystem {
				t.Errorf("manager = %q, want system", got.Manager)
			}
			if got.Relationship == model.UnitRelationshipOwner && got.MainPID != 123 {
				t.Error("owner relationship without matching MainPID")
			}
		})
	}
}

func TestScopeAndSliceAreMembershipNotServiceOwnership(t *testing.T) {
	cases := []struct {
		path     string
		unit     string
		unitType string
	}{
		{"/org/freedesktop/systemd1/unit/session_2d1_2escope", "session-1.scope", "scope"},
		{"/org/freedesktop/systemd1/unit/app_2eslice", "app.slice", "slice"},
		{"/org/freedesktop/systemd1/unit/docker_2dabc_2escope", "docker-abc.scope", "scope"},
	}
	for _, tc := range cases {
		t.Run(tc.unit, func(t *testing.T) {
			system := &fakeManager{unitPath: tc.path, mainPID: 123}
			user := &fakeManager{unitErr: noSuchProcessError()}
			resolver := newDBusResolver(&fakeFactory{system: system, user: user}, procfs.Root("testdata/proc"))
			got := resolver.Resolve(context.Background(), 123)
			if got.Unit != tc.unit || got.UnitType != tc.unitType {
				t.Errorf("unit = %q/%q, want %q/%q", got.Unit, got.UnitType, tc.unit, tc.unitType)
			}
			if got.Relationship != model.UnitRelationshipMember {
				t.Errorf("relationship = %q, want member for %s", got.Relationship, tc.unitType)
			}
			if got.Manager != model.UnitManagerSystem {
				t.Errorf("manager = %q, want system", got.Manager)
			}
			if system.mainCalls != 0 {
				t.Errorf("MainPID queried %d times on non-service unit", system.mainCalls)
			}
			if got.MainPID != 0 {
				t.Errorf("MainPID = %d, want 0 for membership-only unit", got.MainPID)
			}
		})
	}
}

func TestSystemdUnavailableFallsBackToCgroupLabel(t *testing.T) {
	factory := &fakeFactory{
		systemErr: errors.New("system bus unavailable"),
		userErr:   errors.New("user manager socket missing"),
	}
	resolver := newDBusResolver(factory, procfs.Root("testdata/proc"))
	got := resolver.Resolve(context.Background(), 100)
	if got.State != model.Measured {
		t.Fatalf("fallback state = %v (%s), want Measured cgroup membership", got.State, got.Reason)
	}
	if got.Source != model.UnitSourceCgroup {
		t.Errorf("fallback source = %q, want cgroup", got.Source)
	}
	if got.Unit != "demo.service" || got.UnitType != "service" {
		t.Errorf("fallback unit/type = %q/%q, want demo.service/service", got.Unit, got.UnitType)
	}
	if got.Relationship != model.UnitRelationshipMember {
		t.Errorf("cgroup fallback relationship = %q, want member (not confirmed owner)", got.Relationship)
	}
	if got.Manager != "" {
		t.Errorf("cgroup fallback manager = %q, want empty when no manager identified", got.Manager)
	}
	lower := strings.ToLower(got.Reason)
	if !strings.Contains(lower, "cgroup") || !strings.Contains(lower, "systemd") {
		t.Errorf("fallback reason = %q, want explicit systemd/cgroup label", got.Reason)
	}
	if factory.systemCalls != 1 || factory.userCalls != 1 {
		t.Errorf("factory calls system=%d user=%d, want both attempted", factory.systemCalls, factory.userCalls)
	}

	direct := NewCgroupFallback(procfs.Root("testdata/proc")).Resolve(context.Background(), 100)
	if direct.Source != model.UnitSourceCgroup || direct.Unit != "demo.service" || direct.Relationship != model.UnitRelationshipMember {
		t.Errorf("direct cgroup fallback = %+v", direct)
	}
	if direct.Manager != "" {
		t.Errorf("direct cgroup fallback manager = %q, want empty", direct.Manager)
	}
}

func TestSystemdResolverPropagatesNoUnitIntoLabeledFallback(t *testing.T) {
	system := &fakeManager{unitErr: noSuchProcessError()}
	user := &fakeManager{unitErr: noSuchProcessError()}
	resolver := newDBusResolver(&fakeFactory{system: system, user: user}, procfs.Root("testdata/proc"))
	got := resolver.Resolve(context.Background(), 100)
	if got.Source != model.UnitSourceCgroup || got.Relationship == model.UnitRelationshipOwner {
		t.Errorf("no-unit fallback = %+v", got)
	}
	if got.Manager != "" {
		t.Errorf("no-unit fallback manager = %q, want empty", got.Manager)
	}
	if !strings.Contains(strings.ToLower(got.Reason), "cgroup") {
		t.Errorf("no-unit fallback reason = %q, want cgroup label", got.Reason)
	}
}

func TestResolveRejectsInvalidPIDAndCanceledContext(t *testing.T) {
	resolver := NewCgroupFallback(procfs.Root("testdata/proc"))
	if got := resolver.Resolve(context.Background(), 0); got.State != model.Unavailable || got.Reason == "" {
		t.Errorf("pid 0 resolve = %+v, want Unavailable with reason", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := resolver.Resolve(ctx, 100); got.State != model.Incomplete || got.Reason == "" {
		t.Errorf("canceled resolve = %+v, want Incomplete with reason", got)
	}
}
