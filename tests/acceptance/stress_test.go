package acceptance

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/tui"
)

const stressForkSource = `#define _GNU_SOURCE
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>
#include <signal.h>
#include <sys/prctl.h>

int main(int argc, char **argv) {
    if (argc < 2) return 2;
    int n = atoi(argv[1]);
    pid_t helper_pid = getpid();
    pid_t test_pid = getppid();
    for (int i = 0; i < n; i++) {
        pid_t p = fork();
        if (p < 0) {
            fprintf(stderr, "fork failed at %d\n", i);
            kill(-getpgrp(), SIGKILL);
            return 1;
        }
        if (p == 0) {
            prctl(PR_SET_PDEATHSIG, SIGKILL);
            if (getppid() != helper_pid) _exit(0);
            pause();
            _exit(0);
        }
    }
    printf("READY pid=%d children=%d\n", helper_pid, n);
    fflush(stdout);
    while (getppid() == test_pid) usleep(200000);
    kill(-getpgrp(), SIGKILL);
    return 0;
}
`

const stressThreadsSource = `#define _GNU_SOURCE
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>
#include <signal.h>

static void *worker(void *arg) {
    (void)arg;
    pause();
    return NULL;
}

int main(int argc, char **argv) {
    if (argc < 2) return 2;
    int n = atoi(argv[1]);
    pid_t test_pid = getppid();
    pthread_attr_t attr;
    pthread_attr_init(&attr);
    if (pthread_attr_setstacksize(&attr, 128 * 1024) != 0) return 3;
    for (int i = 0; i < n; i++) {
        pthread_t t;
        int rc = pthread_create(&t, &attr, worker, NULL);
        if (rc != 0) {
            fprintf(stderr, "pthread_create failed at %d rc=%d\n", i, rc);
            kill(-getpgrp(), SIGKILL);
            return 1;
        }
        pthread_detach(t);
    }
    printf("READY pid=%d tasks=%d\n", getpid(), n + 1);
    fflush(stdout);
    while (getppid() == test_pid) sleep(1);
    kill(-getpgrp(), SIGKILL);
    return 0;
}
`

type stressGroup struct {
	cmd     *exec.Cmd
	pid     int
	path    string
	done    chan struct{}
	once    sync.Once
	waitErr error
	mu      sync.Mutex
}

func compileStressHelper(t *testing.T, name, source string, extra ...string) string {
	t.Helper()
	cc := requireCommand(t, "cc")
	dir := t.TempDir()
	src := filepath.Join(dir, name+".c")
	bin := filepath.Join(dir, name)
	if err := os.WriteFile(src, []byte(source), 0o600); err != nil {
		t.Fatalf("write stress source: %v", err)
	}
	args := append([]string{"-O2", "-o", bin, src}, extra...)
	if out, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
		t.Fatalf("compile stress helper: %v: %s", err, out)
	}
	return bin
}

func startStressGroup(t *testing.T, bin string, args ...string) *stressGroup {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stress stdout pipe: %v", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start stress helper: %v", err)
	}
	g := &stressGroup{cmd: cmd, pid: cmd.Process.Pid, path: bin, done: make(chan struct{})}
	go func() {
		g.mu.Lock()
		g.waitErr = cmd.Wait()
		g.mu.Unlock()
		close(g.done)
	}()
	t.Cleanup(func() { g.stop(t) })
	scanner := bufio.NewScanner(stdout)
	lineCh := make(chan string, 1)
	go func() {
		if scanner.Scan() {
			lineCh <- scanner.Text()
			return
		}
		lineCh <- ""
	}()
	select {
	case line := <-lineCh:
		if !strings.HasPrefix(line, "READY ") {
			g.stop(t)
			t.Fatalf("stress helper READY line = %q stderr=%q", line, stderr.String())
		}
	case <-time.After(30 * time.Second):
		g.stop(t)
		t.Fatalf("timed out waiting for stress helper READY (stderr=%q)", stderr.String())
	}
	return g
}

