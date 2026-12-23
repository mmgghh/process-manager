package helper

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

const (
	// CaptureBackendPath is the exact root-owned capture backend executable.
	// It is never resolved through PATH.
	CaptureBackendPath = "/usr/bin/bpftrace"
	// CaptureBackendVersion is the tested Debian 13 bpftrace version.
	CaptureBackendVersion = "bpftrace v0.23.2"
	CaptureBTFPath        = "/sys/kernel/btf/vmlinux"
	CaptureLockdownPath   = "/sys/kernel/security/lockdown"
	CaptureCgroupPath     = "/sys/fs/cgroup/cgroup.controllers"
)

// probeResult is the bounded result of a fixed backend diagnostic command.
type probeResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

// captureOptions holds production defaults plus deterministic test seams.
type captureOptions struct {
	BackendPath    string
	EUID           func() int
	Stat           func(string) (os.FileInfo, error)
	ReadFile       func(string) ([]byte, error)
	ProbeRunner    func(ctx context.Context, path string, args []string, timeout time.Duration) (probeResult, error)
	Now            func() time.Time
	Limits         capture.Limits
	FlushInterval  time.Duration
	KillGrace      time.Duration
	StartupTimeout time.Duration
	TargetPoll     time.Duration
	TargetAlive    func(model.CaptureTarget) bool
	TempDir        string
	BackendEnv     []string
}

func defaultCaptureOptions(deps Deps) captureOptions {
	d := deps.resolved()
	return captureOptions{
		BackendPath:    CaptureBackendPath,
		EUID:           os.Geteuid,
		Stat:           os.Stat,
		ReadFile:       os.ReadFile,
		ProbeRunner:    defaultProbeRunner,
		Now:            d.Now,
		Limits:         capture.DefaultLimits(),
		FlushInterval:  250 * time.Millisecond,
		KillGrace:      750 * time.Millisecond,
		StartupTimeout: 10 * time.Second,
		TargetPoll:     100 * time.Millisecond,
		TargetAlive: func(target model.CaptureTarget) bool {
			return targetProcessAlive(procfsRoot(deps), target)
		},
	}
}

func (o captureOptions) normalized() captureOptions {
	if o.BackendPath == "" {
		o.BackendPath = CaptureBackendPath
	}
	if o.EUID == nil {
		o.EUID = os.Geteuid
	}
	if o.Stat == nil {
		o.Stat = os.Stat
	}
	if o.ReadFile == nil {
		o.ReadFile = os.ReadFile
	}
	if o.ProbeRunner == nil {
		o.ProbeRunner = defaultProbeRunner
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Limits = o.Limits.Normalize()
	if o.FlushInterval <= 0 {
		o.FlushInterval = 250 * time.Millisecond
	}
	if o.KillGrace <= 0 {
		o.KillGrace = 750 * time.Millisecond
	}
	if o.StartupTimeout <= 0 {
		o.StartupTimeout = 10 * time.Second
	}
	if o.TargetPoll <= 0 {
		o.TargetPoll = 100 * time.Millisecond
	}
	return o
}

func defaultProbeRunner(ctx context.Context, path string, args []string, timeout time.Duration) (probeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, path, args...)
	cmd.Env = []string{"LC_ALL=C", "LANG=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	var stdout, stderr limitedBuffer
	stdout.limit = 64 << 10
	stderr.limit = 64 << 10
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := probeResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		result.ExitCode = 0
		return result, nil
	case errors.As(err, &exitErr):
		result.ExitCode = exitErr.ExitCode()
		return result, nil
	default:
		return result, err
	}
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	remaining := l.limit - l.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			l.buf.Write(p[:remaining])
		} else {
			l.buf.Write(p)
		}
	}
	// Always report full consumption so the child is not blocked by a full
	// diagnostic buffer; excess bytes are discarded.
	return len(p), nil
}

func (l *limitedBuffer) Bytes() []byte { return append([]byte(nil), l.buf.Bytes()...) }

// bpftraceProvider is the fixed-script bpftrace capture.Provider. Capabilities
// are probed once for the helper lifetime and cheap conditions are rechecked
// at every capture start.
type bpftraceProvider struct {
	opts captureOptions

	mu        sync.Mutex
	probed    bool
	probeCaps capture.Capabilities
}

// NewCaptureProvider creates the selected fixed bpftrace capture provider.
// The helper runner wires it into Deps.CaptureProvider; tests may construct
// the unexported provider with injected seams for deterministic fake backends.
func NewCaptureProvider(deps Deps) capture.Provider {
	return newBpftraceProvider(defaultCaptureOptions(deps))
}

func newBpftraceProvider(opts captureOptions) *bpftraceProvider {
	return &bpftraceProvider{opts: opts.normalized()}
}

func cloneCapabilities(c capture.Capabilities) capture.Capabilities {
	out := c
	out.Reasons = append([]model.Reading[string](nil), c.Reasons...)
	return out
}

