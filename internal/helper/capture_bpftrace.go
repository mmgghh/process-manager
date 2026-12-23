package helper

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

var (
	errCaptureMalformed   = errors.New("capture: malformed record")
	errCaptureOutOfOrder  = errors.New("capture: out-of-order record")
	errCaptureBeforeReady = errors.New("capture: record before ready")
)

type captureRecordKind uint8

const (
	recordBlank captureRecordKind = iota
	recordReady
	recordEvent
	recordUnsupported
	recordLost
)

type captureRecord struct {
	Kind      captureRecordKind
	At        time.Time
	PID       int
	Protocol  model.Transport
	Direction string
	Family    int
	Local     netip.AddrPort
	Remote    netip.AddrPort
	Bytes     uint64
	CgroupID  uint64
	NetNS     uint64
	Dropped   uint64
	RawFamily int
}

type captureParser struct {
	now       func() time.Time
	ready     bool
	sawData   bool
	haveBase  bool
	baseNsecs uint64
	baseAt    time.Time
	haveNsecs bool
	lastNsecs uint64
}

func newCaptureParser(now func() time.Time) *captureParser {
	if now == nil {
		now = time.Now
	}
	return &captureParser{now: now}
}

func parseCaptureTimestamp(raw string) (uint64, error) {
	if raw == "" {
		return 0, errCaptureMalformed
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, errCaptureMalformed
		}
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, errCaptureMalformed
	}
	return v, nil
}

func parseCaptureUint64(raw string) (uint64, error) {
	if raw == "" {
		return 0, errCaptureMalformed
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, errCaptureMalformed
	}
	return v, nil
}

func parseCaptureInt(raw string) (int, error) {
	if raw == "" {
		return 0, errCaptureMalformed
	}
	v, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || v < 0 {
		return 0, errCaptureMalformed
	}
	return int(v), nil
}

func parseCaptureProto(raw string) (model.Transport, error) {
	switch raw {
	case "tcp":
		return model.TransportTCP, nil
	case "udp":
		return model.TransportUDP, nil
	default:
		return "", errCaptureMalformed
	}
}

func parseCaptureDir(raw string) (string, error) {
	switch raw {
	case "sent", "recv":
		return raw, nil
	default:
		return "", errCaptureMalformed
	}
}

