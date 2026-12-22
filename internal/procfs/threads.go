package procfs

import (
	"context"
	"errors"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

const maxThreads = 5000

// Threads scans /proc/<pid>/task for one pinned process identity. Results are
// bounded to maxThreads and explicitly report truncation or disappeared tasks.
func (r *Reader) Threads(ctx context.Context, id model.ProcessID) model.ThreadList {
	now := r.clock.Now()
	empty := func(state model.DataState, reason string) model.ThreadList {
		return model.ThreadList{State: state, Reason: reason, ObservedAt: now}
	}
	if ctx != nil && ctx.Err() != nil {
		return empty(model.Incomplete, "cancelled")
	}
	if err := id.Validate(); err != nil {
		return empty(model.Unavailable, "invalid process id")
	}
	bootID, err := r.readBootID()
	if err != nil {
		state, reason := fileErrorState(err)
		return empty(state, "boot id "+reason)
	}
	if bootID != id.BootID {
		return empty(model.Exited, "boot id changed")
	}
	st, state, reason := r.readStat(id.PID)
	if state != model.Measured {
		if state == model.Incomplete && reason == "missing file" {
			return empty(model.Exited, "process exited")
		}
		return empty(state, "stat "+reason)
	}
	if st.StartTicks != id.StartTicks {
		return empty(model.Exited, "process identity changed")
	}
	if r.hooks.AfterStatRead != nil {
		r.hooks.AfterStatRead(id.PID)
	}

	entries, err := r.readDir(r.pidPath(id.PID, "task"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return empty(model.Exited, "process exited")
		}
		state, reason := fileErrorState(err)
		return empty(state, "task directory "+reason)
	}
	tids := make([]int, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		tid, err := strconv.Atoi(entry.Name())
		if err != nil || tid <= 0 {
			continue
		}
		tids = append(tids, tid)
	}
	sort.Ints(tids)
	truncated := false
	if len(tids) > maxThreads {
		truncated = true
		tids = tids[:maxThreads]
	}

	threads := make([]model.Thread, 0, len(tids))
	var issues []string
	addIssue := func(reason string) {
		for _, existing := range issues {
			if existing == reason {
				return
			}
		}
		issues = append(issues, reason)
	}
	if truncated {
		addIssue("thread limit reached")
	}
	for _, tid := range tids {
		if ctx != nil && ctx.Err() != nil {
			addIssue("cancelled")
			break
		}
		if r.hooks.BeforeThreadRead != nil {
			r.hooks.BeforeThreadRead(id.PID, tid)
		}
		data, err := r.readFile(r.pidPath(id.PID, "task", strconv.Itoa(tid), "stat"))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				addIssue("thread disappeared during scan")
			} else if errors.Is(err, fs.ErrPermission) {
				addIssue("thread stat denied")
			} else {
				addIssue("thread stat unavailable")
			}
			continue
		}
		st, err := ParseStat(data)
		if err != nil || st.PID != tid {
			addIssue("thread stat invalid")
			continue
		}
		threads = append(threads, model.Thread{
			TID:   tid,
			Name:  st.Comm,
			State: st.State,
			CPU: model.Reading[float64]{
				State:      model.Waiting,
				Reason:     "first sample",
				ObservedAt: now,
			},
		})
	}

	if r.hooks.BeforeRevalidate != nil {
		r.hooks.BeforeRevalidate(id.PID)
	}
	switch r.revalidate(id.PID, id) {
	case revalidateGone:
		return empty(model.Exited, "process exited or identity changed")
	case revalidateDenied:
		return empty(model.Denied, "stat denied")
	}
	bootEnd, err := r.readBootID()
	if err != nil || bootEnd != id.BootID {
		return empty(model.Exited, "boot id changed")
	}

	list := model.ThreadList{
		State:      model.Measured,
		ObservedAt: now,
		Threads:    threads,
		Truncated:  truncated,
	}
	if len(issues) > 0 {
		list.State = model.Incomplete
		list.Reason = strings.Join(issues, "; ")
	}
	return list
}
