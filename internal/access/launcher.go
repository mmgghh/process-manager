package access

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultSudoPath is the exact sudo binary used by the launcher.
	DefaultSudoPath = "/usr/bin/sudo"
	// DefaultHelperPath is the installed root-only helper path.
	DefaultHelperPath = "/usr/libexec/process-manager/helper"
	// DefaultHandshakeTimeout bounds the helper ping/open handshake.
	DefaultHandshakeTimeout = 5 * time.Second
)

// SuspendFunc suspends the terminal UI before sudo verification and returns
// the matching resume callback. Resume must be invoked on every success and
// failure path.
type SuspendFunc func() (resume func())

// Launcher opens one immutable helper scope.
type Launcher interface {
	Open(ctx context.Context, req ScopeRequest, suspend SuspendFunc) (*Client, error)
}

// CommandSpec is a direct, no-shell command invocation.
type CommandSpec struct {
	Path   string
	Args   []string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// CommandProcess is a started helper process with stdio pipes.
type CommandProcess interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Wait() error
	Kill() error
}

// CommandRunner abstracts direct command execution for deterministic launcher
// tests. Implementations must never invoke a shell.
type CommandRunner interface {
	Run(ctx context.Context, spec CommandSpec) error
	Start(ctx context.Context, spec CommandSpec) (CommandProcess, error)
}

type osExecRunner struct{}

func (osExecRunner) Run(ctx context.Context, spec CommandSpec) error {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Env = append([]string(nil), spec.Env...)
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	return cmd.Run()
}

func (osExecRunner) Start(ctx context.Context, spec CommandSpec) (CommandProcess, error) {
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
	return &osProcess{cmd: cmd, stdin: stdin, stdout: stdout}, nil
}

type osProcess struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	waitOnce sync.Once
	waitErr  error
}

func (p *osProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *osProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *osProcess) Wait() error {
	p.waitOnce.Do(func() { p.waitErr = p.cmd.Wait() })
	return p.waitErr
}
func (p *osProcess) Kill() error {
	if p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

// processTransport joins the helper's stdin/stdout pipes into one duplex
// connection and reaps the sudo/helper process when it exits.
type processTransport struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser
	proc   CommandProcess

	closeOnce sync.Once
	done      chan struct{}
	waitMu    sync.Mutex
	waitErr   error
}

func newProcessTransport(proc CommandProcess) *processTransport {
	t := &processTransport{
		stdin:  proc.Stdin(),
		stdout: proc.Stdout(),
		proc:   proc,
		done:   make(chan struct{}),
	}
	go func() {
		err := proc.Wait()
		t.waitMu.Lock()
		t.waitErr = err
		t.waitMu.Unlock()
		close(t.done)
	}()
	return t
}

func (t *processTransport) Read(p []byte) (int, error)  { return t.stdout.Read(p) }
func (t *processTransport) Write(p []byte) (int, error) { return t.stdin.Write(p) }

func (t *processTransport) Close() error {
	t.closeOnce.Do(func() {
		if t.stdin != nil {
			_ = t.stdin.Close()
		}
		if t.stdout != nil {
			_ = t.stdout.Close()
		}
		// Give the helper bounded time to finish synchronous cleanup (capture
		// backend process-group reaping can take ~1-2s) before force-killing it.
		select {
		case <-t.done:
			return
		case <-time.After(5 * time.Second):
		}
		if t.proc != nil {
			_ = t.proc.Kill()
		}
		select {
		case <-t.done:
		case <-time.After(2 * time.Second):
		}
	})
	return nil
}

// SudoLauncherOptions configures the real sudo launcher.
type SudoLauncherOptions struct {
	Runner           CommandRunner
	SudoPath         string
	HelperPath       string
	Env              []string
	HandshakeTimeout time.Duration
}

// SudoLauncher launches /usr/bin/sudo with exact arguments and pipes.
type SudoLauncher struct {
	runner           CommandRunner
	sudoPath         string
	helperPath       string
	env              []string
	handshakeTimeout time.Duration
}

// NewSudoLauncher creates a launcher with exact default absolute paths and
// the given injected command runner (nil selects the real exec runner).
func NewSudoLauncher(runner CommandRunner) *SudoLauncher {
	return NewSudoLauncherWithOptions(SudoLauncherOptions{Runner: runner})
}

// NewSudoLauncherWithOptions creates a configurable launcher.
func NewSudoLauncherWithOptions(opts SudoLauncherOptions) *SudoLauncher {
	runner := opts.Runner
	if runner == nil {
		runner = osExecRunner{}
	}
	sudoPath := opts.SudoPath
	if sudoPath == "" {
		sudoPath = DefaultSudoPath
	}
	helperPath := opts.HelperPath
	if helperPath == "" {
		helperPath = DefaultHelperPath
	}
	timeout := opts.HandshakeTimeout
	if timeout <= 0 {
		timeout = DefaultHandshakeTimeout
	}
	var env []string
	if opts.Env != nil {
		env = append([]string(nil), opts.Env...)
	}
	return &SudoLauncher{
		runner:           runner,
		sudoPath:         sudoPath,
		helperPath:       helperPath,
		env:              env,
		handshakeTimeout: timeout,
	}
}

