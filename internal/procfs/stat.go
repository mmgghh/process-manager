package procfs

import (
	"bytes"
	"errors"
	"strconv"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

// PF_KTHREAD is the kernel thread flag in /proc/<pid>/stat field 9.
const pfKThread uint64 = 0x00200000

// Stat is the parsed subset of /proc/<pid>/stat used by the collectors.
type Stat struct {
	PID        int
	Comm       string
	State      model.ProcessState
	PPID       int
	Flags      uint64
	Utime      uint64
	Stime      uint64
	Threads    int
	StartTicks uint64
	RSSPages   int64
}

// TotalTicks returns user plus system CPU ticks.
func (s Stat) TotalTicks() uint64 { return s.Utime + s.Stime }

// IsKernelThread reports whether PF_KTHREAD is set.
func (s Stat) IsKernelThread() bool { return s.Flags&pfKThread != 0 }

// ParseStat parses /proc/<pid>/stat safely, treating the last ')' as the end
// of comm so comm values containing ')', spaces, or newlines are preserved.
func ParseStat(data []byte) (Stat, error) {
	var st Stat
	open := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if open <= 0 || closeIdx <= open || closeIdx+1 > len(data) {
		return st, errors.New("procfs: malformed stat")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data[:open])))
	if err != nil || pid <= 0 {
		return st, errors.New("procfs: invalid stat pid")
	}
	comm := string(data[open+1 : closeIdx])
	if comm == "" {
		return st, errors.New("procfs: empty stat comm")
	}
	rest := data[closeIdx+1:]
	if len(rest) > 0 && rest[0] != ' ' && rest[0] != '\t' && rest[0] != '\n' {
		return st, errors.New("procfs: malformed stat separator")
	}
	fields := bytes.Fields(rest)
	if len(fields) < 22 {
		return st, errors.New("procfs: short stat")
	}
	if len(fields[0]) != 1 {
		return st, errors.New("procfs: invalid stat state")
	}
	state := parseProcState(fields[0][0])
	ppid, err := strconv.Atoi(string(fields[1]))
	if err != nil {
		return st, errors.New("procfs: invalid stat ppid")
	}
	flags, err := strconv.ParseUint(string(fields[6]), 10, 64)
	if err != nil {
		return st, errors.New("procfs: invalid stat flags")
	}
	utime, err := strconv.ParseUint(string(fields[11]), 10, 64)
	if err != nil {
		return st, errors.New("procfs: invalid stat utime")
	}
	stime, err := strconv.ParseUint(string(fields[12]), 10, 64)
	if err != nil {
		return st, errors.New("procfs: invalid stat stime")
	}
	threads, err := strconv.Atoi(string(fields[17]))
	if err != nil || threads < 0 {
		return st, errors.New("procfs: invalid stat threads")
	}
	startTicks, err := strconv.ParseUint(string(fields[19]), 10, 64)
	if err != nil {
		return st, errors.New("procfs: invalid stat starttime")
	}
	rssPages, err := strconv.ParseInt(string(fields[21]), 10, 64)
	if err != nil {
		return st, errors.New("procfs: invalid stat rss")
	}

	st = Stat{
		PID:        pid,
		Comm:       comm,
		State:      state,
		PPID:       ppid,
		Flags:      flags,
		Utime:      utime,
		Stime:      stime,
		Threads:    threads,
		StartTicks: startTicks,
		RSSPages:   rssPages,
	}
	return st, nil
}

func parseProcState(b byte) model.ProcessState {
	switch b {
	case 'R':
		return model.ProcessRunning
	case 'S':
		return model.ProcessSleeping
	case 'D':
		return model.ProcessDiskSleep
	case 'T':
		return model.ProcessStopped
	case 't':
		return model.ProcessTracingStop
	case 'Z':
		return model.ProcessZombie
	case 'X', 'x':
		return model.ProcessDead
	case 'I':
		return model.ProcessIdle
	case 'K', 'W', 'P':
		return model.ProcessState(string([]byte{b}))
	default:
		return model.ProcessUnknown
	}
}