// isBPFtraceAttachPreamble recognizes the single informational line emitted
// by Debian bpftrace 0.23.2 on stdout before BEGIN ("Attaching N probes...").
// It is accepted only before PM_READY; strict numeric grammar prevents using
// it as a channel for arbitrary backend output.
func isBPFtraceAttachPreamble(line string) bool {
	if !strings.HasPrefix(line, "Attaching ") || !strings.HasSuffix(line, " probes...") {
		return false
	}
	n := strings.TrimSuffix(strings.TrimPrefix(line, "Attaching "), " probes...")
	if n == "" {
		return false
	}
	for _, r := range n {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func parseCaptureAddr(family int, raw string) (netip.Addr, error) {
	switch family {
	case 4:
		addr, err := netip.ParseAddr(raw)
		if err != nil || !addr.Is4() || addr.Zone() != "" {
			return netip.Addr{}, errCaptureMalformed
		}
		return addr, nil
	case 6:
		if len(raw) != 32 {
			return netip.Addr{}, errCaptureMalformed
		}
		bytes, err := hex.DecodeString(raw)
		if err != nil || len(bytes) != 16 {
			return netip.Addr{}, errCaptureMalformed
		}
		var arr [16]byte
		copy(arr[:], bytes)
		addr := netip.AddrFrom16(arr)
		if !addr.Is6() || addr.Zone() != "" {
			return netip.Addr{}, errCaptureMalformed
		}
		return addr, nil
	default:
		return netip.Addr{}, errCaptureMalformed
	}
}

func (p *captureParser) applyTimestamp(nsecs uint64) (time.Time, error) {
	if p.haveNsecs && nsecs < p.lastNsecs {
		return time.Time{}, errCaptureOutOfOrder
	}
	p.haveNsecs = true
	p.lastNsecs = nsecs
	if !p.haveBase {
		p.haveBase = true
		p.baseNsecs = nsecs
		p.baseAt = p.now()
		return p.baseAt, nil
	}
	delta := nsecs - p.baseNsecs
	if delta > uint64(24*time.Hour) {
		return time.Time{}, errCaptureMalformed
	}
	return p.baseAt.Add(time.Duration(delta)), nil
}

func (p *captureParser) parse(line string) (captureRecord, error) {
	if line == "" {
		return captureRecord{Kind: recordBlank}, nil
	}
	if !p.ready && !p.sawData && isBPFtraceAttachPreamble(line) {
		return captureRecord{Kind: recordBlank}, nil
	}
	if strings.HasPrefix(line, "Lost ") {
		if !strings.HasSuffix(line, " events") {
			return captureRecord{}, errCaptureMalformed
		}
		countRaw := strings.TrimSuffix(strings.TrimPrefix(line, "Lost "), " events")
		if countRaw == "" {
			return captureRecord{}, errCaptureMalformed
		}
		count, err := parseCaptureUint64(countRaw)
		if err != nil {
			return captureRecord{}, errCaptureMalformed
		}
		if !p.ready {
			return captureRecord{}, errCaptureBeforeReady
		}
		p.sawData = true
		return captureRecord{Kind: recordLost, At: p.now(), Dropped: count}, nil
	}
	parts := strings.Split(line, "|")
	if len(parts) < 2 {
		return captureRecord{}, errCaptureMalformed
	}
	if parts[1] != "v1" {
		return captureRecord{}, errCaptureMalformed
	}
	switch parts[0] {
	case "PM_READY":
		if len(parts) != 2 {
			return captureRecord{}, errCaptureMalformed
		}
		if p.ready || p.sawData {
			return captureRecord{}, errCaptureOutOfOrder
		}
		p.ready = true
		return captureRecord{Kind: recordReady, At: p.now()}, nil
	case "PM_EVT":
		if len(parts) != 14 {
			return captureRecord{}, errCaptureMalformed
		}
		if !p.ready {
			return captureRecord{}, errCaptureBeforeReady
		}
		nsecs, err := parseCaptureTimestamp(parts[2])
		if err != nil {
			return captureRecord{}, err
		}
		at, err := p.applyTimestamp(nsecs)
		if err != nil {
			return captureRecord{}, err
		}
		pid, err := parseCaptureInt(parts[3])
		if err != nil {
			return captureRecord{}, err
		}
		proto, err := parseCaptureProto(parts[4])
		if err != nil {
			return captureRecord{}, err
		}
		dir, err := parseCaptureDir(parts[5])
		if err != nil {
			return captureRecord{}, err
		}
		family, err := parseCaptureInt(parts[6])
		if err != nil || (family != 4 && family != 6) {
			return captureRecord{}, errCaptureMalformed
		}
		localAddr, err := parseCaptureAddr(family, parts[7])
		if err != nil {
			return captureRecord{}, err
		}
		lport, err := parseCaptureUint64(parts[8])
		if err != nil || lport > 65535 {
			return captureRecord{}, errCaptureMalformed
		}
		remoteAddr, err := parseCaptureAddr(family, parts[9])
		if err != nil {
			return captureRecord{}, err
		}
		rport, err := parseCaptureUint64(parts[10])
		if err != nil || rport > 65535 {
			return captureRecord{}, errCaptureMalformed
		}
		nbytes, err := parseCaptureUint64(parts[11])
		if err != nil || nbytes == 0 {
			return captureRecord{}, errCaptureMalformed
		}
		cgroupID, err := parseCaptureUint64(parts[12])
		if err != nil {
			return captureRecord{}, err
		}
		netns, err := parseCaptureUint64(parts[13])
		if err != nil {
			return captureRecord{}, err
		}
		p.sawData = true
		return captureRecord{
			Kind:      recordEvent,
			At:        at,
			PID:       pid,
			Protocol:  proto,
			Direction: dir,
			Family:    family,
			Local:     netip.AddrPortFrom(localAddr, uint16(lport)),
			Remote:    netip.AddrPortFrom(remoteAddr, uint16(rport)),
			Bytes:     nbytes,
			CgroupID:  cgroupID,
			NetNS:     netns,
		}, nil
	case "PM_UNSUP":
		if len(parts) != 10 {
			return captureRecord{}, errCaptureMalformed
		}
		if !p.ready {
			return captureRecord{}, errCaptureBeforeReady
		}
		nsecs, err := parseCaptureTimestamp(parts[2])
		if err != nil {
			return captureRecord{}, err
		}
		at, err := p.applyTimestamp(nsecs)
		if err != nil {
			return captureRecord{}, err
		}
		pid, err := parseCaptureInt(parts[3])
		if err != nil {
			return captureRecord{}, err
		}
		proto, err := parseCaptureProto(parts[4])
		if err != nil {
			return captureRecord{}, err
		}
		dir, err := parseCaptureDir(parts[5])
		if err != nil {
			return captureRecord{}, err
		}
		nbytes, err := parseCaptureUint64(parts[6])
		if err != nil || nbytes == 0 {
			return captureRecord{}, errCaptureMalformed
		}
		cgroupID, err := parseCaptureUint64(parts[7])
		if err != nil {
			return captureRecord{}, err
		}
		netns, err := parseCaptureUint64(parts[8])
		if err != nil {
			return captureRecord{}, err
		}
		family, err := parseCaptureInt(parts[9])
		if err != nil || family < 0 {
			return captureRecord{}, errCaptureMalformed
		}
		p.sawData = true
		return captureRecord{
			Kind:      recordUnsupported,
			At:        at,
			PID:       pid,
			Protocol:  proto,
			Direction: dir,
			Bytes:     nbytes,
			CgroupID:  cgroupID,
			NetNS:     netns,
			RawFamily: family,
		}, nil
	default:
		return captureRecord{}, errCaptureMalformed
	}
}

func procfsRoot(deps Deps) procfs.Root {
	r := deps.resolved().ProcRoot
	if r == "" {
		r = procfs.DefaultRoot
	}
	return r
}

type pendingFlow struct {
	sent     uint64
	received uint64
	at       time.Time
}

type captureSupervisor struct {
	opts  captureOptions
	req   capture.CaptureRequest
	limit capture.Limits
	out   chan<- capture.Event
	now   func() time.Time

	parser        *captureParser
	flowSeen      map[capture.FlowKey]struct{}
	pending       map[capture.FlowKey]*pendingFlow
	coverage      capture.Coverage
	observations  uint64
	coverageDirty bool

	startedAt time.Time
	ready     bool
}

func (s *captureSupervisor) emit(ev capture.Event) {
	select {
	case s.out <- ev:
	case <-time.After(2 * time.Second):
	}
}

func (s *captureSupervisor) flush() {
	if len(s.pending) > 0 {
		keys := make([]capture.FlowKey, 0, len(s.pending))
		for k := range s.pending {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].Protocol != keys[j].Protocol {
				return keys[i].Protocol < keys[j].Protocol
			}
			if ls, lj := keys[i].Local.String(), keys[j].Local.String(); ls != lj {
				return ls < lj
			}
			return keys[i].Remote.String() < keys[j].Remote.String()
		})
		for _, k := range keys {
			pf := s.pending[k]
			obs := capture.Observation{
				At:       pf.at,
				Protocol: k.Protocol,
				Local:    k.Local,
				Remote:   k.Remote,
				Sent:     pf.sent,
				Received: pf.received,
				Coverage: capture.CoverageObservedInScope,
			}
			s.emit(capture.Event{Observation: &obs})
		}
		s.pending = make(map[capture.FlowKey]*pendingFlow)
	}
	if s.coverageDirty {
		cov := s.coverage
		s.emit(capture.Event{Coverage: &cov})
		s.coverageDirty = false
	}
}

