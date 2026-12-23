// Command process-manager-helper is the root-only stdio helper. It has no
// daemon, listening socket, setuid bit, arguments in serving mode, or shell.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/mmgghh/process-manager/internal/helper"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	os.Exit(helper.RunCLI(ctx, os.Args[1:], os.Geteuid(), os.Stdin, os.Stdout, os.Stderr, helper.Deps{}))
}
