package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/processctl"
	"github.com/mmgghh/process-manager/internal/systemd"
)

const (
	actionSessionTTL         = 2 * time.Minute
	actionSessionIdleTimeout = 15 * time.Second
)

var _ action.PIDFD = PidFD(nil)

func (s *session) openActionScope(ctx context.Context, requested *model.ActionRequest) *access.RemoteError {
	if requested == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if err := requested.ValidateHelper(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	switch requested.Kind {
	case model.ActionSignalProcess:
		if requested.Process == nil {
			return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
		}
		return s.openProcessActionScope(ctx, requested.Process)
	case model.ActionRestartUnit:
		if requested.Unit == nil {
			return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
		}
		return s.openUnitActionScope(ctx, requested.Unit)
	case model.ActionRestartContainer:
		if requested.Container == nil {
			return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
		}
		return s.openContainerActionScope(ctx, requested.Container)
	default:
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "action unavailable"}
	}
}

func (s *session) openProcessActionScope(ctx context.Context, requested *model.ProcessTarget) *access.RemoteError {
	if requested == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	target := *requested
	if err := target.Validate(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	pidFD, err := s.deps.OpenPidFD(target.Process.PID)
	if err != nil || pidFD == nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process unavailable"}
	}
	cleanup := true
	defer func() {
		if cleanup && pidFD != nil {
			_ = pidFD.Close()
		}
	}()
	if rerr := s.validateActionTarget(target, pidFD); rerr != nil {
		return rerr
	}
	// Re-read after pinning the pidfd to close the open/validate race.
	if rerr := s.validateActionTarget(target, pidFD); rerr != nil {
		return rerr
	}
	s.mu.Lock()
	s.procID = target.Process
	s.pidFD = pidFD
	s.actionTarget = &target
	s.mu.Unlock()
	cleanup = false
	return nil
}

func (s *session) openUnitActionScope(ctx context.Context, requested *model.UnitTarget) *access.RemoteError {
	if requested == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	target := *requested
	if target.Manager != model.UnitManagerSystem {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "unit manager out of scope"}
	}
	if err := target.Validate(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	pidFD, err := s.deps.OpenPidFD(target.MainProcess.PID)
	if err != nil || pidFD == nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process unavailable"}
	}
	cleanup := true
	defer func() {
		if cleanup && pidFD != nil {
			_ = pidFD.Close()
		}
	}()
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process already exited"}
	}
	live, err := s.liveProcessID(target.MainProcess.PID)
	if err != nil || !live.Equal(target.MainProcess) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity mismatch"}
	}
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	live, err = s.liveProcessID(target.MainProcess.PID)
	if err != nil || !live.Equal(target.MainProcess) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity changed"}
	}
	restarter := s.deps.UnitActionRestarter()
	if restarter == nil {
		return &access.RemoteError{Code: access.CodeUnavailable, Message: "unit restarter unavailable"}
	}
	verification := restarter.VerifyService(ctx, target)
	if verification.State != model.Measured {
		return unitActionVerificationError(ctx, verification)
	}
	if ctx.Err() != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	live, err = s.liveProcessID(target.MainProcess.PID)
	if err != nil || !live.Equal(target.MainProcess) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity changed"}
	}
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	s.mu.Lock()
	s.procID = target.MainProcess
	s.pidFD = pidFD
	s.actionUnitTarget = &target
	s.unitRestarter = restarter
	s.mu.Unlock()
	cleanup = false
	return nil
}

func unitActionVerificationError(ctx context.Context, verification systemd.ServiceVerification) *access.RemoteError {
	if verification.State == model.Incomplete && verification.Reason == "cancelled" ||
		(ctx != nil && ctx.Err() != nil) {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	switch verification.State {
	case model.Denied:
		switch verification.Reason {
		case "unit mismatch":
			return &access.RemoteError{Code: access.CodeOutOfScope, Message: "unit mismatch"}
		case "main pid mismatch":
			return &access.RemoteError{Code: access.CodeOutOfScope, Message: "main process mismatch"}
		case "permission denied":
			return &access.RemoteError{Code: access.CodeOutOfScope, Message: "unit permission denied"}
		default:
			return &access.RemoteError{Code: access.CodeOutOfScope, Message: "unit verification failed"}
		}
	case model.Unavailable:
		if verification.Reason == "systemd unavailable" {
			return &access.RemoteError{Code: access.CodeUnavailable, Message: "unit service unavailable"}
		}
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "unit unavailable"}
	case model.Exited:
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	case model.Incomplete:
		return &access.RemoteError{Code: access.CodeUnavailable, Message: "unit verification unavailable"}
	default:
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "unit verification failed"}
	}
}