// NewLauncher is an alias for NewSudoLauncher.
func NewLauncher(runner CommandRunner) *SudoLauncher { return NewSudoLauncher(runner) }

// SanitizedEnv returns a minimal command environment containing only safe
// locale/session variables. Proxy settings, credentials, target data, and
// arbitrary caller variables are dropped.
func SanitizedEnv(base []string) []string {
	allowed := map[string]bool{
		"PATH":        true,
		"HOME":        true,
		"USER":        true,
		"LOGNAME":     true,
		"SHELL":       true,
		"TERM":        true,
		"LANG":        true,
		"LC_ALL":      true,
		"LC_CTYPE":    true,
		"LC_MESSAGES": true,
		"TZ":          true,
	}
	out := make([]string, 0, len(allowed))
	seen := make(map[string]bool, len(allowed))
	for _, entry := range base {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !allowed[key] || seen[key] {
			continue
		}
		if strings.ContainsAny(value, "\x00\r\n") {
			continue
		}
		seen[key] = true
		out = append(out, key+"="+value)
	}
	return out
}

func copyEnv(env []string) []string {
	return append([]string(nil), env...)
}

func (l *SudoLauncher) Open(ctx context.Context, req ScopeRequest, suspend SuspendFunc) (client *Client, err error) {
	if err := req.Validate(); err != nil {
		return nil, &RemoteError{Code: CodeInvalidParams, Message: "invalid scope request"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sudoPath := l.sudoPath
	if sudoPath == "" {
		sudoPath = DefaultSudoPath
	}
	helperPath := l.helperPath
	if helperPath == "" {
		helperPath = DefaultHelperPath
	}
	if !strings.HasPrefix(sudoPath, "/") || !strings.HasPrefix(helperPath, "/") ||
		strings.ContainsAny(sudoPath+helperPath, "\x00\r\n") {
		return nil, &RemoteError{Code: CodeHelperUnavailable, Message: "invalid launcher configuration"}
	}
	baseEnv := l.env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	env := SanitizedEnv(baseEnv)
	runner := l.runner
	if runner == nil {
		runner = osExecRunner{}
	}
	timeout := l.handshakeTimeout
	if timeout <= 0 {
		timeout = DefaultHandshakeTimeout
	}

	var resume func()
	if suspend != nil {
		resume = suspend()
	}
	defer func() {
		if resume != nil {
			resume()
		}
	}()

	verifySpec := CommandSpec{
		Path:   sudoPath,
		Args:   []string{"-v"},
		Env:    copyEnv(env),
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	}
	if err := runner.Run(ctx, verifySpec); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, &RemoteError{Code: CodeAccessDenied, Message: "sudo verification failed"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	helperSpec := CommandSpec{
		Path:   sudoPath,
		Args:   []string{"-n", "--", helperPath},
		Env:    copyEnv(env),
		Stderr: io.Discard,
	}
	proc, err := runner.Start(ctx, helperSpec)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, &RemoteError{Code: CodeHelperUnavailable, Message: "helper could not be started"}
	}
	transport := newProcessTransport(proc)
	var cl *Client
	defer func() {
		if err != nil {
			if cl != nil {
				_ = cl.Close()
			} else {
				_ = transport.Close()
			}
		}
	}()

	cl = NewClient(transport)
	handshakeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, perr := cl.Ping(handshakeCtx); perr != nil {
		err = mapLauncherError(perr, ctx)
		return nil, err
	}
	if _, oerr := cl.Open(handshakeCtx, req); oerr != nil {
		err = mapLauncherError(oerr, ctx)
		return nil, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
		return nil, err
	}
	return cl, nil
}

func mapLauncherError(err error, parent context.Context) error {
	if parent != nil && parent.Err() != nil {
		return parent.Err()
	}
	var remote *RemoteError
	if errors.As(err, &remote) {
		// Preserve stable protocol/session errors but never embed raw output.
		switch remote.Code {
		case CodeProtocolVersion, CodeInvalidResponse, CodeInvalidParams, CodeAccessDenied:
			return &RemoteError{Code: remote.Code, Message: remote.Message}
		default:
			return &RemoteError{Code: CodeHelperClosed, Message: "helper closed before session opened"}
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &RemoteError{Code: CodeHelperClosed, Message: "helper handshake timed out"}
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return &RemoteError{Code: CodeHelperClosed, Message: "helper closed before session opened"}
}
