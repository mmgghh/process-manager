package procfs

import (
	"bytes"
	"context"
	"errors"
	"io/fs"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/proxy"
)

const maxEnvironBytes = 1 << 20

// ProxyEnv reads only allowlisted proxy launch keys for a pinned process and
// returns redacted settings. Raw environment data is never stored or echoed.
func (r *Reader) ProxyEnv(ctx context.Context, id model.ProcessID) model.ProxyEnvReading {
	now := r.clock.Now()
	result := func(state model.DataState, reason string, settings []model.ProxySetting) model.ProxyEnvReading {
		return model.ProxyEnvReading{
			State:      state,
			Reason:     reason,
			ObservedAt: now,
			Settings:   settings,
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return result(model.Incomplete, "cancelled", nil)
	}
	if err := id.Validate(); err != nil {
		return result(model.Unavailable, "invalid process id", nil)
	}
	bootID, err := r.readBootID()
	if err != nil {
		state, reason := fileErrorState(err)
		return result(state, "boot id "+reason, nil)
	}
	if bootID != id.BootID {
		return result(model.Exited, "boot id changed", nil)
	}
	st, state, reason := r.readStat(id.PID)
	if state != model.Measured {
		if state == model.Incomplete && reason == "missing file" {
			return result(model.Exited, "process exited", nil)
		}
		return result(state, "stat "+reason, nil)
	}
	if st.StartTicks != id.StartTicks {
		return result(model.Exited, "process identity changed", nil)
	}
	if r.hooks.AfterStatRead != nil {
		r.hooks.AfterStatRead(id.PID)
	}

	data, truncated, err := r.readBoundedFile(r.pidPath(id.PID, "environ"), maxEnvironBytes)
	var settings []model.ProxySetting
	state = model.Measured
	reason = ""
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrPermission):
			state, reason = model.Denied, "permission denied"
		case errors.Is(err, fs.ErrNotExist):
			state, reason = model.Incomplete, "environ unavailable"
		default:
			state, reason = model.Unavailable, "environ unavailable"
		}
	} else {
		entries := splitEnviron(data)
		settings = proxy.Extract(entries)
		if truncated {
			state, reason = model.Incomplete, "environ truncated"
		}
	}

	if r.hooks.BeforeRevalidate != nil {
		r.hooks.BeforeRevalidate(id.PID)
	}
	switch r.revalidate(id.PID, id) {
	case revalidateGone:
		return result(model.Exited, "process exited or identity changed", nil)
	case revalidateDenied:
		return result(model.Denied, "stat denied", nil)
	}
	bootEnd, err := r.readBootID()
	if err != nil || bootEnd != id.BootID {
		return result(model.Exited, "boot id changed", nil)
	}
	if state != model.Measured {
		return result(state, reason, nil)
	}
	return result(state, reason, settings)
}

func splitEnviron(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	if data[len(data)-1] == 0 {
		data = data[:len(data)-1]
	}
	parts := bytes.Split(data, []byte{0})
	entries := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		entries = append(entries, string(part))
	}
	return entries
}
