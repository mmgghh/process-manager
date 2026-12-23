package processctl

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

// ReadEffectiveUID reads the effective UID of pid beneath root. Missing,
// denied, and malformed status data are reported as typed non-measured states
// with safe reasons rather than a zero UID.
func ReadEffectiveUID(root procfs.Root, pid int) (uint32, model.DataState, string) {
	if pid <= 0 {
		return 0, model.Incomplete, "invalid pid"
	}
	data, err := os.ReadFile(root.Path(strconv.Itoa(pid), "status"))
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrPermission):
			return 0, model.Denied, "permission denied"
		case errors.Is(err, fs.ErrNotExist):
			return 0, model.Incomplete, "missing file"
		default:
			return 0, model.Unavailable, "unavailable"
		}
	}
	status, err := procfs.ParseStatus(data)
	if err != nil {
		return 0, model.Incomplete, "invalid status"
	}
	if !status.HasUID {
		return 0, model.Incomplete, "uid missing"
	}
	return status.UID, model.Measured, ""
}

// ObservePresence independently observes the pinned process instance at pid
// beneath root. A missing stat entry is measured absence (Measured with a nil
// Present). Parse, permission, context, and boot-id failures are non-measured
// and never carry a Present pointer.
func ObservePresence(ctx context.Context, root procfs.Root, pid int, expectedBootID string) model.ProcessPresence {
	now := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	fail := func(state model.DataState, reason string) model.ProcessPresence {
		return model.ProcessPresence{State: state, Reason: reason, ObservedAt: now}
	}
	if err := ctx.Err(); err != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if pid <= 0 {
		return fail(model.Incomplete, "invalid pid")
	}
	bootID, err := root.ReadBootID()
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrPermission):
			return fail(model.Denied, "permission denied")
		case errors.Is(err, fs.ErrNotExist):
			return fail(model.Incomplete, "boot id missing")
		default:
			return fail(model.Incomplete, "invalid boot id")
		}
	}
	if bootID != expectedBootID {
		return fail(model.Incomplete, "boot id mismatch")
	}
	if err := ctx.Err(); err != nil {
		return fail(model.Incomplete, "cancelled")
	}
	startTicks, err := root.ReadStartTicks(pid)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return model.ProcessPresence{State: model.Measured, ObservedAt: now}
		case errors.Is(err, fs.ErrPermission):
			return fail(model.Denied, "permission denied")
		default:
			return fail(model.Incomplete, "invalid stat")
		}
	}
	if err := ctx.Err(); err != nil {
		return fail(model.Incomplete, "cancelled")
	}
	id := model.ProcessID{BootID: bootID, PID: pid, StartTicks: startTicks}
	if err := id.Validate(); err != nil {
		return fail(model.Incomplete, "invalid process id")
	}
	return model.ProcessPresence{
		State:      model.Measured,
		ObservedAt: now,
		Present:    &id,
	}
}
