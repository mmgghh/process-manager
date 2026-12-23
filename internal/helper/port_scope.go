package helper

import (
	"context"
	"encoding/json"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/sockets"
)

func (s *session) openPortScope(ctx context.Context, requested *model.PortScope) *access.RemoteError {
	if requested == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid scope request"}
	}
	scope := *requested
	scope.Protocols = append([]model.Transport(nil), requested.Protocols...)
	if err := scope.Validate(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid port scope"}
	}
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	fd, inode, err := s.deps.OpenHostNetNS()
	if err != nil || fd < 0 {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "host network namespace unavailable"}
	}
	if inode == 0 || inode != scope.NetNSInode {
		if s.deps.CloseFD != nil {
			_ = s.deps.CloseFD(fd)
		}
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "port scope must pin the host network namespace"}
	}
	s.netnsFD = fd
	s.netnsInode = inode
	s.portScope = scope
	return nil
}

func (s *session) portScopedSockets(ctx context.Context) (model.SocketSnapshot, model.OwnerMap, *access.RemoteError) {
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
	allowedTransports := make(map[model.Transport]bool, len(s.portScope.Protocols))
	for _, protocol := range s.portScope.Protocols {
		allowedTransports[protocol] = true
	}
	bindAddr := s.portScope.BindAddr.Unmap()
	filtered := model.SocketSnapshot{
		State:      snap.State,
		Reason:     snap.Reason,
		ObservedAt: snap.ObservedAt,
		Age:        snap.Age,
		NetNSInode: s.netnsInode,
		Sockets:    make([]model.Socket, 0),
	}
	for _, sock := range snap.Sockets {
		if sock.ID.NetNSInode != s.netnsInode {
			continue
		}
		if !allowedTransports[sock.ID.Transport] {
			continue
		}
		if sock.ID.Local.Port() != s.portScope.LocalPort {
			continue
		}
		if sock.ID.Local.Addr().Unmap() != bindAddr {
			continue
		}
		filtered.Sockets = append(filtered.Sockets, sock)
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

func (s *session) handlePort(ctx context.Context, method string, params json.RawMessage) (any, *access.RemoteError) {
	switch method {
	case access.MethodSockets:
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
	case access.MethodSockets:
		snap, owners, rerr := s.portScopedSockets(ctx)
		if rerr != nil {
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
