package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/sockets"
)

func (s *session) liveProcessID(pid int) (model.ProcessID, error) {
	if pid <= 0 {
		return model.ProcessID{}, errors.New("helper: invalid pid")
	}
	bootID, err := s.root.ReadBootID()
	if err != nil {
		return model.ProcessID{}, err
	}
	startTicks, err := s.root.ReadStartTicks(pid)
	if err != nil {
		return model.ProcessID{}, err
	}
	id := model.ProcessID{BootID: bootID, PID: pid, StartTicks: startTicks}
	if err := id.Validate(); err != nil {
		return model.ProcessID{}, err
	}
	return id, nil
}

func (s *session) openProcessScope(ctx context.Context, requested *model.ProcessID) *access.RemoteError {
	if requested == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid scope request"}
	}
	id := *requested
	if err := id.Validate(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid process scope"}
	}
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	pidFD, err := s.deps.OpenPidFD(id.PID)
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
	live, err := s.liveProcessID(id.PID)
	if err != nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity unavailable"}
	}
	if live != id {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity mismatch"}
	}
	if pidFD.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	// Re-read after the pidfd is pinned to close the read/open race.
	live, err = s.liveProcessID(id.PID)
	if err != nil || live != id {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity changed"}
	}
	reader := s.deps.NewReader(s.root)
	if reader == nil {
		return &access.RemoteError{Code: access.CodeInternalError, Message: "process reader unavailable"}
	}
	s.procID = id
	s.pidFD = pidFD
	s.reader = reader
	cleanup = false
	return nil
}

func (s *session) validateProcessIdentity() *access.RemoteError {
	if s.pidFD == nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process unavailable"}
	}
	if s.pidFD.Exited() {
		return s.terminateSession("process exited")
	}
	live, err := s.liveProcessID(s.procID.PID)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			return s.terminateSession("process exited")
		}
		return s.terminateSession("process identity unavailable")
	}
	if live != s.procID {
		return s.terminateSession("process identity changed")
	}
	if s.pidFD.Exited() {
		return s.terminateSession("process exited")
	}
	return nil
}

func (s *session) handleProcess(ctx context.Context, method string, params json.RawMessage) (any, *access.RemoteError) {
	switch method {
	case access.MethodDetail, access.MethodThreads, access.MethodProxy, access.MethodSockets:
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
	if rerr := s.validateProcessIdentity(); rerr != nil {
		return nil, rerr
	}
	if err := ctx.Err(); err != nil {
		return nil, &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	switch method {
	case access.MethodDetail:
		detail := s.reader.Detail(ctx, s.procID)
		if detail.State == model.Exited {
			return nil, s.terminateSession("process exited or identity changed")
		}
		if rerr := s.validateProcessIdentity(); rerr != nil {
			return nil, rerr
		}
		return detail, nil
	case access.MethodThreads:
		list := s.reader.Threads(ctx, s.procID)
		if list.State == model.Exited {
			return nil, s.terminateSession("process exited or identity changed")
		}
		if rerr := s.validateProcessIdentity(); rerr != nil {
			return nil, rerr
		}
		return list, nil
	case access.MethodProxy:
		env := s.reader.ProxyEnv(ctx, s.procID)
		if env.State == model.Exited {
			return nil, s.terminateSession("process exited or identity changed")
		}
		if rerr := s.validateProcessIdentity(); rerr != nil {
			return nil, rerr
		}
		return env, nil
	case access.MethodSockets:
		snap, owners, rerr := s.processScopedSockets(ctx)
		if rerr != nil {
			return nil, rerr
		}
		if rerr := s.validateProcessIdentity(); rerr != nil {
			return nil, rerr
		}
		return access.SocketResult{Snapshot: snap, Owners: owners}, nil
	case access.MethodCaptureStart:
		return s.handleCaptureStart(ctx, params)
	case access.MethodCaptureStop:
		return s.handleCaptureStop(params)
	default:
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "method not allowed for scope"}
	}
}

func (s *session) processScopedSockets(ctx context.Context) (model.SocketSnapshot, model.OwnerMap, *access.RemoteError) {
	snap, err := s.deps.DumpSockets(ctx)
	if err != nil {
		return model.SocketSnapshot{}, nil, &access.RemoteError{Code: access.CodeUnavailable, Message: "socket dump unavailable"}
	}
	allOwners := s.deps.Owners(s.root, snap, sockets.OwnerFilter{PID: s.procID.PID})
	filtered := model.SocketSnapshot{
		State:      snap.State,
		Reason:     snap.Reason,
		ObservedAt: snap.ObservedAt,
		Age:        snap.Age,
		NetNSInode: snap.NetNSInode,
		Sockets:    make([]model.Socket, 0),
	}
	owners := make(model.OwnerMap)
	for _, sock := range snap.Sockets {
		list := allOwners[sock.ID]
		matches := false
		for _, owner := range list {
			if owner == s.procID {
				matches = true
				break
			}
		}
		if !matches {
			continue
		}
		filtered.Sockets = append(filtered.Sockets, sock)
		owners[sock.ID] = []model.ProcessID{s.procID}
	}
	return filtered, owners, nil
}
