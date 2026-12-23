// Command process-manager is the unprivileged terminal inspector.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/buildinfo"
	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/sockets"
	"github.com/mmgghh/process-manager/internal/systemd"
	"github.com/mmgghh/process-manager/internal/tui"
)

const usage = `Usage: process-manager [--version] [--help]

A terminal inspector with explicitly confirmed one-shot lifecycle actions for
local processes, sockets, Docker port mappings, and proxy indicators on one
Debian 13 host. Inspection and collection remain read-only by default.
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
	root := procfs.Root("/proc")
	network := collector.NewNetworkCollector(collector.NetworkOptions{
		Root:       root,
		Dump:       sockets.Dump,
		Containers: dockerPoller(os.Getuid(), os.Getenv("DOCKER_HOST")),
	})
	launcher := access.NewSudoLauncher(nil)
	actions := action.NewService(action.Options{
		Root:               procfs.Root("/proc"),
		UnitRestarter:      systemd.NewUserRestarter(),
		ContainerRestarter: func(engine model.DockerEngine) docker.ActionRestarter { return docker.NewActionRestarter(engine) },
		Unmanaged:          action.OSUnmanagedLauncher{},
	})
	if err := tui.Run(ctx, screen, tui.Deps{Source: reader, Network: network, Reader: reader, Resolver: resolver, Launcher: launcher, Actions: actions}); err != nil {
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

// dockerPoller discovers local Unix Docker engines and returns cached client
// snapshots. It never shells out to the Docker CLI or reads Docker config files.
func dockerPoller(uid int, dockerHost string) func(context.Context) (model.ContainerSnapshot, []model.DockerEngineStatus) {
	var mu sync.Mutex
	clients := map[string]*docker.Client{}
	var statuses []model.DockerEngineStatus
	var lastDiscover time.Time
	return func(ctx context.Context) (model.ContainerSnapshot, []model.DockerEngineStatus) {
		mu.Lock()
		if len(statuses) == 0 || time.Since(lastDiscover) >= 5*time.Second {
			statuses = docker.Discover(ctx, uid, dockerHost)
			lastDiscover = time.Now()
			for i := range statuses {
				path := statuses[i].Engine.SocketPath
				if path == "" {
					continue
				}
				if _, ok := clients[path]; !ok {
					clients[path] = docker.NewClient(statuses[i].Engine)
				}
			}
		}
		current := append([]model.DockerEngineStatus(nil), statuses...)
		clientList := make([]*docker.Client, len(current))
		for i := range current {
			if current[i].State == model.Measured {
				clientList[i] = clients[current[i].Engine.SocketPath]
			}
		}
		mu.Unlock()
		for i := range current {
			if current[i].State != model.Measured || clientList[i] == nil {
				continue
			}
			snap := clientList[i].Snapshot(ctx)
			mu.Lock()
			statuses[i] = current[i]
			mu.Unlock()
			return snap, current
		}
		state := model.Unavailable
		reason := "no Docker engine socket found"
		if len(current) > 0 {
			state = current[0].State
			reason = current[0].Reason
			if state == model.Measured {
				state = model.Unavailable
			}
		}
		return model.ContainerSnapshot{
			State:      state,
			Reason:     reason,
			ObservedAt: time.Now(),
			Engine:     model.DockerEngine{Mode: model.DockerModeUnknown},
		}, current
	}
}