func validActionEngineSocketPath(path string) bool {
	if path == "" || strings.TrimSpace(path) == "" || !strings.HasPrefix(path, "/") {
		return false
	}
	if strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return false
	}
	return filepath.Clean(path) == path
}

func (s *session) openContainerActionScope(ctx context.Context, requested *model.ContainerTarget) *access.RemoteError {
	if requested == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	target := *requested
	if !validActionEngineSocketPath(target.EngineSocket) {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if err := target.Validate(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if target.InitProcess == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	engineID, rerr := statEngineSocket(s.deps, target.EngineSocket)
	if rerr != nil {
		return rerr
	}
	engine := model.DockerEngine{SocketPath: target.EngineSocket}
	client := s.deps.DockerFactory(engine)
	if client == nil {
		return &access.RemoteError{Code: access.CodeUnavailable, Message: "container engine unavailable"}
	}
	cleanupClient := true
	var pidFD PidFD
	defer func() {
		if pidFD != nil {
			_ = pidFD.Close()
		}
		if cleanupClient && client != nil {
			client.Close()
		}
	}()

	container := client.Container(ctx, target.ContainerID)
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	if container.DataState != model.Measured {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "container unavailable"}
	}
	resolved, state, reason, ok := docker.ResolveActionInspect(container, target)
	if !ok {
		if !state.Valid() {
			state = model.Incomplete
		}
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: reason}
	}
	target = resolved

	fd, err := s.deps.OpenPidFD(target.InitProcess.PID)
	if err != nil || fd == nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process unavailable"}
	}
	pidFD = fd
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process already exited"}
	}
	live, err := s.liveProcessID(target.InitProcess.PID)
	if err != nil || !live.Equal(*target.InitProcess) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity mismatch"}
	}
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	currentEngine, rerr := statEngineSocket(s.deps, target.EngineSocket)
	if rerr != nil || !engineID.same(currentEngine) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "engine socket identity changed"}
	}
	live, err = s.liveProcessID(target.InitProcess.PID)
	if err != nil || !live.Equal(*target.InitProcess) {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity changed"}
	}
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}

	s.mu.Lock()
	s.docker = client
	s.engine = engineID
	s.procID = *target.InitProcess
	s.pidFD = pidFD
	s.actionContainerTarget = &target
	s.mu.Unlock()
	cleanupClient = false
	pidFD = nil
	return nil
}

func (s *session) validateActionTarget(target model.ProcessTarget, fd PidFD) *access.RemoteError {
	if fd == nil || fd.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	live, err := s.liveProcessID(target.Process.PID)
	if err != nil || live != target.Process {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity mismatch"}
	}
	uid, state, _ := processctl.ReadEffectiveUID(s.root, target.Process.PID)
	if state != model.Measured {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process uid unavailable"}
	}
	if uid != target.UID {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process uid mismatch"}
	}
	if fd.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	return nil
}

func (s *session) revalidatePinnedActionProcess(expected model.ProcessID, fd PidFD) (model.DataState, string, bool) {
	if fd == nil {
		return model.Incomplete, "pidfd unavailable", false
	}
	if fd.Exited() {
		return model.Exited, "process exited", false
	}
	bootID, err := s.root.ReadBootID()
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return model.Denied, "boot id permission denied", false
		}
		return model.Incomplete, "boot id unavailable", false
	}
	startTicks, err := s.root.ReadStartTicks(expected.PID)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return model.Exited, "process exited", false
		case errors.Is(err, fs.ErrPermission):
			return model.Denied, "permission denied", false
		default:
			return model.Incomplete, "process identity unavailable", false
		}
	}
	current := model.ProcessID{BootID: bootID, PID: expected.PID, StartTicks: startTicks}
	if !current.Equal(expected) {
		return model.Exited, "process identity mismatch", false
	}
	if fd.Exited() {
		return model.Exited, "process exited", false
	}
	return model.Measured, "", true
}

func (s *session) handleAction(ctx context.Context, method string, params json.RawMessage) (any, *access.RemoteError) {
	switch method {
	case access.MethodActionExecute:
		if rerr := decodeNoParams(params); rerr != nil {
			return nil, rerr
		}
		return s.executeAction(ctx)
	default:
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "method not allowed for scope"}
	}
}

