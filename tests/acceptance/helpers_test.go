package acceptance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/sockets"
)

const (
	acceptanceHelperPath  = "/usr/libexec/process-manager/helper"
	acceptanceSudoersPath = "/etc/sudoers.d/process-manager"
	acceptanceSudoPath    = "/usr/bin/sudo"
	acceptanceRunLabel    = "com.mmgghh.process-manager.acceptance"
	acceptanceContainerPt = 18080
)

func validAcceptanceRunID(runID string) bool {
	if runID == "" || len(runID) > 64 {
		return false
	}
	for i, r := range runID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	return true
}

func gateRequested(name string) bool {
	v := strings.TrimSpace(os.Getenv(name))
	return v != "" && v != "0"
}

func dockerGateRequested() bool {
	return strings.TrimSpace(os.Getenv("PM_TEST_DOCKER_MODE")) != "" ||
		strings.TrimSpace(os.Getenv("PM_TEST_DOCKER_HOST")) != ""
}

// requireDockerGate enforces explicit opt-in semantics: when not requested and
// not required it skips as optional; when requested (or required) every missing,
// invalid, or mismatched value fails rather than skipping.
func requireDockerGate(t *testing.T, required bool) (string, model.DockerMode) {
	t.Helper()
	modeRaw := strings.TrimSpace(os.Getenv("PM_TEST_DOCKER_MODE"))
	hostRaw := strings.TrimSpace(os.Getenv("PM_TEST_DOCKER_HOST"))
	if !required && modeRaw == "" && hostRaw == "" {
		t.Skip("optional live Docker gate not requested (set PM_TEST_DOCKER_MODE and PM_TEST_DOCKER_HOST)")
	}
	if modeRaw == "" {
		t.Fatal("PM_TEST_DOCKER_MODE is required when the live Docker gate is requested")
	}
	if hostRaw == "" {
		t.Fatal("PM_TEST_DOCKER_HOST is required when PM_TEST_DOCKER_MODE is set")
	}
	var mode model.DockerMode
	switch strings.ToLower(modeRaw) {
	case "rootless":
		mode = model.DockerModeRootless
	case "standard":
		mode = model.DockerModeSystem
	default:
		t.Fatalf("PM_TEST_DOCKER_MODE=%q is invalid (want rootless or standard)", modeRaw)
	}
	path := hostRaw
	if strings.HasPrefix(path, "unix://") {
		path = strings.TrimPrefix(path, "unix://")
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\x00\r\n") {
		t.Fatalf("PM_TEST_DOCKER_HOST=%q must be an absolute Unix socket path or unix:///path", hostRaw)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Docker socket %s unavailable: %v", path, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("Docker host %s is not a Unix socket", path)
	}
	return path, mode
}

func requireCommand(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("required oracle command %q not found in PATH: %v", name, err)
	}
	return path
}

func runCommandWithTimeout(t *testing.T, timeout time.Duration, env []string, name string, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if env != nil {
		cmd.Env = env
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("%s %s timed out after %s", name, strings.Join(args, " "), timeout)
	}
	return out.Bytes(), err
}

func envMap() map[string]string {
	m := make(map[string]string, len(os.Environ()))
	for _, entry := range os.Environ() {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			m[k] = v
		}
	}
	return m
}

func sanitizedEnv(extra ...string) []string {
	return append(access.SanitizedEnv(os.Environ()), extra...)
}

// ---------------------------------------------------------------------------
// Real helper package and sudo checks
// ---------------------------------------------------------------------------

type helperInstallInfo struct {
	HelperPath  string
	SudoersPath string
}