func capsReason(caps capture.Capabilities) string {
	for _, r := range caps.Reasons {
		if r.State != model.Measured && r.Reason != "" {
			return r.Reason
		}
	}
	for _, r := range caps.Reasons {
		if r.Reason != "" {
			return r.Reason
		}
	}
	return "capture provider unavailable"
}

func capabilityFailure(state model.DataState, reason string) capture.Capabilities {
	return capture.Capabilities{
		Available: false,
		Provider:  "bpftrace",
		ByteScope: capture.ByteScopeSocketAppBytes,
		Reasons: []model.Reading[string]{{
			State:  state,
			Reason: reason,
		}},
	}
}

func capabilityReady() capture.Capabilities {
	return capture.Capabilities{
		Available: true,
		Provider:  "bpftrace",
		ByteScope: capture.ByteScopeSocketAppBytes,
		Reasons: []model.Reading[string]{{
			State:  model.Measured,
			Value:  "bpftrace v0.23.2",
			Reason: "bpftrace version, BTF, root, and smoke probe passed",
		}},
	}
}

// Probe implements capture.Provider. The first result is cached for the
// helper lifetime; a context cancellation before completion is not cached.
func (p *bpftraceProvider) Probe(ctx context.Context) (capture.Capabilities, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return capture.Capabilities{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.probed {
		return cloneCapabilities(p.probeCaps), nil
	}
	caps, err := p.runProbe(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return capture.Capabilities{}, ctxErr
		}
		return capture.Capabilities{}, err
	}
	p.probed = true
	p.probeCaps = cloneCapabilities(caps)
	return cloneCapabilities(caps), nil
}

func (p *bpftraceProvider) runProbe(ctx context.Context) (capture.Capabilities, error) {
	opts := p.opts
	info, err := opts.Stat(opts.BackendPath)
	if err != nil {
		if os.IsNotExist(err) {
			return capabilityFailure(model.Unavailable, "missing executable"), nil
		}
		return capabilityFailure(model.Denied, "executable not accessible"), nil
	}
	if !info.Mode().IsRegular() {
		return capabilityFailure(model.Unavailable, "executable is not a regular file"), nil
	}
	if info.Mode().Perm()&0o111 == 0 {
		return capabilityFailure(model.Unavailable, "executable not executable"), nil
	}
	if err := ctx.Err(); err != nil {
		return capture.Capabilities{}, err
	}

	res, err := opts.ProbeRunner(ctx, opts.BackendPath, []string{"--version"}, 5*time.Second)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return capture.Capabilities{}, ctxErr
		}
		return capabilityFailure(model.Unavailable, "version probe failed"), nil
	}
	version := strings.TrimSpace(string(res.Stdout))
	if res.ExitCode != 0 || version != CaptureBackendVersion {
		return capabilityFailure(model.Unavailable, "unsupported bpftrace version"), nil
	}

	btf, err := opts.Stat(CaptureBTFPath)
	if err != nil || btf.Size() <= 0 || !btf.Mode().IsRegular() {
		return capabilityFailure(model.Unavailable, "kernel BTF unavailable"), nil
	}
	if data, err := opts.ReadFile(CaptureLockdownPath); err == nil {
		text := strings.TrimSpace(string(data))
		if text != "" && !strings.Contains(text, "[none]") {
			return capabilityFailure(model.Denied, "kernel lockdown active"), nil
		}
	}
	if cg, err := opts.ReadFile(CaptureCgroupPath); err != nil || len(cg) == 0 {
		return capabilityFailure(model.Unavailable, "cgroup v2 unavailable"), nil
	}
	if opts.EUID() != 0 {
		return capabilityFailure(model.Denied, "root required for BPF probe"), nil
	}
	if err := ctx.Err(); err != nil {
		return capture.Capabilities{}, err
	}

	smokePath, err := p.writeFixedScript(smokeScriptTemplate, "process-manager-smoke-*.bt")
	if err != nil {
		return capabilityFailure(model.Unavailable, "smoke probe setup failed"), nil
	}
	defer os.Remove(smokePath)
	smoke, err := opts.ProbeRunner(ctx, opts.BackendPath, []string{"-B", "line", smokePath}, 15*time.Second)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return capture.Capabilities{}, ctxErr
		}
		return capabilityFailure(model.Unavailable, "smoke probe failed"), nil
	}
	if smoke.ExitCode != 0 || !bytes.Contains(smoke.Stdout, []byte("PM_READY|v1")) {
		return capabilityFailure(model.Unavailable, "smoke probe failed"), nil
	}
	return capabilityReady(), nil
}

