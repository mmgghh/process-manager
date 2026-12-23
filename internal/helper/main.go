package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/buildinfo"
)

// Main runs process-manager-helper CLI logic with the real process euid.
func Main(args []string, euid int, stdin io.Reader, stdout, stderr io.Writer, deps Deps) int {
	return RunCLI(context.Background(), args, euid, stdin, stdout, stderr, deps)
}

// RunCLI implements helper argument handling, privilege checks, serving-mode
// setup, and stdio protocol serving. --version is local diagnostics only and
// returns before any privileged action.
func RunCLI(ctx context.Context, args []string, euid int, stdin io.Reader, stdout, stderr io.Writer, deps Deps) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintf(stdout, "process-manager-helper %s\ncommit: %s\ngo: %s\n",
			buildinfo.Version, buildinfo.Commit, buildinfo.GoVersion)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprintln(stderr, "process-manager-helper: usage: process-manager-helper [--version]")
		return 2
	}
	if euid != 0 {
		fmt.Fprintln(stderr, "process-manager-helper: serving mode requires root")
		return 1
	}
	prepare := deps.PrepareServing
	if prepare == nil {
		prepare = prepareServingDefault
	}
	if err := prepare(); err != nil {
		fmt.Fprintln(stderr, "process-manager-helper: setup failed")
		return 1
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if deps.CaptureProvider == nil {
		deps.CaptureProvider = NewCaptureProvider(deps)
	}
	conn := newStdioConn(stdin, stdout)
	if err := Serve(ctx, conn, deps); err != nil {
		if errors.Is(err, access.ErrProtocolVersion) {
			fmt.Fprintln(stderr, "process-manager-helper: protocol error")
		} else {
			fmt.Fprintln(stderr, "process-manager-helper: serve failed")
		}
		return 1
	}
	return 0
}

func prepareServingDefault() error {
	// The helper's protocol stdout is a pipe to the TUI, not a terminal. Ignore
	// SIGPIPE so a closed client yields a write error handled by shutdown
	// cleanup (capture process group reaping and temporary script removal)
	// instead of abruptly terminating the helper.
	signal.Ignore(syscall.SIGPIPE)
	syscall.Umask(0o077)
	if err := os.Chdir("/"); err != nil {
		return err
	}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if strings.HasSuffix(upper, "_PROXY") || upper == "NO_PROXY" || upper == "ALL_PROXY" {
			_ = os.Unsetenv(key)
		}
	}
	return nil
}

type stdioConn struct {
	r io.Reader
	w io.Writer

	closeOnce sync.Once
}

func newStdioConn(stdin io.Reader, stdout io.Writer) *stdioConn {
	return &stdioConn{r: stdin, w: stdout}
}

func (c *stdioConn) Read(p []byte) (int, error) {
	if c.r == nil {
		return 0, io.EOF
	}
	return c.r.Read(p)
}

func (c *stdioConn) Write(p []byte) (int, error) {
	if c.w == nil {
		return 0, io.ErrClosedPipe
	}
	return c.w.Write(p)
}

func (c *stdioConn) Close() error {
	c.closeOnce.Do(func() {
		if closer, ok := c.r.(io.Closer); ok {
			_ = closer.Close()
		}
		if closer, ok := c.w.(io.Closer); ok {
			_ = closer.Close()
		}
	})
	return nil
}