func assertHelperInstalled(t *testing.T) helperInstallInfo {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("acceptance helper tests expect an ordinary (non-root) invoking user with sudo")
	}
	info, err := os.Stat(acceptanceHelperPath)
	if err != nil {
		t.Fatalf("helper not installed at %s: %v", acceptanceHelperPath, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("helper is not a regular file: %v", info.Mode())
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("helper is not executable: %v", info.Mode())
	}
	if info.Mode()&os.ModeSetuid != 0 || info.Mode()&os.ModeSetgid != 0 {
		t.Fatalf("helper must not be setuid/setgid: %v", info.Mode())
	}
	ownerUID := fileOwnerUID(info)
	if ownerUID != 0 {
		t.Fatalf("helper owner uid = %d, want root", ownerUID)
	}
	if info.Mode().Perm()&0o022 != 0 {
		t.Fatalf("helper is group/world writable: %o", info.Mode().Perm())
	}

	sInfo, err := os.Stat(acceptanceSudoersPath)
	if err != nil {
		t.Fatalf("sudoers conffile missing at %s: %v", acceptanceSudoersPath, err)
	}
	if !sInfo.Mode().IsRegular() {
		t.Fatalf("sudoers conffile is not a regular file: %v", sInfo.Mode())
	}
	if sInfo.Mode().Perm() != 0o440 {
		t.Fatalf("sudoers mode = %o, want 440", sInfo.Mode().Perm())
	}
	if fileOwnerUID(sInfo) != 0 {
		t.Fatalf("sudoers owner uid = %d, want root", fileOwnerUID(sInfo))
	}
	if fileGroupGID(sInfo) != 0 {
		t.Fatalf("sudoers group gid = %d, want root", fileGroupGID(sInfo))
	}
	// The conffile is 0440 root:root and unreadable by the ordinary user;
	// read it through the preconfigured sudo access for content verification.
	sudoersOut, err := runCommandWithTimeout(t, 10*time.Second, sanitizedEnv(), acceptanceSudoPath, "-n", "cat", acceptanceSudoersPath)
	if err != nil {
		t.Fatalf("read sudoers conffile through sudo: %v: %s", err, sudoersOut)
	}
	wantRule := "Defaults!/usr/libexec/process-manager/helper !use_pty\n" +
		"%sudo ALL=(root) /usr/libexec/process-manager/helper \"\"\n"
	if strings.TrimSpace(string(sudoersOut)) != strings.TrimSpace(wantRule) {
		t.Fatalf("sudoers rule content mismatch:\n%s", sudoersOut)
	}
	visudo := "/usr/sbin/visudo"
	if _, err := os.Stat(visudo); err != nil {
		visudo = requireCommand(t, "visudo")
	}
	if out, err := runCommandWithTimeout(t, 10*time.Second, sanitizedEnv(), acceptanceSudoPath, "-n", visudo, "-cf", acceptanceSudoersPath); err != nil {
		t.Fatalf("visudo -cf failed: %v: %s", err, out)
	}

	if out, err := runCommandWithTimeout(t, 10*time.Second, nil, acceptanceHelperPath, "--version"); err != nil {
		t.Fatalf("helper --version failed: %v: %s", err, out)
	} else if !strings.Contains(string(out), "process-manager-helper") {
		t.Fatalf("helper --version output unexpected: %q", out)
	}

	// Unprivileged serving mode must fail closed with generic stderr.
	cmd := exec.Command(acceptanceHelperPath)
	cmd.Stdin = strings.NewReader("")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		t.Fatal("unprivileged helper serving mode unexpectedly succeeded")
	}
	if stdout.Len() != 0 {
		t.Fatalf("unprivileged helper wrote stdout: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "requires root") {
		t.Fatalf("unprivileged helper stderr = %q", stderr.String())
	}

	// The exact no-argument helper must be runnable through sudo; EOF exits 0
	// without protocol output when the session never opened.
	out, err := runCommandWithTimeout(t, 15*time.Second, sanitizedEnv(), acceptanceSudoPath, "-n", "--", acceptanceHelperPath)
	if err != nil {
		t.Fatalf("sudo -n -- helper failed: %v: %s", err, out)
	}
	if len(out) != 0 {
		t.Fatalf("empty-stdin helper output = %q, want empty", out)
	}
	return helperInstallInfo{HelperPath: acceptanceHelperPath, SudoersPath: acceptanceSudoersPath}
}

func fileOwnerUID(info os.FileInfo) uint32 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Uid
	}
	return ^uint32(0)
}

func fileGroupGID(info os.FileInfo) uint32 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Gid
	}
	return ^uint32(0)
}

type acceptanceRunner struct {
	mu            sync.Mutex
	verifySpecs   []access.CommandSpec
	startSpecs    []access.CommandSpec
	verifySkipped bool
}

func (r *acceptanceRunner) Run(ctx context.Context, spec access.CommandSpec) error {
	r.mu.Lock()
	r.verifySpecs = append(r.verifySpecs, cloneAcceptanceSpec(spec))
	r.mu.Unlock()
	if spec.Path == acceptanceSudoPath && len(spec.Args) == 1 && spec.Args[0] == "-v" {
		// This host grants NOPASSWD commands but requires a password for
		// `sudo -v`; an automated non-interactive test cannot answer the
		// prompt. Exact `sudo -v` argv/env sequencing is covered by launcher
		// unit tests; record the elevation gap honestly.
		cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
		cmd.Env = append([]string(nil), spec.Env...)
		if err := cmd.Run(); err != nil {
			r.mu.Lock()
			r.verifySkipped = true
			r.mu.Unlock()
		}
		return nil
	}
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Env = append([]string(nil), spec.Env...)
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	return cmd.Run()
}