func (s *session) executeAction(ctx context.Context) (any, *access.RemoteError) {
	s.mu.Lock()
	if s.actionExecuted || s.closed {
		s.mu.Unlock()
		return nil, &access.RemoteError{Code: access.CodeSessionClosed, Message: "session closed"}
	}
	processTarget := s.actionTarget
	unitTarget := s.actionUnitTarget
	containerTarget := s.actionContainerTarget
	fd := s.pidFD
	dockerClient := s.docker
	unitRestarter := s.unitRestarter
	if s.kind != access.ScopeAction || fd == nil ||
		(processTarget == nil && unitTarget == nil && containerTarget == nil) {
		s.mu.Unlock()
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "action unavailable"}
	}
	var (
		processCopy   model.ProcessTarget
		unitCopy      model.UnitTarget
		containerCopy model.ContainerTarget
	)
	switch {
	case processTarget != nil:
		processCopy = *processTarget
	case unitTarget != nil:
		unitCopy = *unitTarget
	case containerTarget != nil:
		containerCopy = *containerTarget
	}
	s.actionExecuted = true
	s.actionInFlight = true
	observeTimeout := s.deps.ActionObserveTimeout
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.actionInFlight = false
		s.closed = true
		s.mu.Unlock()
	}()

	var result model.ActionResult
	switch {
	case processTarget != nil:
		result = action.ProcessSignal(ctx, processCopy, fd, action.SignalOptions{
			Root:           s.root,
			Now:            s.now,
			ObserveTimeout: observeTimeout,
		})
	case unitTarget != nil:
		result = s.executeUnitAction(ctx, unitCopy, fd, unitRestarter)
	case containerTarget != nil:
		result = s.executeContainerAction(ctx, containerCopy, fd, dockerClient)
	}

	// Release pinned descriptors once the single action completes.
	s.releaseActionResources()
	if err := result.Validate(); err != nil {
		return nil, &access.RemoteError{Code: access.CodeInternalError, Message: "invalid action result"}
	}
	return result, nil
}

func (s *session) releaseActionResources() {
	s.mu.Lock()
	fd := s.pidFD
	s.pidFD = nil
	dockerClient := s.docker
	s.docker = nil
	s.mu.Unlock()
	if fd != nil {
		_ = fd.Close()
	}
	if dockerClient != nil {
		dockerClient.Close()
	}
}

func (s *session) executeUnitAction(ctx context.Context, target model.UnitTarget, fd PidFD, restarter systemd.Restarter) model.ActionResult {
	fail := func(state model.DataState, reason string) model.ActionResult {
		return action.RejectedResult(model.ActionRestartUnit, state, reason, s.now())
	}
	if target.Manager != model.UnitManagerSystem || target.Validate() != nil {
		return fail(model.Denied, "invalid unit target")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if state, reason, ok := s.revalidatePinnedActionProcess(target.MainProcess, fd); !ok {
		return fail(state, reason)
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if restarter == nil {
		return fail(model.Unavailable, "unit restarter unavailable")
	}
	obs := restarter.RestartService(ctx, target)
	return action.UnitRestartResult(ctx, target, obs, action.RestartResultOptions{
		Root: s.root,
		Now:  s.now,
	})
}

func (s *session) executeContainerAction(ctx context.Context, target model.ContainerTarget, fd PidFD, client DockerClient) model.ActionResult {
	fail := func(state model.DataState, reason string) model.ActionResult {
		return action.RejectedResult(model.ActionRestartContainer, state, reason, s.now())
	}
	if err := target.Validate(); err != nil || target.InitProcess == nil || target.CgroupID == 0 || target.NetNSInode == 0 {
		return fail(model.Denied, "invalid container target")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if state, reason, ok := s.revalidatePinnedActionProcess(*target.InitProcess, fd); !ok {
		return fail(state, reason)
	}
	if client == nil {
		return fail(model.Unavailable, "container engine unavailable")
	}
	container := client.Container(ctx, target.ContainerID)
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if container.DataState != model.Measured {
		return fail(model.Unavailable, "container engine unavailable")
	}
	if state, reason, ok := docker.ValidateActionInspect(container, target); !ok {
		return fail(state, reason)
	}
	currentEngine, rerr := statEngineSocket(s.deps, target.EngineSocket)
	if rerr != nil || !s.engine.same(currentEngine) {
		return fail(model.Denied, "engine socket identity changed")
	}
	if state, reason, ok := s.revalidatePinnedActionProcess(*target.InitProcess, fd); !ok {
		return fail(state, reason)
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	restarter := s.deps.DockerActionRestarter(model.DockerEngine{SocketPath: target.EngineSocket})
	if restarter == nil {
		return fail(model.Unavailable, "container restarter unavailable")
	}
	obs := restarter.RestartContainer(ctx, target)
	return action.ContainerRestartResult(ctx, target, obs, action.RestartResultOptions{
		Root: s.root,
		Now:  s.now,
	})
}