func (g *stressGroup) stop(t *testing.T) {
	g.once.Do(func() {
		_ = syscall.Kill(-g.pid, syscall.SIGKILL)
		select {
		case <-g.done:
		case <-time.After(5 * time.Second):
			_ = g.cmd.Process.Kill()
			<-g.done
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if len(matchingProcesses(g.path)) == 0 {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		if remaining := matchingProcesses(g.path); len(remaining) > 0 && t != nil {
			t.Errorf("stress helper processes remain after cleanup: %+v", remaining)
		}
	})
}

func checkStressResources(t *testing.T, wantProcs, wantThreads int) {
	t.Helper()
	procCount := len(scanProcEntries())
	memAvail := readMemAvailableBytes(t)
	threadCount := countSystemThreads()
	limits := readProcessLimit(t)
	if wantProcs > 0 {
		if limits <= 0 || procCount+wantProcs+500 >= limits {
			t.Fatalf("resource check: process limit insufficient (current=%d want=%d limit=%d)", procCount, wantProcs, limits)
		}
		if memAvail < 4<<30 {
			t.Fatalf("resource check: MemAvailable %d bytes below 4 GiB reserve", memAvail)
		}
	}
	if wantThreads > 0 {
		threadsMax := readIntFile(t, "/proc/sys/kernel/threads-max")
		if threadsMax <= 0 || threadCount+wantThreads+500 >= threadsMax {
			t.Fatalf("resource check: threads-max insufficient (current=%d want=%d max=%d)", threadCount, wantThreads, threadsMax)
		}
		if memAvail < 2<<30 {
			t.Fatalf("resource check: MemAvailable %d bytes below 2 GiB reserve", memAvail)
		}
	}
}

func readIntFile(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return v
}

func readProcessLimit(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile("/proc/self/limits")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "Max processes") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				v, _ := strconv.Atoi(fields[2])
				if v > 0 {
					return v
				}
			}
		}
	}
	return 0
}

func readMemAvailableBytes(t *testing.T) int64 {
	t.Helper()
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.ParseInt(fields[1], 10, 64)
				return kb * 1024
			}
		}
	}
	return 0
}

func countSystemThreads() int {
	total := 0
	entries := scanProcEntries()
	for _, entry := range entries {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", entry.PID))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "Threads:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					n, _ := strconv.Atoi(fields[1])
					total += n
				}
				break
			}
		}
	}
	return total
}

func readSelfRSS(t *testing.T) (rssKB, hwmKB int) {
	t.Helper()
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "VmRSS:":
			rssKB, _ = strconv.Atoi(fields[1])
		case "VmHWM:":
			hwmKB, _ = strconv.Atoi(fields[1])
		}
	}
	return rssKB, hwmKB
}