func (r *acceptanceRunner) Start(ctx context.Context, spec access.CommandSpec) (access.CommandProcess, error) {
	r.mu.Lock()
	r.startSpecs = append(r.startSpecs, cloneAcceptanceSpec(spec))
	r.mu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Env = append([]string(nil), spec.Env...)
	if spec.Stderr != nil {
		cmd.Stderr = spec.Stderr
	} else {
		cmd.Stderr = io.Discard
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	return &acceptanceProcess{cmd: cmd, stdin: stdin, stdout: stdout}, nil
}

func cloneAcceptanceSpec(spec access.CommandSpec) access.CommandSpec {
	out := spec
	out.Args = append([]string(nil), spec.Args...)
	out.Env = append([]string(nil), spec.Env...)
	out.Stdin = nil
	out.Stdout = nil
	out.Stderr = nil
	return out
}

type acceptanceProcess struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	waitOnce sync.Once
	waitErr  error
}

func (p *acceptanceProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *acceptanceProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *acceptanceProcess) Wait() error {
	p.waitOnce.Do(func() { p.waitErr = p.cmd.Wait() })
	return p.waitErr
}
func (p *acceptanceProcess) Kill() error {
	if p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

type realHelperLauncher struct {
	inner  *access.SudoLauncher
	runner *acceptanceRunner
}

func newRealHelperLauncher() *realHelperLauncher {
	r := &acceptanceRunner{}
	return &realHelperLauncher{
		inner: access.NewSudoLauncherWithOptions(access.SudoLauncherOptions{
			Runner:     r,
			SudoPath:   acceptanceSudoPath,
			HelperPath: acceptanceHelperPath,
		}),
		runner: r,
	}
}

func (l *realHelperLauncher) Open(ctx context.Context, req access.ScopeRequest, suspend access.SuspendFunc) (*access.Client, error) {
	return l.inner.Open(ctx, req, suspend)
}

// rawHelper runs the real root helper directly over sudo stdio pipes for
// low-level protocol assertions while preserving exact sudo -n argv.
type rawHelper struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  *bufio.Reader
	stderr  bytes.Buffer
	done    chan struct{}
	waitMu  sync.Mutex
	waitErr error
	once    sync.Once
}

func startRawHelper(t *testing.T) *rawHelper {
	t.Helper()
	cmd := exec.Command(acceptanceSudoPath, "-n", "--", acceptanceHelperPath)
	cmd.Env = sanitizedEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("helper stdin pipe: %v", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("helper stdout pipe: %v", err)
	}
	r := &rawHelper{cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdoutPipe), done: make(chan struct{})}
	cmd.Stderr = &r.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start real helper via sudo: %v", err)
	}
	go func() {
		err := cmd.Wait()
		r.waitMu.Lock()
		r.waitErr = err
		r.waitMu.Unlock()
		close(r.done)
	}()
	t.Cleanup(func() { r.close() })
	return r
}

func (r *rawHelper) send(t *testing.T, env access.Envelope) {
	t.Helper()
	if err := access.WriteEnvelope(r.stdin, env); err != nil {
		t.Fatalf("write helper frame %s: %v", env.Method, err)
	}
}

func (r *rawHelper) read(t *testing.T, timeout time.Duration) (access.Response, error) {
	t.Helper()
	type result struct {
		resp access.Response
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := access.ReadResponse(r.stdout)
		ch <- result{resp, err}
	}()
	select {
	case res := <-ch:
		return res.resp, res.err
	case <-time.After(timeout):
		return access.Response{}, fmt.Errorf("timed out reading helper response")
	}
}

func (r *rawHelper) close() {
	r.once.Do(func() {
		_ = r.stdin.Close()
		select {
		case <-r.done:
		case <-time.After(3 * time.Second):
			_ = r.cmd.Process.Kill()
			<-r.done
		}
	})
}

