// Command process-manager is the unprivileged terminal inspector.
package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"github.com/mmgghh/process-manager/internal/buildinfo"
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

	// The interactive TUI is implemented in a later phase. Keep a clear error
	// rather than claiming success without doing any work.
	fmt.Fprintln(stderr, "process-manager: interactive TUI is not implemented in this build")
	return 1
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