func (s *captureSupervisor) summary(reason capture.CompletionReason, message string) *capture.CaptureSummary {
	ended := s.now()
	if ended.Before(s.startedAt) {
		ended = s.startedAt
	}
	return &capture.CaptureSummary{
		Reason:       reason,
		Message:      message,
		Provider:     "bpftrace",
		ByteScope:    capture.ByteScopeSocketAppBytes,
		StartedAt:    s.startedAt,
		EndedAt:      ended,
		Duration:     s.req.Duration,
		Observations: s.observations,
		Flows:        uint64(len(s.flowSeen)),
		Coverage:     s.coverage,
	}
}

func (s *captureSupervisor) emitSummary(reason capture.CompletionReason, message string) {
	s.emit(capture.Event{Summary: s.summary(reason, message)})
}

func (s *captureSupervisor) matchTargetScope(rec captureRecord) bool {
	target := s.req.Target
	switch {
	case target.Process != nil:
		return rec.PID == target.Process.PID
	case target.Port != nil:
		scope := target.Port
		if rec.NetNS != scope.NetNSInode || rec.Local.Port() != scope.LocalPort {
			return false
		}
		if !protocolIn(scope.Protocols, rec.Protocol) {
			return false
		}
		if scope.BindAddr.IsValid() {
			if scope.BindAddr.IsUnspecified() {
				if scope.BindAddr.Is4() != rec.Local.Addr().Is4() {
					return false
				}
			} else if scope.BindAddr != rec.Local.Addr() {
				return false
			}
		}
		return true
	case target.Container != nil:
		scope := target.Container
		return rec.CgroupID == scope.CgroupID && rec.NetNS == scope.NetNSInode
	default:
		return false
	}
}

