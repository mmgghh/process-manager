package procfs

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"os/user"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

const maxCmdlineBytes = 1 << 20

type procMeta struct {
	bootID    string
	clkTCK    uint64
	btime     time.Time
	hasBtime  bool
	uptime    time.Duration
	hasUptime bool
}

type cpuUpdate struct {
	id    model.ProcessID
	ticks uint64
	mono  time.Duration
}

type scanResult struct {
	proc    model.Process
	publish bool
	update  *cpuUpdate
	issue   string
}

type revalidateOutcome int

const (
	revalidateOK revalidateOutcome = iota
	revalidateGone
	revalidateDenied
)

// Snapshot scans procfs for all visible processes. Multi-file rows are only
// published after the process identity and boot ID are revalidated.
func (r *Reader) Snapshot(ctx context.Context) model.ProcessSnapshot {
	now := r.clock.Now()
	mono := r.clock.Monotonic()
	snap := model.ProcessSnapshot{ObservedAt: now}
	issues := make([]string, 0, 8)
	addIssue := func(reason string) {
		if reason == "" {
			return
		}
		for _, existing := range issues {
			if existing == reason {
				return
			}
		}
		issues = append(issues, reason)
	}

	meta := r.readMetadataWithIssues("", addIssue)
	bootID, bootErr := r.readBootID()
	if bootErr != nil {
		_, reason := fileErrorState(bootErr)
		addIssue("boot id " + reason)
	} else {
		meta.bootID = bootID
		snap.BootID = bootID
	}

	entries, err := r.readDir(string(r.root))
	if err != nil {
		state, reason := fileErrorState(err)
		if state == model.Incomplete {
			state = model.Unavailable
		}
		snap.State = state
		snap.Reason = reason
		snap.Exited = r.updateSelection(nil)
		return snap
	}
	pids := make([]int, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		pids = append(pids, pid)
	}
	sort.Ints(pids)

	updates := make(map[model.ProcessID]cpuBaseline, len(pids))
	live := make(map[model.ProcessID]bool, len(pids))
	for _, pid := range pids {
		if ctx != nil && ctx.Err() != nil {
			addIssue("cancelled")
			break
		}
		res := r.scanProcess(pid, meta, now, mono, addIssue)
		if !res.publish {
			if res.issue != "" {
				addIssue(res.issue)
			}
			continue
		}
		if r.hooks.BeforeRevalidate != nil {
			r.hooks.BeforeRevalidate(pid)
		}
		switch r.revalidate(pid, res.proc.ID) {
		case revalidateGone:
			continue
		case revalidateDenied:
			addIssue("stat denied")
			continue
		case revalidateOK:
		}
		if res.update != nil {
			updates[res.update.id] = cpuBaseline{ticks: res.update.ticks, mono: res.update.mono}
		}
		live[res.proc.ID] = true
		snap.Processes = append(snap.Processes, res.proc)
	}

	if bootErr == nil {
		bootEnd, err := r.readBootID()
		if err != nil || bootEnd != meta.bootID {
			r.invalidateBaselines()
			snap.Processes = nil
			snap.State = model.Incomplete
			snap.Reason = "boot id changed during scan"
			snap.Exited = r.updateSelection(nil)
			return snap
		}
	}
	r.commitBaselines(meta.bootID, live, updates, bootErr == nil)
	snap.Exited = r.updateSelection(snap.Processes)

	if len(issues) > 0 {
		snap.State = model.Incomplete
		snap.Reason = strings.Join(issues, "; ")
	} else {
		snap.State = model.Measured
	}
	return snap
}

func (r *Reader) readMetadata(bootID string) procMeta {
	return r.readMetadataWithIssues(bootID, nil)
}

func (r *Reader) readMetadataWithIssues(bootID string, addIssue func(string)) procMeta {
	meta := procMeta{bootID: bootID, clkTCK: r.clockTick()}
	report := func(reason string) {
		if addIssue != nil {
			addIssue(reason)
		}
	}
	if data, err := r.readFile(r.path("stat")); err != nil {
		_, reason := fileErrorState(err)
		report("btime " + reason)
	} else if btime, err := parseBTIME(data); err != nil {
		report("btime unavailable")
	} else {
		meta.btime = time.Unix(btime, 0)
		meta.hasBtime = true
	}
	if data, err := r.readFile(r.path("uptime")); err != nil {
		_, reason := fileErrorState(err)
		report("uptime " + reason)
	} else if uptime, err := parseUptime(data); err != nil {
		report("uptime unavailable")
	} else {
		meta.uptime = uptime
		meta.hasUptime = true
	}
	return meta
}

func parseBTIME(data []byte) (int64, error) {
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "btime" {
			value, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil || value <= 0 {
				return 0, errors.New("procfs: invalid btime")
			}
			return value, nil
		}
	}
	return 0, errors.New("procfs: btime not found")
}

