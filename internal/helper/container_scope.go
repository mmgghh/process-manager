package helper

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"syscall"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/sockets"
)

type engineSocketIdentity struct {
	path    string
	mode    os.FileMode
	dev     uint64
	ino     uint64
	hasStat bool
}

func (id engineSocketIdentity) same(other engineSocketIdentity) bool {
	if id.path != other.path || other.mode&os.ModeSocket == 0 || other.mode&os.ModeSymlink != 0 {
		return false
	}
	if id.hasStat && other.hasStat {
		return id.dev == other.dev && id.ino == other.ino && other.ino != 0
	}
	return id.mode == other.mode
}

func statEngineSocket(deps Deps, path string) (engineSocketIdentity, *access.RemoteError) {
	info, err := deps.Lstat(path)
	if err != nil {
		return engineSocketIdentity{}, &access.RemoteError{Code: access.CodeOutOfScope, Message: "engine socket unavailable"}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return engineSocketIdentity{}, &access.RemoteError{Code: access.CodeOutOfScope, Message: "engine socket must not be a symlink"}
	}
	if info.Mode()&os.ModeSocket == 0 {
		return engineSocketIdentity{}, &access.RemoteError{Code: access.CodeOutOfScope, Message: "engine socket is not a unix socket"}
	}
	id := engineSocketIdentity{path: path, mode: info.Mode()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		id.hasStat = true
		id.dev = uint64(st.Dev)
		id.ino = st.Ino
	}
	return id, nil
}

func defaultDockerFactory(engine model.DockerEngine) DockerClient {
	return docker.NewClient(engine)
}

func (s *session) openContainerScope(ctx context.Context, requested *model.ContainerScope) *access.RemoteError {
	if requested == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid scope request"}
	}
	scope := *requested
	if err := scope.Validate(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid container scope"}
	}
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	engineID, rerr := statEngineSocket(s.deps, scope.EngineSocket)
	if rerr != nil {
		return rerr
	}
	engine := model.DockerEngine{SocketPath: scope.EngineSocket}
	client := s.deps.DockerFactory(engine)
	if client == nil {
		return &access.RemoteError{Code: access.CodeUnavailable, Message: "container engine unavailable"}
	}
	cleanupClient := true
	var pidFD PidFD
	var netnsFD = -1
	cleanupFDs := func() {
		if pidFD != nil {
			_ = pidFD.Close()
			pidFD = nil
		}
		if netnsFD >= 0 && s.deps.CloseFD != nil {
			_ = s.deps.CloseFD(netnsFD)
			netnsFD = -1
		}
		if cleanupClient && client != nil {
			client.Close()
			cleanupClient = false
		}
	}
	defer cleanupFDs()

	container := client.Container(ctx, scope.ContainerID)
	if container.DataState != model.Measured {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container unavailable"}
	}
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	if rerr := validateContainerFields(container, scope); rerr != nil {
		return rerr
	}
	if strings.TrimSpace(container.State) != "" && !strings.EqualFold(container.State, "running") {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container is not running"}
	}
	// Verify the init process binding against trusted procfs and pin a pidfd
	// before opening the network namespace to prevent PID-reuse races.
	live, err := s.liveProcessID(scope.InitProcess.PID)
	if err != nil || live != scope.InitProcess {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container init process mismatch"}
	}
	pidFD, err = s.deps.OpenPidFD(scope.InitProcess.PID)
	if err != nil || pidFD == nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container init process unavailable"}
	}
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container init process exited"}
	}
	live, err = s.liveProcessID(scope.InitProcess.PID)
	if err != nil || live != scope.InitProcess {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container init process changed"}
	}
	if rerr := s.verifyContainerCgroup(container, scope); rerr != nil {
		return rerr
	}
	fd, inode, err := s.deps.OpenNetNS(scope.InitProcess.PID)
	if err != nil || fd < 0 {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container network namespace unavailable"}
	}
	netnsFD = fd
	if inode == 0 || inode != scope.NetNSInode {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container network namespace mismatch"}
	}
	if container.NetNSInode != 0 && container.NetNSInode != scope.NetNSInode {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container network namespace mismatch"}
	}
	// Revalidate all identities immediately before publishing session state.
	if rerr := s.revalidateOpenedContainer(ctx, client, container, scope, engineID, pidFD); rerr != nil {
		return rerr
	}
	s.docker = client
	s.engine = engineID
	s.containerScope = scope
	s.pidFD = pidFD
	s.procID = scope.InitProcess
	s.netnsFD = netnsFD
	s.netnsInode = inode
	s.containerInited = true
	cleanupClient = false
	pidFD = nil
	netnsFD = -1
	return nil
}