func (r *rawHelper) wait(t *testing.T, timeout time.Duration) {
	t.Helper()
	_ = r.stdin.Close()
	select {
	case <-r.done:
	case <-time.After(timeout):
		_ = r.cmd.Process.Kill()
		<-r.done
		t.Fatalf("helper process did not exit within %s", timeout)
	}
}

// ---------------------------------------------------------------------------
// Process scanning and cleanup assertions
// ---------------------------------------------------------------------------

type procSnapshotEntry struct {
	PID     int
	Comm    string
	Cmdline string
}

func scanProcEntries() []procSnapshotEntry {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := make([]procSnapshotEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join("/proc", entry.Name())
		comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
		cmdline, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
		clean := strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))
		out = append(out, procSnapshotEntry{PID: pid, Comm: strings.TrimSpace(string(comm)), Cmdline: clean})
	}
	return out
}

func matchingProcesses(needles ...string) []procSnapshotEntry {
	var out []procSnapshotEntry
	self := os.Getpid()
	for _, entry := range scanProcEntries() {
		if entry.PID == self {
			continue
		}
		haystack := entry.Comm + " " + entry.Cmdline
		for _, needle := range needles {
			if needle != "" && strings.Contains(haystack, needle) {
				out = append(out, entry)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

func isPrivilegedProcessEntry(entry procSnapshotEntry) bool {
	switch entry.Comm {
	case "bpftrace":
		return true
	case "helper", "process-manager-helper":
		return entry.Cmdline == "" || strings.Contains(entry.Cmdline, acceptanceHelperPath)
	case "sudo":
		return strings.Contains(entry.Cmdline, "-- "+acceptanceHelperPath)
	default:
		return false
	}
}

func matchingPrivilegedProcesses() []procSnapshotEntry {
	self := os.Getpid()
	var out []procSnapshotEntry
	for _, entry := range scanProcEntries() {
		if entry.PID == self {
			continue
		}
		if isPrivilegedProcessEntry(entry) {
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

func matchingBPFtraceCaptureProcesses() []procSnapshotEntry {
	var out []procSnapshotEntry
	for _, entry := range scanProcEntries() {
		if entry.Comm == "bpftrace" && strings.Contains(entry.Cmdline, "process-manager-capture-") {
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

func waitNoMatchingProcesses(t *testing.T, timeout time.Duration, needles ...string) []procSnapshotEntry {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var remaining []procSnapshotEntry
	for {
		remaining = matchingProcesses(needles...)
		if len(remaining) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return remaining
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func assertNoResidualPrivilegedProcesses(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var remaining []procSnapshotEntry
	for {
		remaining = matchingPrivilegedProcesses()
		if len(remaining) == 0 {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(remaining) > 0 {
		var sb strings.Builder
		for _, p := range remaining {
			fmt.Fprintf(&sb, "\n  pid=%d comm=%q cmdline=%q", p.PID, p.Comm, p.Cmdline)
		}
		t.Fatalf("residual privileged/capture processes remain:%s", sb.String())
	}
	scripts, _ := filepath.Glob(filepath.Join(os.TempDir(), "process-manager-capture-*.bt"))
	smoke, _ := filepath.Glob(filepath.Join(os.TempDir(), "process-manager-smoke-*.bt"))
	if len(scripts) > 0 || len(smoke) > 0 {
		t.Fatalf("residual capture scripts remain: %v %v", scripts, smoke)
	}
}

// ---------------------------------------------------------------------------
// Controlled workload processes
// ---------------------------------------------------------------------------

type workloadServer struct {
	cmd      *exec.Cmd
	PID      int
	TCPPort  int
	UDPPort  int
	TCP6Port int
	UDP6Port int
	Args     []string
	stderr   *bytes.Buffer

	mu      sync.Mutex
	stopped bool
	waitErr error
	done    chan struct{}
}

func startWorkloadServer(t *testing.T, extraArgs ...string) *workloadServer {
	t.Helper()
	return startWorkloadServerMode(t, "tcpudp-server", extraArgs...)
}

func startWorkloadServerMode(t *testing.T, mode string, extraArgs ...string) *workloadServer {
	t.Helper()
	cmd := exec.Command(os.Args[0], extraArgs...)
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PM_ACCEPTANCE_WORKLOAD=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "PM_ACCEPTANCE_WORKLOAD="+mode)
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("workload stdout pipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start workload server: %v", err)
	}
	w := &workloadServer{cmd: cmd, PID: cmd.Process.Pid, Args: append([]string{os.Args[0]}, extraArgs...), stderr: &stderr, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		w.mu.Lock()
		w.waitErr = err
		w.mu.Unlock()
		close(w.done)
	}()
	t.Cleanup(func() { w.stop() })

	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			lineCh <- scanner.Text()
			return
		}
		if err := scanner.Err(); err != nil {
			errCh <- err
			return
		}
		errCh <- errors.New("workload closed stdout before READY")
	}()
	select {
	case line := <-lineCh:
		if !strings.HasPrefix(line, "READY ") {
			t.Fatalf("workload READY line = %q", line)
		}
		fields := strings.Fields(line)
		for _, field := range fields[1:] {
			k, v, ok := strings.Cut(field, "=")
			if !ok {
				continue
			}
			port, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("bad workload port %q: %v", field, err)
			}
			if k == "tcp" {
				w.TCPPort = port
			}
			if k == "udp" {
				w.UDPPort = port
			}
			if k == "tcp6" {
				w.TCP6Port = port
			}
			if k == "udp6" {
				w.UDP6Port = port
			}
		}
		if w.TCPPort == 0 || w.UDPPort == 0 || w.TCPPort != w.UDPPort {
			t.Fatalf("workload did not publish same TCP/UDP port: tcp=%d udp=%d line=%q", w.TCPPort, w.UDPPort, line)
		}
	case err := <-errCh:
		w.stop()
		t.Fatalf("workload failed before READY: %v stderr=%q", err, w.stderr.String())
	case <-time.After(5 * time.Second):
		w.stop()
		t.Fatalf("timed out waiting for workload READY; stderr=%q", w.stderr.String())
	}
	return w
}

func (w *workloadServer) stop() {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		<-w.done
		return
	}
	w.stopped = true
	w.mu.Unlock()
	if w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
	}
	select {
	case <-w.done:
	case <-time.After(3 * time.Second):
	}
}

func (w *workloadServer) alive() bool {
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

func exchangeTCP(addr string, reqBytes, respBytes int) (int, error) {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	localPort := conn.LocalAddr().(*net.TCPAddr).Port
	if err := exchangeTCPConn(conn, reqBytes, respBytes); err != nil {
		return 0, err
	}
	return localPort, nil
}

func openTCPConn(addr string) (net.Conn, int, error) {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return nil, 0, err
	}
	return conn, conn.LocalAddr().(*net.TCPAddr).Port, nil
}

func exchangeTCPConn(conn net.Conn, reqBytes, respBytes int) error {
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := make([]byte, reqBytes)
	for i := range req {
		req[i] = byte(i % 251)
	}
	if _, err := conn.Write(req); err != nil {
		return err
	}
	resp := make([]byte, respBytes)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return err
	}
	for i := range resp {
		if resp[i] != byte(i%251) {
			return fmt.Errorf("TCP response byte %d = %d", i, resp[i])
		}
	}
	return nil
}

type udpExchangeResult struct {
	LocalPort  int
	ServerPort int
}

func exchangeUDP(addr string, reqBytes, respBytes int) (udpExchangeResult, error) {
	raddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return udpExchangeResult{}, err
	}
	conn, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		return udpExchangeResult{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req := make([]byte, reqBytes)
	for i := range req {
		req[i] = byte(i % 241)
	}
	if _, err := conn.Write(req); err != nil {
		return udpExchangeResult{}, err
	}
	resp := make([]byte, respBytes)
	n, err := conn.Read(resp)
	if err != nil {
		return udpExchangeResult{}, err
	}
	if n != respBytes {
		return udpExchangeResult{}, fmt.Errorf("UDP response bytes = %d, want %d", n, respBytes)
	}
	for i := range resp {
		if resp[i] != byte(i%241) {
			return udpExchangeResult{}, fmt.Errorf("UDP response byte %d = %d", i, resp[i])
		}
	}
	return udpExchangeResult{LocalPort: conn.LocalAddr().(*net.UDPAddr).Port, ServerPort: raddr.Port}, nil
}

// ---------------------------------------------------------------------------
// Procfs/socket/helper-scope helpers
// ---------------------------------------------------------------------------

func processIDForPID(t *testing.T, pid int) model.ProcessID {
	t.Helper()
	id, err := procfs.Root("/proc").ReadProcessID(pid)
	if err != nil {
		t.Fatalf("read ProcessID for pid %d: %v", pid, err)
	}
	return id
}

func hostNetNSInode(t *testing.T) uint64 {
	t.Helper()
	snap, err := sockets.Dump(context.Background())
	if err != nil {
		t.Fatalf("sockets.Dump: %v", err)
	}
	if snap.NetNSInode == 0 {
		t.Fatal("host network namespace inode unavailable")
	}
	return snap.NetNSInode
}

func cgroupInodeForPID(t *testing.T, pid int) uint64 {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		t.Fatalf("read cgroup for %d: %v", pid, err)
	}
	cgPath := ""
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) == 3 && parts[0] == "0" && parts[1] == "" {
			cgPath = parts[2]
			break
		}
	}
	if cgPath == "" || !strings.HasPrefix(cgPath, "/") || strings.Contains(cgPath, "..") {
		t.Fatalf("no usable cgroup v2 path for %d: %q", pid, cgPath)
	}
	info, err := os.Stat(filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(cgPath, "/")))
	if err != nil {
		t.Fatalf("stat cgroup dir for %d: %v", pid, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		t.Fatalf("cgroup inode unavailable for %d", pid)
	}
	return st.Ino
}

func netnsInodeForPID(t *testing.T, pid int) uint64 {
	t.Helper()
	info, err := os.Stat(fmt.Sprintf("/proc/%d/ns/net", pid))
	if err != nil {
		t.Fatalf("stat netns for %d: %v", pid, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		t.Fatalf("netns inode unavailable for %d", pid)
	}
	return st.Ino
}

// containerScopeForLive derives a complete ContainerScope from trusted Docker
// inspect and kernel state for an already-created container.
func containerScopeForLive(ctx context.Context, client *docker.Client, containerID, engineSocket string) (model.ContainerScope, model.Container) {
	container := client.Container(ctx, containerID)
	if container.DataState != model.Measured {
		return model.ContainerScope{}, container
	}
	initProc, err := procfs.Root("/proc").ReadProcessID(container.HostPID)
	if err != nil {
		return model.ContainerScope{}, container
	}
	scope := model.ContainerScope{
		EngineSocket: engineSocket,
		ContainerID:  container.ID,
		StartedAt:    container.StartedAt,
		InitProcess:  initProc,
		CgroupID:     container.CgroupID,
		NetNSInode:   container.NetNSInode,
	}
	return scope, container
}

// ---------------------------------------------------------------------------
// Docker CLI live helpers and cleanup registry
// ---------------------------------------------------------------------------

func dockerCLI(socketPath string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=" + os.Getenv("HOME"),
		"LC_ALL=C",
		"LANG=C",
		"DOCKER_HOST=unix://" + socketPath,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return append(append([]byte(nil), stdout.Bytes()...), stderr.Bytes()...), fmt.Errorf("docker %s timed out after %s", strings.Join(args, " "), timeout)
	}
	if err != nil {
		// Include stderr diagnostics on failure, but keep stdout clean on
		// success so daemon warnings never corrupt parsed IDs/labels.
		out := append([]byte(nil), stdout.Bytes()...)
		out = append(out, stderr.Bytes()...)
		return out, err
	}
	return stdout.Bytes(), nil
}

type containerCleanupEntry struct {
	socket string
	id     string
	runID  string
}

var (
	containerCleanupMu      sync.Mutex
	containerCleanupEntries []containerCleanupEntry
	containerSignalOnce     sync.Once
)

func registerContainerCleanup(t *testing.T, socketPath, id, runID string) {
	t.Helper()
	containerCleanupMu.Lock()
	containerCleanupEntries = append(containerCleanupEntries, containerCleanupEntry{socket: socketPath, id: id, runID: runID})
	containerCleanupMu.Unlock()
	containerSignalOnce.Do(func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			sig := <-ch
			removeAllTrackedContainers()
			signal.Reset(sig)
			_ = syscall.Kill(os.Getpid(), sig.(syscall.Signal))
			time.Sleep(time.Second)
			os.Exit(1)
		}()
	})
	t.Cleanup(func() {
		removeTrackedContainer(t, socketPath, id, runID)
	})
}

func removeAllTrackedContainers() {
	containerCleanupMu.Lock()
	entries := append([]containerCleanupEntry(nil), containerCleanupEntries...)
	containerCleanupMu.Unlock()
	for _, e := range entries {
		removeContainerExact(e.socket, e.id, e.runID)
	}
}

func removeTrackedContainer(t *testing.T, socketPath, id, runID string) {
	t.Helper()
	removeContainerExact(socketPath, id, runID)
	containerCleanupMu.Lock()
	for i := len(containerCleanupEntries) - 1; i >= 0; i-- {
		if containerCleanupEntries[i].id == id && containerCleanupEntries[i].runID == runID {
			containerCleanupEntries = append(containerCleanupEntries[:i], containerCleanupEntries[i+1:]...)
		}
	}
	containerCleanupMu.Unlock()
	out, err := dockerCLI(socketPath, 10*time.Second, "inspect", id)
	if err == nil && len(bytes.TrimSpace(out)) > 0 {
		t.Errorf("container %s was not removed during cleanup", id)
	}
}

// removeContainerExact removes only the exact container ID created by the
// test after checking its unique acceptance label matches runID.
func removeContainerExact(socketPath, id, runID string) bool {
	if id == "" || runID == "" {
		return false
	}
	labelOut, err := dockerCLI(socketPath, 10*time.Second, "inspect", "-f",
		fmt.Sprintf(`{{index .Config.Labels %q}}`, acceptanceRunLabel), id)
	if err != nil {
		// Already gone.
		return false
	}
	if strings.TrimSpace(string(labelOut)) != runID {
		return false
	}
	_, _ = dockerCLI(socketPath, 20*time.Second, "rm", "-f", id)
	return true
}

type dockerWorkload struct {
	containerID   string
	name          string
	runID         string
	socketPath    string
	hostTCPPort   int
	hostUDPPort   int
	containerPort int
	image         string
}

func startDockerWorkload(t *testing.T, socketPath string) *dockerWorkload {
	t.Helper()
	image := os.Getenv("PM_TEST_DOCKER_IMAGE")
	if image == "" {
		image = "python:3.12-slim"
	}
	if out, err := dockerCLI(socketPath, 15*time.Second, "image", "inspect", image); err != nil {
		t.Fatalf("live Docker image %s must be available locally (no implicit pull): %v: %s", image, err, out)
	}
	runID := strings.TrimSpace(os.Getenv("PM_TEST_RUN_ID"))
	if runID == "" {
		runID = fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())
	} else if !validAcceptanceRunID(runID) {
		t.Fatalf("PM_TEST_RUN_ID=%q contains unsupported characters", runID)
	}
	name := fmt.Sprintf("pm-accept-%s-%d", runID, time.Now().UnixNano()%1_000_000_000)
	py := `import socket,threading
def tcp():
 s=socket.socket();s.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1);s.bind(("0.0.0.0",18080));s.listen(16)
 while True:
  c,_=s.accept()
  d=b""
  while len(d)<1200:
   x=c.recv(1200-len(d))
   if not x: break
   d+=x
  if len(d)==1200: c.sendall(bytes([i%251 for i in range(800)]))
  c.close()
def udp():
 s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM);s.bind(("0.0.0.0",18080))
 while True:
  d,a=s.recvfrom(65535)
  if d: s.sendto(bytes([i%241 for i in range(400)]),a)
threading.Thread(target=tcp,daemon=True).start()
udp()`
	createOut, err := dockerCLI(socketPath, 30*time.Second,
		"create", "--pull=never",
		"--label", acceptanceRunLabel+"="+runID,
		"--name", name,
		"-p", "127.0.0.1::18080/tcp",
		"-p", "127.0.0.1::18080/udp",
		image, "python3", "-u", "-c", py,
	)
	if err != nil {
		t.Fatalf("docker create workload container failed: %v: %s", err, createOut)
	}
	containerID := strings.TrimSpace(string(createOut))
	if !model.ValidContainerID(containerID) {
		t.Fatalf("docker create returned invalid container ID %q", containerID)
	}
	registerContainerCleanup(t, socketPath, containerID, runID)
	if logPath := strings.TrimSpace(os.Getenv("PM_TEST_CONTAINER_LOG")); logPath != "" {
		line := fmt.Sprintf("id\t%s\trun_id\t%s\tsocket\t%s\n", containerID, runID, socketPath)
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatalf("open PM_TEST_CONTAINER_LOG %s: %v", logPath, err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			t.Fatalf("write PM_TEST_CONTAINER_LOG %s: %v", logPath, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close PM_TEST_CONTAINER_LOG %s: %v", logPath, err)
		}
	}
	if out, err := dockerCLI(socketPath, 30*time.Second, "start", containerID); err != nil {
		t.Fatalf("docker start %s failed: %v: %s", containerID, err, out)
	}
	client := docker.NewClient(model.DockerEngine{SocketPath: socketPath, Mode: model.DockerModeUnknown})
	defer client.Close()
	var container model.Container
	deadline := time.Now().Add(15 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		container = client.Container(context.Background(), containerID)
		if container.DataState == model.Measured && !container.StartedAt.IsZero() && len(container.Ports) >= 2 {
			break
		}
		lastErr = fmt.Errorf("container state=%v reason=%q ports=%d", container.DataState, container.Reason, len(container.Ports))
		time.Sleep(150 * time.Millisecond)
	}
	if container.DataState != model.Measured || len(container.Ports) < 2 {
		logs, _ := dockerCLI(socketPath, 10*time.Second, "logs", "--tail", "20", containerID)
		t.Fatalf("workload container inspect unavailable: %v logs=%s", lastErr, logs)
	}
	var hostTCP, hostUDP int
	for _, p := range container.Ports {
		if p.HostPort == 0 || p.ContainerPort != acceptanceContainerPt || !p.HostIP.IsLoopback() {
			continue
		}
		switch p.Transport {
		case model.TransportTCP:
			hostTCP = int(p.HostPort)
		case model.TransportUDP:
			hostUDP = int(p.HostPort)
		}
	}
	if hostTCP == 0 || hostUDP == 0 {
		t.Fatalf("workload container mappings incomplete: %+v", container.Ports)
	}
	// Wait for the in-container TCP+UDP server to become ready end-to-end
	// (rootlesskit can accept the host TCP handshake before the backend
	// process is listening, so a successful dial alone is not sufficient).
	readyDeadline := time.Now().Add(15 * time.Second)
	var readyErr error
	for {
		if _, err := exchangeTCP(fmt.Sprintf("127.0.0.1:%d", hostTCP), acceptTCPReqBytes, acceptTCPRespBytes); err == nil {
			if _, err := exchangeUDP(fmt.Sprintf("127.0.0.1:%d", hostUDP), acceptUDPReqBytes, acceptUDPRespBytes); err == nil {
				break
			} else {
				readyErr = err
			}
		} else {
			readyErr = err
		}
		if time.Now().After(readyDeadline) {
			logs, _ := dockerCLI(socketPath, 10*time.Second, "logs", "--tail", "20", containerID)
			t.Fatalf("container workload did not answer on 127.0.0.1:%d/%d: %v logs=%s", hostTCP, hostUDP, readyErr, logs)
		}
		time.Sleep(150 * time.Millisecond)
	}
	return &dockerWorkload{
		containerID: containerID, name: name, runID: runID, socketPath: socketPath,
		hostTCPPort: hostTCP, hostUDPPort: hostUDP, containerPort: acceptanceContainerPt, image: image,
	}
}

// parseDockerInfoMode extracts SecurityOptions rootless detection from
// `docker info --format '{{json .SecurityOptions}}'` output.
func parseDockerInfoMode(t *testing.T, raw []byte) model.DockerMode {
	t.Helper()
	var options []string
	if err := json.Unmarshal(bytes.TrimSpace(raw), &options); err != nil {
		t.Fatalf("parse docker info SecurityOptions %q: %v", raw, err)
	}
	for _, opt := range options {
		if strings.Contains(strings.ToLower(opt), "rootless") {
			return model.DockerModeRootless
		}
	}
	return model.DockerModeSystem
}

func assertDockerEngineMode(t *testing.T, socketPath string, expected model.DockerMode) {
	t.Helper()
	requireCommand(t, "docker")
	if out, err := dockerCLI(socketPath, 15*time.Second, "info", "--format", "{{json .SecurityOptions}}"); err != nil {
		t.Fatalf("independent docker info check failed: %v: %s", err, out)
	} else if got := parseDockerInfoMode(t, out); got != expected {
		t.Fatalf("independent docker info mode = %s, want %s (SecurityOptions=%s)", got, expected, out)
	}
	client := docker.NewClient(model.DockerEngine{SocketPath: socketPath, Mode: model.DockerModeUnknown})
	defer client.Close()
	snap := client.Snapshot(context.Background())
	if snap.State != model.Measured {
		t.Fatalf("product Docker /info /snapshot unavailable: state=%v reason=%q", snap.State, snap.Reason)
	}
	if snap.Engine.Mode != expected {
		t.Fatalf("product Docker /info SecurityOptions mode = %s, want %s", snap.Engine.Mode, expected)
	}
}