func TestLiveStress5000ProcessesAndThreads(t *testing.T) {
	if !gateRequested("PM_TEST_STRESS") {
		t.Skip("optional live stress gate not requested (set PM_TEST_STRESS=1)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	requireCommand(t, "cc")
	reader := procfs.New(procfs.Options{})

	t.Run("5000 real processes navigation and snapshot", func(t *testing.T) {
		const n = 5000
		checkStressResources(t, n, 0)
		bin := compileStressHelper(t, "stress-fork", stressForkSource)
		start := time.Now()
		group := startStressGroup(t, bin, strconv.Itoa(n))
		forkElapsed := time.Since(start)
		snapStart := time.Now()
		snap := reader.Snapshot(ctx)
		snapElapsed := time.Since(snapStart)
		if snap.State == model.Unavailable || snap.State == model.Denied || len(snap.Processes) < n {
			t.Fatalf("live process snapshot state=%v reason=%q rows=%d, want >= %d rows", snap.State, snap.Reason, len(snap.Processes), n)
		}
		var refreshDurations []time.Duration
		for i := 0; i < 5; i++ {
			s := time.Now()
			_ = reader.Snapshot(ctx)
			refreshDurations = append(refreshDurations, time.Since(s))
		}
		app := tui.NewApp(tui.AppOptions{
			Width: 120, Height: 40, Theme: tui.DefaultTheme(), Now: time.Now, Hostname: "debian13",
			InitialSnapshot: &snap,
		})
		surface := tui.NewSurface(120, 40)
		app.Render(surface)
		events := []tui.Event{
			tui.SpecialKey(tui.KeyDown), tui.SpecialKey(tui.KeyDown), tui.SpecialKey(tui.KeyUp),
			tui.KeyEvent{Key: tui.KeyRune, Rune: 'j'}, tui.KeyEvent{Key: tui.KeyRune, Rune: 'k'},
			tui.SpecialKey(tui.KeyPgDn), tui.SpecialKey(tui.KeyPgUp), tui.SpecialKey(tui.KeyEnd), tui.SpecialKey(tui.KeyHome),
		}
		durations := make([]time.Duration, 0, 200)
		for i := 0; i < 200; i++ {
			s := time.Now()
			app.Update(events[i%len(events)])
			app.Render(surface)
			durations = append(durations, time.Since(s))
		}
		p95 := percentile(durations, 0.95)
		max := percentile(durations, 1.0)
		if p95 > 100*time.Millisecond {
			t.Fatalf("live 5000-process navigation p95 = %s > 100ms", p95)
		}
		rss, hwm := readSelfRSS(t)
		t.Logf("live stress processes: spawned=%d rows=%d fork_setup=%s initial_snapshot=%s refresh_p95=%s nav_p95=%s nav_max=%s vmRSS=%dKiB VmHWM=%dKiB",
			n, len(snap.Processes), forkElapsed, snapElapsed, percentile(refreshDurations, 0.95), p95, max, rss, hwm)
		group.stop(t)
		if remaining := matchingProcesses(bin); len(remaining) > 0 {
			t.Fatalf("stress processes not cleaned up: %+v", remaining)
		}
	})

	t.Run("5000 real threads in one process", func(t *testing.T) {
		const totalTasks = 5000
		checkStressResources(t, 0, totalTasks)
		bin := compileStressHelper(t, "stress-threads", stressThreadsSource, "-pthread")
		group := startStressGroup(t, bin, strconv.Itoa(totalTasks-1))
		id := processIDForPID(t, group.pid)
		start := time.Now()
		list := reader.Threads(ctx, id)
		threadsElapsed := time.Since(start)
		if list.State != model.Measured || len(list.Threads) != totalTasks || list.Truncated {
			t.Fatalf("live thread list state=%v reason=%q threads=%d truncated=%v, want measured 5000 untruncated",
				list.State, list.Reason, len(list.Threads), list.Truncated)
		}
		procSnap := model.ProcessSnapshot{
			State:      model.Measured,
			ObservedAt: time.Now(),
			BootID:     id.BootID,
			Processes: []model.Process{{
				ID: id, Name: "stress-threads", User: "mohammad",
				State: model.ProcessSleeping, RowState: model.Measured,
				Threads: model.Reading[int]{Value: totalTasks, State: model.Measured, ObservedAt: time.Now()},
			}},
		}
		app := tui.NewApp(tui.AppOptions{
			Width: 120, Height: 40, Theme: tui.DefaultTheme(), Now: time.Now, Hostname: "debian13",
			InitialSnapshot: &procSnap,
		})
		app.Update(tui.KeyEvent{Key: tui.KeyEnter})
		detail := model.ProcessDetail{State: model.Measured, ObservedAt: time.Now(), Process: procSnap.Processes[0]}
		app.Update(tui.UpdateEvent{Update: collector.Update{
			View: app.Lens(), Scope: collector.ScopeDetail, Generation: 2,
			Target: id, ObservedAt: time.Now(), Detail: &detail, Threads: &list,
		}})
		app.Update(tui.KeyEvent{Key: tui.KeyTab}) // Threads tab
		surface := tui.NewSurface(120, 40)
		app.Render(surface)
		durations := make([]time.Duration, 0, 100)
		for i := 0; i < 100; i++ {
			ev := tui.SpecialKey(tui.KeyDown)
			if i%2 == 1 {
				ev = tui.SpecialKey(tui.KeyUp)
			}
			s := time.Now()
			app.Update(ev)
			app.Render(surface)
			durations = append(durations, time.Since(s))
		}
		p95 := percentile(durations, 0.95)
		if p95 > 100*time.Millisecond {
			t.Fatalf("live 5000-thread navigation p95 = %s > 100ms", p95)
		}
		text := surface.Text()
		if !strings.Contains(text, "Threads") || len(text) == 0 {
			t.Fatalf("threads tab did not render")
		}
		rss, hwm := readSelfRSS(t)
		t.Logf("live stress threads: tasks=%d threads_scan=%s nav_p95=%s vmRSS=%dKiB VmHWM=%dKiB",
			len(list.Threads), threadsElapsed, p95, rss, hwm)
		group.stop(t)
		if remaining := matchingProcesses(bin); len(remaining) > 0 {
			t.Fatalf("thread helper not cleaned up: %+v", remaining)
		}
	})
}