func (p *bpftraceProvider) writeFixedScript(content, pattern string) (string, error) {
	dir := p.opts.TempDir
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := file.WriteString(content); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func (p *bpftraceProvider) cheapRecheck() (string, bool) {
	opts := p.opts
	if opts.EUID() != 0 {
		return "root required for BPF probe", false
	}
	info, err := opts.Stat(opts.BackendPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "missing executable", false
		}
		return "executable not accessible", false
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "executable not executable", false
	}
	if btf, err := opts.Stat(CaptureBTFPath); err != nil || btf.Size() <= 0 {
		return "kernel BTF unavailable", false
	}
	if cg, err := opts.ReadFile(CaptureCgroupPath); err != nil || len(cg) == 0 {
		return "cgroup v2 unavailable", false
	}
	if data, err := opts.ReadFile(CaptureLockdownPath); err == nil {
		text := strings.TrimSpace(string(data))
		if text != "" && !strings.Contains(text, "[none]") {
			return "kernel lockdown active", false
		}
	}
	return "", true
}

// Capture implements capture.Provider. Requests are normalized before any
// backend process starts; target identity comes from the pinned helper scope.
func (p *bpftraceProvider) Capture(ctx context.Context, req capture.CaptureRequest) (<-chan capture.Event, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, err := capture.NormalizeRequest(req)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	caps, perr := p.Probe(ctx)
	if perr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return p.oneShotSummary(p.opts.Now(), normalized.Duration, capture.CaptureSummary{
			Reason:    capture.ReasonProviderError,
			Message:   "capture probe failed",
			Provider:  "bpftrace",
			ByteScope: capture.ByteScopeSocketAppBytes,
		}), nil
	}
	now := p.opts.Now()
	if !caps.Available {
		return p.oneShotSummary(now, normalized.Duration, capture.CaptureSummary{
			Reason:    capture.ReasonProviderUnavailable,
			Message:   capsReason(caps),
			Provider:  "bpftrace",
			ByteScope: capture.ByteScopeSocketAppBytes,
		}), nil
	}
	if reason, ok := p.cheapRecheck(); !ok {
		return p.oneShotSummary(now, normalized.Duration, capture.CaptureSummary{
			Reason:    capture.ReasonProviderUnavailable,
			Message:   reason,
			Provider:  "bpftrace",
			ByteScope: capture.ByteScopeSocketAppBytes,
		}), nil
	}
	params := scriptParamsFor(normalized)
	script, err := renderCaptureScript(params)
	if err != nil {
		return p.oneShotSummary(now, normalized.Duration, capture.CaptureSummary{
			Reason:    capture.ReasonProviderError,
			Message:   "invalid capture script parameters",
			Provider:  "bpftrace",
			ByteScope: capture.ByteScopeSocketAppBytes,
		}), nil
	}
	out := make(chan capture.Event, 8)
	go p.superviseCapture(ctx, normalized, script, out)
	return out, nil
}

func scriptParamsFor(req capture.CaptureRequest) captureScriptParams {
	params := captureScriptParams{
		Protocol: protocolCode(req.Protocols),
	}
	switch {
	case req.Target.Process != nil:
		params.PID = req.Target.Process.PID
	case req.Target.Port != nil:
		params.Port = req.Target.Port.LocalPort
		params.NetNS = req.Target.Port.NetNSInode
	case req.Target.Container != nil:
		params.CgroupID = req.Target.Container.CgroupID
		params.NetNS = req.Target.Container.NetNSInode
	}
	return params
}

func protocolCode(protocols []model.Transport) int {
	hasTCP, hasUDP := false, false
	for _, p := range protocols {
		switch p {
		case model.TransportTCP:
			hasTCP = true
		case model.TransportUDP:
			hasUDP = true
		}
	}
	switch {
	case hasTCP && hasUDP:
		return 0
	case hasUDP:
		return 2
	case hasTCP:
		return 1
	default:
		return 0
	}
}

func (p *bpftraceProvider) oneShotSummary(now time.Time, duration time.Duration, summary capture.CaptureSummary) <-chan capture.Event {
	out := make(chan capture.Event, 1)
	if summary.StartedAt.IsZero() {
		summary.StartedAt = now
	}
	if summary.EndedAt.IsZero() {
		summary.EndedAt = now
	}
	if summary.Duration == 0 {
		summary.Duration = duration
	}
	out <- capture.Event{Summary: &summary}
	close(out)
	return out
}

func targetProcessAlive(root procfs.Root, target model.CaptureTarget) bool {
	var id model.ProcessID
	switch {
	case target.Process != nil:
		id = *target.Process
	case target.Container != nil:
		id = target.Container.InitProcess
	default:
		return true
	}
	if id.IsZero() {
		return false
	}
	boot, err := root.ReadBootID()
	if err != nil || boot != id.BootID {
		return false
	}
	ticks, err := root.ReadStartTicks(id.PID)
	if err != nil {
		return false
	}
	return ticks == id.StartTicks
}

func (o captureOptions) backendEnv() []string {
	base := []string{
		"LC_ALL=C",
		"LANG=C",
		"PATH=/usr/sbin:/usr/bin:/sbin:/bin",
	}
	if len(o.BackendEnv) > 0 {
		base = append(base, o.BackendEnv...)
	}
	return base
}

var _ capture.Provider = (*bpftraceProvider)(nil)