func protocolIn(list []model.Transport, p model.Transport) bool {
	for _, candidate := range list {
		if candidate == p {
			return true
		}
	}
	return false
}

func (s *captureSupervisor) acceptRecord(rec captureRecord) (capture.CompletionReason, string, bool) {
	switch rec.Kind {
	case recordEvent:
		if !s.matchTargetScope(rec) {
			s.coverage.OutOfScope++
			s.coverageDirty = true
			return "", "", true
		}
		if !protocolIn(s.req.Protocols, rec.Protocol) {
			return "", "", true
		}
		if s.req.RemoteAddr.IsValid() && rec.Remote.Addr() != s.req.RemoteAddr {
			return "", "", true
		}
		if s.req.RemotePort != 0 && rec.Remote.Port() != s.req.RemotePort {
			return "", "", true
		}
		key := capture.FlowKey{Protocol: rec.Protocol, Local: rec.Local, Remote: rec.Remote}
		if _, ok := s.flowSeen[key]; !ok {
			if len(s.flowSeen) >= s.limit.MaxFlows {
				return capture.ReasonProviderError, "capture flow limit exceeded", false
			}
			s.flowSeen[key] = struct{}{}
		}
		pf := s.pending[key]
		if pf == nil {
			pf = &pendingFlow{}
			s.pending[key] = pf
		}
		if rec.Direction == "sent" {
			pf.sent += rec.Bytes
		} else {
			pf.received += rec.Bytes
		}
		pf.at = rec.At
		s.coverage.ObservedInScope++
		s.coverageDirty = true
		s.observations++
		return "", "", true
	case recordUnsupported:
		if !s.matchTargetScope(rec) {
			s.coverage.OutOfScope++
		} else if protocolIn(s.req.Protocols, rec.Protocol) {
			s.coverage.Unsupported++
		}
		s.coverageDirty = true
		return "", "", true
	case recordLost:
		s.coverage.Dropped += rec.Dropped
		s.coverageDirty = true
		return "", "", true
	default:
		return "", "", true
	}
}

type captureLineResult struct {
	line string
	err  error
}

