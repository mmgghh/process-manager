package procfs

import (
	"context"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

// Detail reads on-demand fields for one pinned process identity. If the
// identity disappeared or was reused, the result is Exited and never mixes
// fields from a different instance.
func (r *Reader) Detail(ctx context.Context, id model.ProcessID) model.ProcessDetail {
	now := r.clock.Now()
	mono := r.clock.Monotonic()
	if ctx != nil && ctx.Err() != nil {
		return exitedOrStateDetail(id, model.Incomplete, "cancelled", now)
	}
	if err := id.Validate(); err != nil {
		return exitedOrStateDetail(id, model.Unavailable, "invalid process id", now)
	}
	bootID, err := r.readBootID()
	if err != nil {
		state, reason := fileErrorState(err)
		return exitedOrStateDetail(id, state, "boot id "+reason, now)
	}
	if bootID != id.BootID {
		return r.exitedDetail(id, now, "boot id changed")
	}
	st, state, reason := r.readStat(id.PID)
	if state != model.Measured {
		if state == model.Incomplete && reason == "missing file" {
			return r.exitedDetail(id, now, "process exited")
		}
		return exitedOrStateDetail(id, state, "stat "+reason, now)
	}
	if st.StartTicks != id.StartTicks {
		return r.exitedDetail(id, now, "process identity changed")
	}
	if r.hooks.AfterStatRead != nil {
		r.hooks.AfterStatRead(id.PID)
	}
	meta := r.readMetadata(bootID)
	proc, _ := r.buildProcess(st, meta, now, mono, func(string) {})
	smaps := r.readSmapsRollup(id.PID, now)

	if r.hooks.BeforeRevalidate != nil {
		r.hooks.BeforeRevalidate(id.PID)
	}
	switch r.revalidate(id.PID, id) {
	case revalidateGone:
		return r.exitedDetail(id, now, "process exited or identity changed")
	case revalidateDenied:
		return exitedOrStateDetail(id, model.Denied, "stat denied", now)
	}
	bootEnd, err := r.readBootID()
	if err != nil || bootEnd != id.BootID {
		return r.exitedDetail(id, now, "boot id changed")
	}

	finalState := proc.RowState
	finalReason := proc.Reason
	if smaps.state != model.Measured {
		if finalState == model.Measured {
			finalState = model.Incomplete
		}
		if finalReason == "" {
			finalReason = smaps.reason
		} else if !containsReason(finalReason, smaps.reason) {
			finalReason += "; " + smaps.reason
		}
	}
	detail := model.ProcessDetail{
		State:      finalState,
		Reason:     finalReason,
		ObservedAt: now,
		Process:    proc,
		PSS:        smaps.pss,
		PSSSwap:    smaps.pssSwap,
		SmapsSwap:  smaps.swap,
	}
	return detail
}

func containsReason(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	for _, part := range splitReasons(haystack) {
		if part == needle {
			return true
		}
	}
	return false
}

func splitReasons(reason string) []string {
	var out []string
	start := 0
	for i := 0; i+1 < len(reason); i++ {
		if reason[i] == ';' && reason[i+1] == ' ' {
			out = append(out, reason[start:i])
			start = i + 2
		}
	}
	out = append(out, reason[start:])
	return out
}

func exitedOrStateDetail(id model.ProcessID, state model.DataState, reason string, now time.Time) model.ProcessDetail {
	proc := model.Process{ID: id, RowState: state, Reason: reason}
	return model.ProcessDetail{
		State:      state,
		Reason:     reason,
		ObservedAt: now,
		Process:    proc,
		PSS:        model.Reading[uint64]{State: state, Reason: reason, ObservedAt: now},
		PSSSwap:    model.Reading[uint64]{State: state, Reason: reason, ObservedAt: now},
		SmapsSwap:  model.Reading[uint64]{State: state, Reason: reason, ObservedAt: now},
	}
}

func (r *Reader) exitedDetail(id model.ProcessID, now time.Time, reason string) model.ProcessDetail {
	r.mu.Lock()
	var cached *model.Process
	if r.selected == id && r.selectedLast != nil {
		cp := *r.selectedLast
		cached = &cp
	}
	r.mu.Unlock()
	if cached == nil {
		return exitedOrStateDetail(id, model.Exited, reason, now)
	}
	proc := *cached
	proc.ID = id
	proc.RowState = model.Exited
	proc.Reason = reason
	return model.ProcessDetail{
		State:      model.Exited,
		Reason:     reason,
		ObservedAt: now,
		Process:    proc,
		PSS:        model.Reading[uint64]{State: model.Exited, Reason: reason, ObservedAt: now},
		PSSSwap:    model.Reading[uint64]{State: model.Exited, Reason: reason, ObservedAt: now},
		SmapsSwap:  model.Reading[uint64]{State: model.Exited, Reason: reason, ObservedAt: now},
	}
}