func validateContainerFields(container model.Container, scope model.ContainerScope) *access.RemoteError {
	if !strings.EqualFold(container.ID, scope.ContainerID) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container identity mismatch"}
	}
	if container.StartedAt.IsZero() || !container.StartedAt.Equal(scope.StartedAt) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container start time mismatch"}
	}
	if container.HostPID != scope.InitProcess.PID || container.HostPID <= 0 {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container init process mismatch"}
	}
	if container.CgroupID != 0 && container.CgroupID != scope.CgroupID {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container cgroup mismatch"}
	}
	if container.NetNSInode != 0 && container.NetNSInode != scope.NetNSInode {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container network namespace mismatch"}
	}
	return nil
}

func (s *session) verifyContainerCgroup(container model.Container, scope model.ContainerScope) *access.RemoteError {
	if container.CgroupID != 0 {
		if container.CgroupID != scope.CgroupID {
			return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container cgroup mismatch"}
		}
		return nil
	}
	resolved, err := s.deps.ResolveCgroupID(s.root, scope.InitProcess.PID)
	if err != nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container cgroup unavailable"}
	}
	if resolved != scope.CgroupID {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container cgroup mismatch"}
	}
	return nil
}

func (s *session) revalidateOpenedContainer(ctx context.Context, client DockerClient, first model.Container, scope model.ContainerScope, engineID engineSocketIdentity, pidFD PidFD) *access.RemoteError {
	if pidFD == nil || pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container init process exited"}
	}
	if live, err := s.liveProcessID(scope.InitProcess.PID); err != nil || live != scope.InitProcess {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container init process changed"}
	}
	if currentEngine, rerr := statEngineSocket(s.deps, scope.EngineSocket); rerr != nil || !engineID.same(currentEngine) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "engine socket identity changed"}
	}
	if rerr := validateContainerFields(first, scope); rerr != nil {
		return rerr
	}
	if strings.TrimSpace(first.State) != "" && !strings.EqualFold(first.State, "running") {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container is not running"}
	}
	if rerr := s.verifyContainerCgroup(first, scope); rerr != nil {
		return rerr
	}
	again := client.Container(ctx, scope.ContainerID)
	if again.DataState != model.Measured {
		return &access.RemoteError{Code: access.CodeUnavailable, Message: "container engine unavailable"}
	}
	if rerr := validateContainerFields(again, scope); rerr != nil {
		return rerr
	}
	if strings.TrimSpace(again.State) != "" && !strings.EqualFold(again.State, "running") {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container is not running"}
	}
	if rerr := s.verifyContainerCgroup(again, scope); rerr != nil {
		return rerr
	}
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container init process exited"}
	}
	return nil
}

func (s *session) validateContainerIdentity(ctx context.Context) (model.Container, *access.RemoteError) {
	if s.docker == nil {
		return model.Container{}, s.terminateSession("container unavailable")
	}
	if s.pidFD == nil || s.pidFD.Exited() {
		return model.Container{}, s.terminateSession("container init process exited")
	}
	if live, err := s.liveProcessID(s.containerScope.InitProcess.PID); err != nil || live != s.containerScope.InitProcess {
		return model.Container{}, s.terminateSession("container init process changed")
	}
	currentEngine, rerr := statEngineSocket(s.deps, s.containerScope.EngineSocket)
	if rerr != nil || !s.engine.same(currentEngine) {
		return model.Container{}, s.terminateSession("engine socket identity changed")
	}
	container := s.docker.Container(ctx, s.containerScope.ContainerID)
	if container.DataState != model.Measured {
		return model.Container{}, &access.RemoteError{Code: access.CodeUnavailable, Message: "container engine unavailable"}
	}
	if rerr := validateContainerFields(container, s.containerScope); rerr != nil {
		return model.Container{}, s.terminateSession("container identity changed")
	}
	if strings.TrimSpace(container.State) != "" && !strings.EqualFold(container.State, "running") {
		return model.Container{}, s.terminateSession("container is not running")
	}
	if container.CgroupID != 0 {
		if container.CgroupID != s.containerScope.CgroupID {
			return model.Container{}, s.terminateSession("container cgroup changed")
		}
	} else if rerr := s.verifyContainerCgroup(container, s.containerScope); rerr != nil {
		return model.Container{}, s.terminateSession("container cgroup changed")
	}
	if container.NetNSInode != 0 && container.NetNSInode != s.containerScope.NetNSInode {
		return model.Container{}, s.terminateSession("container network namespace changed")
	}
	if s.pidFD.Exited() {
		return model.Container{}, s.terminateSession("container init process exited")
	}
	if live, err := s.liveProcessID(s.containerScope.InitProcess.PID); err != nil || live != s.containerScope.InitProcess {
		return model.Container{}, s.terminateSession("container init process changed")
	}
	return container, nil
}