func parseUptime(data []byte) (time.Duration, error) {
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, errors.New("procfs: empty uptime")
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	maxDuration := time.Duration(1<<63 - 1)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 ||
		seconds > float64(maxDuration)/float64(time.Second) {
		return 0, errors.New("procfs: invalid uptime")
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

func (r *Reader) readStat(pid int) (Stat, model.DataState, string) {
	data, err := r.readFile(r.pidPath(pid, "stat"))
	if err != nil {
		state, reason := fileErrorState(err)
		return Stat{}, state, reason
	}
	st, err := ParseStat(data)
	if err != nil {
		return Stat{}, model.Incomplete, "invalid stat"
	}
	if st.PID != pid {
		return Stat{}, model.Incomplete, "stat pid mismatch"
	}
	return st, model.Measured, ""
}

func (r *Reader) scanProcess(pid int, meta procMeta, now time.Time, mono time.Duration, issue func(string)) scanResult {
	st, state, reason := r.readStat(pid)
	if state != model.Measured {
		if state == model.Incomplete && reason == "missing file" {
			return scanResult{}
		}
		if state == model.Denied {
			return scanResult{issue: "stat denied"}
		}
		return scanResult{}
	}
	if r.hooks.AfterStatRead != nil {
		r.hooks.AfterStatRead(pid)
	}
	proc, update := r.buildProcess(st, meta, now, mono, issue)
	return scanResult{proc: proc, publish: true, update: update}
}

func (r *Reader) buildProcess(st Stat, meta procMeta, now time.Time, mono time.Duration, issue func(string)) (model.Process, *cpuUpdate) {
	if issue == nil {
		issue = func(string) {}
	}
	proc := model.Process{
		ID: model.ProcessID{
			BootID:     meta.bootID,
			PID:        st.PID,
			StartTicks: st.StartTicks,
		},
		PPID:         st.PPID,
		Name:         st.Comm,
		State:        st.State,
		KernelThread: st.IsKernelThread(),
		RowState:     model.Measured,
	}
	addRowIssue := func(reason string) {
		if reason == "" {
			return
		}
		proc.RowState = model.Incomplete
		if proc.Reason == "" {
			proc.Reason = reason
		} else if !strings.Contains(proc.Reason, reason) {
			proc.Reason += "; " + reason
		}
	}

	if meta.bootID == "" {
		addRowIssue("boot id unavailable")
		issue("boot id unavailable")
	}
	if !meta.hasBtime {
		addRowIssue("btime unavailable")
		issue("btime unavailable")
	}
	if !meta.hasUptime {
		addRowIssue("uptime unavailable")
		issue("uptime unavailable")
	}
	if st.StartTicks == 0 {
		addRowIssue("start ticks missing")
		issue("start ticks missing")
	}
	startOffset := ticksToDuration(st.StartTicks, meta.clkTCK)
	if meta.hasBtime {
		proc.StartTime = meta.btime.Add(startOffset)
	}
	switch {
	case meta.hasUptime:
		if meta.uptime >= startOffset {
			proc.Uptime = meta.uptime - startOffset
		}
	case meta.hasBtime:
		if uptime := now.Sub(proc.StartTime); uptime > 0 {
			proc.Uptime = uptime
		}
	}

	if st.Threads > 0 {
		proc.Threads = model.Reading[int]{Value: st.Threads, State: model.Measured, ObservedAt: now}
	} else {
		proc.Threads = model.Reading[int]{State: model.Incomplete, Reason: "thread count unavailable", ObservedAt: now}
		addRowIssue("thread count unavailable")
		issue("thread count unavailable")
	}

	pageSize := uint64(os.Getpagesize())
	if st.RSSPages >= 0 && uint64(st.RSSPages) <= ^uint64(0)/pageSize {
		proc.RSS = model.Reading[uint64]{
			Value:      uint64(st.RSSPages) * pageSize,
			State:      model.Measured,
			ObservedAt: now,
		}
	} else {
		proc.RSS = model.Reading[uint64]{State: model.Incomplete, Reason: "rss unavailable", ObservedAt: now}
		addRowIssue("rss unavailable")
		issue("rss unavailable")
	}

	// Status provides effective UID, user, NSpid, and memory details.
	statusData, statusErr := r.readFile(r.pidPath(st.PID, "status"))
	switch {
	case statusErr != nil:
		state, reason := fileErrorState(statusErr)
		proc.UIDInfo = model.Reading[uint32]{State: state, Reason: reason, ObservedAt: now}
		proc.UserInfo = model.Reading[string]{State: state, Reason: reason, ObservedAt: now}
		proc.Swap = model.Reading[uint64]{State: state, Reason: "status " + reason, ObservedAt: now}
		addRowIssue("status " + reason)
		issue("status " + reason)
	default:
		status, err := ParseStatus(statusData)
		if err != nil {
			proc.UIDInfo = model.Reading[uint32]{State: model.Incomplete, Reason: "invalid status", ObservedAt: now}
			proc.UserInfo = model.Reading[string]{State: model.Incomplete, Reason: "invalid status", ObservedAt: now}
			proc.Swap = model.Reading[uint64]{State: model.Incomplete, Reason: "invalid status", ObservedAt: now}
			addRowIssue("invalid status")
			issue("invalid status")
			break
		}
		if status.HasUID {
			r.setUser(&proc, status.UID, now)
		} else {
			proc.UIDInfo = model.Reading[uint32]{State: model.Incomplete, Reason: "uid missing", ObservedAt: now}
			proc.UserInfo = model.Reading[string]{State: model.Incomplete, Reason: "uid missing", ObservedAt: now}
			addRowIssue("uid missing")
			issue("uid missing")
		}
		if status.HasVmRSS {
			proc.RSS = model.Reading[uint64]{Value: status.VmRSS, State: model.Measured, ObservedAt: now}
		}
		if status.HasVmSwap {
			proc.Swap = model.Reading[uint64]{Value: status.VmSwap, State: model.Measured, ObservedAt: now}
		} else {
			proc.Swap = model.Reading[uint64]{State: model.Incomplete, Reason: "swap missing", ObservedAt: now}
			addRowIssue("swap missing")
			issue("swap missing")
		}
		if len(status.NSpid) > 0 {
			proc.NSpid = append([]int(nil), status.NSpid...)
			innermost := status.NSpid[len(status.NSpid)-1]
			if innermost != st.PID && innermost > 0 {
				proc.ContainerPID = innermost
			}
		}
	}

	// Bounded cmdline read preserving argument boundaries.
	cmdData, truncated, cmdErr := r.readBoundedFile(r.pidPath(st.PID, "cmdline"), maxCmdlineBytes)
	if cmdErr != nil {
		state, _ := fileErrorState(cmdErr)
		switch state {
		case model.Denied:
			proc.Args = model.Reading[[]string]{State: model.Denied, Reason: "permission denied", ObservedAt: now}
			addRowIssue("cmdline denied")
			issue("cmdline denied")
		case model.Incomplete:
			proc.Args = model.Reading[[]string]{State: model.Incomplete, Reason: "missing file", ObservedAt: now}
			addRowIssue("cmdline missing")
			issue("cmdline missing")
		default:
			proc.Args = model.Reading[[]string]{State: model.Unavailable, Reason: "unavailable", ObservedAt: now}
			addRowIssue("cmdline unavailable")
			issue("cmdline unavailable")
		}
	} else {
		proc.Args = model.Reading[[]string]{
			Value:      ParseCmdline(cmdData),
			State:      model.Measured,
			ObservedAt: now,
		}
		if truncated {
			proc.Args.State = model.Incomplete
			proc.Args.Reason = "cmdline truncated"
			addRowIssue("cmdline truncated")
			issue("cmdline truncated")
		}
	}

	// Executable link; deleted markers are preserved verbatim.
	link, linkErr := r.readlink(r.pidPath(st.PID, "exe"))
	if linkErr != nil {
		state, reason := fileErrorState(linkErr)
		switch state {
		case model.Denied:
			proc.Exe = model.Reading[string]{State: model.Denied, Reason: "permission denied", ObservedAt: now}
			addRowIssue("exe denied")
			issue("exe denied")
		case model.Incomplete:
			if st.IsKernelThread() || st.State == model.ProcessZombie {
				proc.Exe = model.Reading[string]{State: model.Unavailable, Reason: "no executable", ObservedAt: now}
			} else {
				proc.Exe = model.Reading[string]{State: model.Incomplete, Reason: "missing file", ObservedAt: now}
				addRowIssue("exe missing")
				issue("exe missing")
			}
		default:
			proc.Exe = model.Reading[string]{State: model.Unavailable, Reason: reason, ObservedAt: now}
			addRowIssue("exe unavailable")
			issue("exe unavailable")
		}
	} else {
		proc.Exe = model.Reading[string]{Value: link, State: model.Measured, ObservedAt: now}
	}

	totalTicks := st.TotalTicks()
	bootOK := meta.bootID != "" && st.StartTicks > 0
	cpu, update := r.computeCPU(proc.ID, totalTicks, bootOK, now, mono, meta.clkTCK)
	proc.CPU = cpu
	return proc, update
}

func (r *Reader) setUser(proc *model.Process, uid uint32, now time.Time) {
	proc.UID = uid
	proc.UIDInfo = model.Reading[uint32]{Value: uid, State: model.Measured, ObservedAt: now}
	name, err := r.lookupUser(uid)
	if err == nil && validUserName(name) {
		proc.User = name
		proc.UserInfo = model.Reading[string]{Value: name, State: model.Measured, ObservedAt: now}
		return
	}
	numeric := strconv.FormatUint(uint64(uid), 10)
	proc.User = numeric
	proc.UserInfo = model.Reading[string]{
		Value:      numeric,
		State:      model.Measured,
		Reason:     "numeric uid fallback",
		ObservedAt: now,
	}
}

func (r *Reader) lookupUser(uid uint32) (string, error) {
	if r.hooks.LookupUser != nil {
		return r.hooks.LookupUser(uid)
	}
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

func validUserName(name string) bool {
	if name == "" || len(name) > 256 {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '\u202e' {
			return false
		}
	}
	return true
}

func (r *Reader) computeCPU(id model.ProcessID, ticks uint64, bootOK bool, now time.Time, mono time.Duration, clkTCK uint64) (model.Reading[float64], *cpuUpdate) {
	if !bootOK {
		return model.Reading[float64]{State: model.Waiting, Reason: "boot id unavailable", ObservedAt: now}, nil
	}
	update := &cpuUpdate{id: id, ticks: ticks, mono: mono}
	r.mu.Lock()
	prev, ok := r.baselines[id]
	r.mu.Unlock()
	if !ok {
		return model.Reading[float64]{State: model.Waiting, Reason: "first sample", ObservedAt: now}, update
	}
	if ticks < prev.ticks {
		return model.Reading[float64]{State: model.Waiting, Reason: "counter reset", ObservedAt: now}, update
	}
	window := mono - prev.mono
	if window <= 0 {
		return model.Reading[float64]{State: model.Waiting, Reason: "no elapsed window", ObservedAt: now}, update
	}
	if clkTCK == 0 {
		clkTCK = 100
	}
	delta := ticks - prev.ticks
	percent := float64(delta) / float64(clkTCK) / window.Seconds() * 100
	if math.IsNaN(percent) || math.IsInf(percent, 0) || percent < 0 {
		return model.Reading[float64]{State: model.Waiting, Reason: "invalid cpu sample", ObservedAt: now}, update
	}
	return model.Reading[float64]{
		Value:      percent,
		State:      model.Measured,
		ObservedAt: now,
		Window:     window,
	}, update
}

func ticksToDuration(ticks, clkTCK uint64) time.Duration {
	if clkTCK == 0 {
		clkTCK = 100
	}
	const maxDuration = time.Duration(1<<63 - 1)
	seconds := ticks / clkTCK
	remainder := ticks % clkTCK
	if seconds > uint64(maxDuration/time.Second) {
		return maxDuration
	}
	base := time.Duration(seconds) * time.Second
	part := time.Duration(remainder) * time.Second / time.Duration(clkTCK)
	if base > maxDuration-part {
		return maxDuration
	}
	return base + part
}

func (r *Reader) revalidate(pid int, id model.ProcessID) revalidateOutcome {
	data, err := r.readFile(r.pidPath(pid, "stat"))
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return revalidateDenied
		}
		return revalidateGone
	}
	st, err := ParseStat(data)
	if err != nil {
		return revalidateGone
	}
	if st.PID != pid || st.StartTicks != id.StartTicks {
		return revalidateGone
	}
	return revalidateOK
}

func (r *Reader) commitBaselines(bootID string, live map[model.ProcessID]bool, updates map[model.ProcessID]cpuBaseline, valid bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !valid || bootID == "" {
		r.baselines = make(map[model.ProcessID]cpuBaseline)
		r.lastBootID = bootID
		return
	}
	if r.lastBootID != "" && r.lastBootID != bootID {
		r.baselines = make(map[model.ProcessID]cpuBaseline)
	}
	next := make(map[model.ProcessID]cpuBaseline, len(live))
	for id := range live {
		if update, ok := updates[id]; ok {
			next[id] = update
		} else if previous, ok := r.baselines[id]; ok {
			next[id] = previous
		}
	}
	r.baselines = next
	r.lastBootID = bootID
}

func (r *Reader) invalidateBaselines() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.baselines = make(map[model.ProcessID]cpuBaseline)
	r.lastBootID = ""
}

func (r *Reader) updateSelection(live []model.Process) []model.Process {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.selected.IsZero() {
		return nil
	}
	for i := range live {
		if live[i].ID == r.selected {
			cp := live[i]
			r.selectedLast = &cp
			return nil
		}
	}
	if r.selectedLast == nil {
		return nil
	}
	exited := *r.selectedLast
	exited.RowState = model.Exited
	exited.Reason = "process exited"
	return []model.Process{exited}
}
