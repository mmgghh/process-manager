// Command process-manager is the unprivileged terminal inspector.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"unsafe"

	"github.com/mmgghh/process-manager/internal/buildinfo"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/systemd"
	"github.com/mmgghh/process-manager/internal/tui"
)

const usage = `Usage: process-manager [--version] [--help]

A read-only terminal inspector for local processes, sockets, Docker port
mappings, and proxy indicators on one Debian 13 host.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin, stdout, stderr *os.File) int {
	if len(args) > 0 {
		if len(args) == 1 {
			switch args[0] {
			case "--version":
				fmt.Fprintln(stdout, buildinfo.Render())
				return 0
			case "--help":
				fmt.Fprint(stdout, usage)
				return 0
			}
		}
		fmt.Fprintln(stderr, "process-manager: unknown argument; use --help")
		return 2
	}

	if !isTerminal(stdin) || !isTerminal(stdout) {
		fmt.Fprintln(stderr, "process-manager: interactive terminal required (stdin and stdout must be a TTY)")
		return 2
	}

	screen, err := tui.NewScreenFromFiles(stdin, stdout)
	if err != nil {
		fmt.Fprintln(stderr, "process-manager: could not initialize terminal screen")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	reader := procfs.New(procfs.Options{})
	resolver := systemd.NewDBusResolver()
	if err := tui.Run(ctx, screen, tui.Deps{Source: reader, Reader: reader, Resolver: resolver}); err != nil {
		fmt.Fprintln(stderr, "process-manager: terminal session ended with an error")
		return 1
	}
	return 0
}

func isTerminal(f *os.File) bool {
	var termios syscall.Termios
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		f.Fd(),
		uintptr(syscall.TCGETS),
		uintptr(unsafe.Pointer(&termios)),
	)
	return errno == 0
}