func (s *session) containerScopedSockets(ctx context.Context) (model.SocketSnapshot, model.OwnerMap, *access.RemoteError) {
	if s.netnsFD < 0 || s.netnsInode == 0 {
		return model.SocketSnapshot{}, nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "network namespace unavailable"}
	}
	var snap model.SocketSnapshot
	var dumpErr error
	err := s.deps.WithNetNS(s.netnsFD, func() error {
		snap, dumpErr = s.deps.DumpSockets(ctx)
		return dumpErr
	})
	if err != nil || dumpErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return model.SocketSnapshot{}, nil, &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
		}
		return model.SocketSnapshot{}, nil, &access.RemoteError{Code: access.CodeUnavailable, Message: "socket dump unavailable"}
	}
	if snap.NetNSInode != s.netnsInode {
		return model.SocketSnapshot{}, nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "network namespace mismatch"}
	}
	filtered := model.SocketSnapshot{
		State:      snap.State,
		Reason:     snap.Reason,
		ObservedAt: snap.ObservedAt,
		Age:        snap.Age,
		NetNSInode: s.netnsInode,
		Sockets:    make([]model.Socket, 0),
	}
	for _, sock := range snap.Sockets {
		if sock.ID.NetNSInode == s.netnsInode {
			filtered.Sockets = append(filtered.Sockets, sock)
		}
	}
	allOwners := s.deps.Owners(s.root, filtered, sockets.OwnerFilter{})
	owners := make(model.OwnerMap)
	for _, sock := range filtered.Sockets {
		if list, ok := allOwners[sock.ID]; ok && len(list) > 0 {
			owners[sock.ID] = append([]model.ProcessID(nil), list...)
		}
	}
	return filtered, owners, nil
}

func (s *session) handleContainer(ctx context.Context, method string, params json.RawMessage) (any, *access.RemoteError) {
	switch method {
	case access.MethodContainer, access.MethodSockets:
		if rerr := decodeNoParams(params); rerr != nil {
			return nil, rerr
		}
	case access.MethodCaptureStart:
		if rerr := validateCaptureParams(params); rerr != nil {
			return nil, rerr
		}
	case access.MethodCaptureStop:
		if rerr := decodeNoParams(params); rerr != nil {
			return nil, rerr
		}
	default:
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "method not allowed for scope"}
	}
	if err := ctx.Err(); err != nil {
		return nil, &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	switch method {
	case access.MethodContainer:
		container, rerr := s.validateContainerIdentity(ctx)
		if rerr != nil {
			return nil, rerr
		}
		return model.ContainerSnapshot{
			State:      container.DataState,
			ObservedAt: s.now(),
			Engine:     model.DockerEngine{SocketPath: s.containerScope.EngineSocket},
			Containers: []model.Container{container},
		}, nil
	case access.MethodSockets:
		if _, rerr := s.validateContainerIdentity(ctx); rerr != nil {
			return nil, rerr
		}
		snap, owners, rerr := s.containerScopedSockets(ctx)
		if rerr != nil {
			return nil, rerr
		}
		if _, rerr := s.validateContainerIdentity(ctx); rerr != nil {
			return nil, rerr
		}
		return access.SocketResult{Snapshot: snap, Owners: owners}, nil
	case access.MethodCaptureStart:
		if _, rerr := s.validateContainerIdentity(ctx); rerr != nil {
			return nil, rerr
		}
		return s.handleCaptureStart(ctx, params)
	case access.MethodCaptureStop:
		return s.handleCaptureStop(params)
	default:
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "method not allowed for scope"}
	}
}