func (p *bpftraceProvider) superviseCapture(ctx context.Context, req capture.CaptureRequest, script string, out chan<- capture.Event) {
	defer close(out)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	opts := p.opts
	s := &captureSupervisor{
		opts:      opts,
		req:       req,
		limit:     opts.Limits,
		out:       out,
		now:       opts.Now,
		parser:    newCaptureParser(opts.Now),
		flowSeen:  make(map[capture.FlowKey]struct{}),
		pending:   make(map[capture.FlowKey]*pendingFlow),
		startedAt: opts.Now(),
	}
	scriptPath, err := p.writeFixedScript(script, "process-manager-capture-*.bt")
	if err != nil {
		s.emitSummary(capture.ReasonProviderError, "capture script unavailable")
		return
	}
	defer os.Remove(scriptPath)

	outR, outW, err := os.Pipe()
	if err != nil {
		s.emitSummary(capture.ReasonProviderError, "capture output unavailable")
		return
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		s.emitSummary(capture.ReasonProviderError, "capture diagnostics unavailable")
		return
	}
	cmd := exec.Command(opts.BackendPath, "-B", "line", scriptPath)
	cmd.Env = opts.backendEnv()
	cmd.Stdout = outW
	cmd.Stderr = errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	if err := cmd.Start(); err != nil {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		if os.IsNotExist(err) || errors.Is(err, os.ErrPermission) {
			s.emitSummary(capture.ReasonProviderUnavailable, "capture backend unavailable")
		} else {
			s.emitSummary(capture.ReasonProviderError, "capture backend failed to start")
		}
		return
	}
	pgid := cmd.Process.Pid
	_ = outW.Close()
	_ = errW.Close()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		var sink limitedBuffer
		sink.limit = 8 << 10
		_, _ = io.Copy(&sink, errR)
		_ = errR.Close()
	}()

	lines := make(chan captureLineResult, 16)
	stopRead := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(lines)
		lr := capture.NewBoundedLineReader(outR, opts.Limits)
		for {
			line, err := lr.ReadLine()
			if err != nil {
				if errors.Is(err, io.EOF) {
					return
				}
				select {
				case lines <- captureLineResult{err: err}:
				case <-stopRead:
				}
				return
			}
			select {
			case lines <- captureLineResult{line: string(line)}:
			case <-stopRead:
				return
			}
		}
	}()

	var waitErr error
	processExited := false
	linesClosed := false
	exitPending := false
	finished := false
	exitOutcome := func() (capture.CompletionReason, string) {
		if !s.ready {
			return capture.ReasonProviderError, "capture backend exited before ready"
		}
		if waitErr == nil {
			return capture.ReasonCompleted, "capture backend exited"
		}
		return capture.ReasonProviderError, "capture backend failed"
	}

	startupTimer := time.NewTimer(opts.StartupTimeout)
	durationTimer := time.NewTimer(time.Hour)
	if !durationTimer.Stop() {
		<-durationTimer.C
	}
	flushTicker := time.NewTicker(opts.FlushInterval)
	targetTicker := time.NewTicker(opts.TargetPoll)
	defer startupTimer.Stop()
	defer durationTimer.Stop()
	defer flushTicker.Stop()
	defer targetTicker.Stop()

	var finish func(reason capture.CompletionReason, message string)
	finish = func(reason capture.CompletionReason, message string) {
		if finished {
			return
		}
		finished = true
		startupTimer.Stop()
		durationTimer.Stop()
		flushTicker.Stop()
		targetTicker.Stop()
		// Parse lines already queued so their observations are retained.
		for {
			select {
			case res, ok := <-lines:
				if !ok {
					linesClosed = true
					goto drained
				}
				if res.err == nil {
					_, _, _ = s.handleLine(res.line)
				}
			default:
				goto drained
			}
		}
	drained:
		// Clean up the entire backend process group: SIGTERM, grace, SIGKILL.
		if pgid > 0 && pgid != os.Getpid() {
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
			if !processExited {
				select {
				case werr := <-waitCh:
					processExited = true
					waitErr = werr
				case <-time.After(opts.KillGrace):
				}
			} else {
				time.Sleep(minDuration(opts.KillGrace, 20*time.Millisecond))
			}
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			if !processExited {
				select {
				case werr := <-waitCh:
					processExited = true
					waitErr = werr
				case <-time.After(5 * time.Second):
				}
			}
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if err := syscall.Kill(-pgid, 0); err != nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		_ = waitErr
		close(stopRead)
		_ = outR.Close()
		_ = errR.Close()
		select {
		case <-readerDone:
		case <-time.After(time.Second):
		}
		select {
		case <-stderrDone:
		case <-time.After(500 * time.Millisecond):
		}
		s.flush()
		s.emitSummary(reason, message)
	}

	stopReason := func() (capture.CompletionReason, string) {
		if !opts.TargetAlive(req.Target) {
			return capture.ReasonTargetExited, "target exited"
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return capture.ReasonExpired, "capture duration elapsed"
		}
		return capture.ReasonCancelled, "capture stopped"
	}

	for {
		select {
		case <-ctx.Done():
			reason, msg := stopReason()
			finish(reason, msg)
			return
		case err := <-waitCh:
			processExited = true
			waitErr = err
			exitPending = true
			if pgid > 0 && pgid != os.Getpid() {
				_ = syscall.Kill(-pgid, syscall.SIGTERM)
				go func() {
					time.Sleep(opts.KillGrace)
					_ = syscall.Kill(-pgid, syscall.SIGKILL)
				}()
			}
		case res, ok := <-lines:
			if !ok {
				linesClosed = true
				if exitPending {
					reason, msg := exitOutcome()
					finish(reason, msg)
					return
				}
				if !processExited {
					select {
					case err := <-waitCh:
						processExited = true
						waitErr = err
						exitPending = true
						reason, msg := exitOutcome()
						finish(reason, msg)
						return
					case <-time.After(150 * time.Millisecond):
					}
					finish(capture.ReasonProviderError, "capture backend output ended")
					return
				}
				continue
			}
			if res.err != nil {
				msg := "malformed backend output"
				switch {
				case errors.Is(res.err, capture.ErrLineTooLong):
					msg = "capture line limit exceeded"
				case errors.Is(res.err, capture.ErrOutputLimit):
					msg = "capture output limit exceeded"
				case errors.Is(res.err, capture.ErrRecordLimit):
					msg = "capture record limit exceeded"
				}
				finish(capture.ReasonProviderError, msg)
				return
			}
			wasReady := s.ready
			reason, msg, ok := s.handleLine(res.line)
			if !ok {
				finish(reason, msg)
				return
			}
			if !wasReady && s.ready {
				startupTimer.Stop()
				durationTimer.Reset(s.req.Duration)
			}
			if exitPending && linesClosed {
				reason, msg := exitOutcome()
				finish(reason, msg)
				return
			}
		case <-durationTimer.C:
			finish(capture.ReasonExpired, "capture duration elapsed")
			return
		case <-startupTimer.C:
			if !s.ready {
				finish(capture.ReasonProviderError, "capture backend not ready")
				return
			}
		case <-flushTicker.C:
			if s.ready {
				s.flush()
			}
		case <-targetTicker.C:
			if s.ready && !opts.TargetAlive(req.Target) {
				finish(capture.ReasonTargetExited, "target exited")
				return
			}
		}
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func (s *captureSupervisor) handleLine(line string) (capture.CompletionReason, string, bool) {
	rec, err := s.parser.parse(line)
	if err != nil {
		switch {
		case errors.Is(err, errCaptureOutOfOrder):
			return capture.ReasonProviderError, "out-of-order backend record", false
		case errors.Is(err, errCaptureBeforeReady):
			return capture.ReasonProviderError, "record before backend ready", false
		default:
			return capture.ReasonProviderError, "malformed backend record", false
		}
	}
	switch rec.Kind {
	case recordBlank:
		return "", "", true
	case recordReady:
		if s.ready {
			return capture.ReasonProviderError, "duplicate backend ready record", false
		}
		s.ready = true
		if !s.opts.TargetAlive(s.req.Target) {
			return capture.ReasonTargetExited, "target exited", false
		}
		return "", "", true
	case recordEvent, recordUnsupported, recordLost:
		return s.acceptRecord(rec)
	default:
		return "", "", true
	}
}
