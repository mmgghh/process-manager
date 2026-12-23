package action

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/processctl"
	"github.com/mmgghh/process-manager/internal/procfs"
)

const (
	// DefaultObserveTimeout bounds the postcondition observation after a signal.
	DefaultObserveTimeout = 2 * time.Second
	// DefaultPollInterval is the delay between presence observations.
	DefaultPollInterval = 50 * time.Millisecond
)

// Options configures the local action service. Omitted fields default to the
// host procfs root, wall clock, current effective UID, bounded observation
// defaults, and processctl primitives.
type Options struct {
	Root               procfs.Root
	Now                func() time.Time
	EUID               func() uint32
	ObserveTimeout     time.Duration
	PollInterval       time.Duration
	OpenPIDFD          func(int) (PIDFD, error)
	Observe            func(context.Context, procfs.Root, int, string) model.ProcessPresence
	ReadUID            func(procfs.Root, int) (uint32, model.DataState, string)
	UnitRestarter      UnitRestarter
	ContainerRestarter func(model.DockerEngine) docker.ActionRestarter
	Unmanaged          UnmanagedLauncher
}

// Service executes local actions without invoking the elevated helper.
type Service struct {
	root               procfs.Root
	now                func() time.Time
	euid               func() uint32
	observeTimeout     time.Duration
	pollInterval       time.Duration
	openPIDFD          func(int) (PIDFD, error)
	observe            func(context.Context, procfs.Root, int, string) model.ProcessPresence
	readUID            func(procfs.Root, int) (uint32, model.DataState, string)
	unitRestarter      UnitRestarter
	containerRestarter func(model.DockerEngine) docker.ActionRestarter
	unmanaged          UnmanagedLauncher
}

func defaultEUID() uint32 {
	return uint32(os.Geteuid())
}

func defaultOpenPIDFD(pid int) (PIDFD, error) {
	return processctl.Open(pid)
}

// Executor runs one validated action request. Local actions are executed by
// *Service; elevated actions are executed by the helper through an action
// scope. Implementations must reject helper elevation rather than escalate.
type Executor interface {
	Execute(context.Context, model.ActionRequest) (model.ActionResult, error)
}

var _ Executor = (*Service)(nil)

// NewService builds a local action service with safe defaults for omitted
// options.
func NewService(opts Options) *Service {
	if opts.Root == "" {
		opts.Root = procfs.DefaultRoot
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.EUID == nil {
		opts.EUID = defaultEUID
	}
	if opts.ObserveTimeout <= 0 {
		opts.ObserveTimeout = DefaultObserveTimeout
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = DefaultPollInterval
	}
	if opts.OpenPIDFD == nil {
		opts.OpenPIDFD = defaultOpenPIDFD
	}
	if opts.Observe == nil {
		opts.Observe = processctl.ObservePresence
	}
	if opts.ReadUID == nil {
		opts.ReadUID = processctl.ReadEffectiveUID
	}
	if opts.Unmanaged == nil {
		opts.Unmanaged = OSUnmanagedLauncher{}
	}
	return &Service{
		root:               opts.Root,
		now:                opts.Now,
		euid:               opts.EUID,
		observeTimeout:     opts.ObserveTimeout,
		pollInterval:       opts.PollInterval,
		openPIDFD:          opts.OpenPIDFD,
		observe:            opts.Observe,
		readUID:            opts.ReadUID,
		unitRestarter:      opts.UnitRestarter,
		containerRestarter: opts.ContainerRestarter,
		unmanaged:          opts.Unmanaged,
	}
}

// Execute validates and runs one local action. Process signals are pinned with
// pidfd before any signal is sent; helper elevation is rejected rather than
// escalated.
func (s *Service) Execute(ctx context.Context, req model.ActionRequest) (model.ActionResult, error) {
	if s == nil {
		return model.ActionResult{}, errors.New("action: nil service")
	}
	if req.Kind == model.ActionRestartUnmanaged {
		switch req.Elevation {
		case model.ActionElevationHelper:
			return s.failure(model.ActionRestartUnmanaged, model.Denied, "helper elevation required"), nil
		case model.ActionElevationLocal:
			if req.Unmanaged != nil && req.Process == nil && req.Unit == nil && req.Container == nil {
				if err := req.Unmanaged.Validate(); err != nil {
					return s.failure(model.ActionRestartUnmanaged, model.Denied, "invalid unmanaged target"), nil
				}
			}
		}
	}
	if err := req.Validate(); err != nil {
		return model.ActionResult{}, err
	}
	if req.Elevation != model.ActionElevationLocal {
		return s.failure(req.Kind, model.Denied, "helper elevation required"), nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	switch req.Kind {
	case model.ActionRestartUnit:
		return s.executeUnitRestart(ctx, *req.Unit), nil
	case model.ActionRestartContainer:
		return s.executeContainerRestart(ctx, *req.Container), nil
	case model.ActionRestartUnmanaged:
		return s.executeUnmanagedRestart(ctx, *req.Unmanaged), nil
	case model.ActionSignalProcess:
	default:
		return model.ActionResult{}, fmt.Errorf("action: unsupported action kind")
	}
	target := *req.Process
	if target.UID != s.euid() {
		return s.failure(model.ActionSignalProcess, model.Denied, "uid mismatch"), nil
	}
	if err := ctx.Err(); err != nil {
		return s.failure(model.ActionSignalProcess, model.Incomplete, "cancelled"), nil
	}

	fd, err := s.openPIDFD(target.Process.PID)
	if err != nil {
		return s.openFailure(model.ActionSignalProcess, err), nil
	}
	if fd == nil {
		return s.failure(model.ActionSignalProcess, model.Incomplete, "pidfd unavailable"), nil
	}
	defer func() { _ = fd.Close() }()

	if fd.Exited() {
		return s.failure(model.ActionSignalProcess, model.Exited, "process exited"), nil
	}

	return ProcessSignal(ctx, target, fd, SignalOptions{
		Root:           s.root,
		Now:            s.now,
		ObserveTimeout: s.observeTimeout,
		PollInterval:   s.pollInterval,
		Observe:        s.observe,
		ReadUID:        s.readUID,
	}), nil
}

func (s *Service) openFailure(kind model.ActionKind, err error) model.ActionResult {
	switch {
	case errors.Is(err, processctl.ErrProcessExited), errors.Is(err, unix.ESRCH):
		return s.failure(kind, model.Exited, "process exited")
	case errors.Is(err, processctl.ErrPermission), errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
		return s.failure(kind, model.Denied, "permission denied")
	default:
		return s.failure(kind, model.Incomplete, "pidfd unavailable")
	}
}

func (s *Service) failure(kind model.ActionKind, state model.DataState, reason string) model.ActionResult {
	now := s.now()
	return RejectedResult(kind, state, reason, now)
}
