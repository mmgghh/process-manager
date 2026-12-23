package helper

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv("PM_FAKE_CAPTURE_BACKEND"); mode != "" {
		runFakeCaptureBackend(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeCaptureOptions(t *testing.T, mode string, extraEnv ...string) captureOptions {
	t.Helper()
	opts := captureTestBaseOptions(t)
	opts.BackendPath = os.Args[0]
	opts.BackendEnv = append([]string{
		"PM_FAKE_CAPTURE_BACKEND=" + mode,
	}, extraEnv...)
	opts.TargetAlive = func(model.CaptureTarget) bool { return true }
	return opts
}

func captureTestBaseOptions(t *testing.T) captureOptions {
	t.Helper()
	dir := t.TempDir()
	btf := filepath.Join(dir, "vmlinux")
	controllers := filepath.Join(dir, "controllers")
	lockdown := filepath.Join(dir, "lockdown")
	if err := os.WriteFile(btf, []byte("btf"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(controllers, []byte("cpu memory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockdown, []byte("[none] integrity confidentiality\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return captureOptions{
		EUID: func() int { return 0 },
		Stat: func(path string) (os.FileInfo, error) {
			switch path {
			case CaptureBTFPath:
				return os.Stat(btf)
			}
			return os.Stat(path)
		},
		ReadFile: func(path string) ([]byte, error) {
			switch path {
			case CaptureCgroupPath:
				return os.ReadFile(controllers)
			case CaptureLockdownPath:
				return os.ReadFile(lockdown)
			}
			return os.ReadFile(path)
		},
		Now:            time.Now,
		Limits:         capture.DefaultLimits(),
		FlushInterval:  25 * time.Millisecond,
		KillGrace:      150 * time.Millisecond,
		StartupTimeout: 2 * time.Second,
		TargetPoll:     25 * time.Millisecond,
		TempDir:        t.TempDir(),
		TargetAlive:    func(model.CaptureTarget) bool { return true },
	}
}

func readyTestProvider(t *testing.T, opts captureOptions) *bpftraceProvider {
	t.Helper()
	p := newBpftraceProvider(opts)
	p.probed = true
	p.probeCaps = capabilityReady()
	return p
}

func captureFixture(records ...string) string {
	return strings.Join(records, "\n") + "\n"
}

func evRecord(nsecs uint64, pid int, proto, dir, family, local string, lport int, remote string, rport int, bytes uint64, cgroup, netns uint64) string {
	return fmt.Sprintf("PM_EVT|v1|%d|%d|%s|%s|%s|%s|%d|%s|%d|%d|%d|%d",
		nsecs, pid, proto, dir, family, local, lport, remote, rport, bytes, cgroup, netns)
}

func collectCaptureEvents(t *testing.T, ch <-chan capture.Event, timeout time.Duration) (obs []capture.Observation, covs []capture.Coverage, summary *capture.CaptureSummary) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				if summary == nil {
					t.Fatal("capture stream closed without summary")
				}
				return obs, covs, summary
			}
			if ev.Observation != nil {
				obs = append(obs, *ev.Observation)
			}
			if ev.Coverage != nil {
				covs = append(covs, *ev.Coverage)
			}
			if ev.Summary != nil {
				if summary != nil {
					t.Fatal("duplicate summary")
				}
				s := *ev.Summary
				summary = &s
			}
		case <-deadline:
			t.Fatalf("timed out waiting for capture stream (obs=%d covs=%d summary=%v)", len(obs), len(covs), summary)
		}
	}
}

func testProcessTarget(pid int) model.CaptureTarget {
	id := model.ProcessID{BootID: "boot-test", PID: pid, StartTicks: uint64(1000 + pid)}
	return model.CaptureTarget{Process: &id}
}

func runFakeCaptureBackend(mode string) {
	for _, key := range []string{"PM_FAKE_PIDFILE", "PM_FAKE_PARENT_PIDFILE"} {
		if path := os.Getenv(key); path != "" {
			_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o644)
		}
	}
	argvFile := os.Getenv("PM_FAKE_ARGV_FILE")
	if argvFile != "" {
		var b strings.Builder
		for i, arg := range os.Args {
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(arg)
		}
		_ = os.WriteFile(argvFile, []byte(b.String()), 0o644)
	}
	scriptFile := os.Getenv("PM_FAKE_SCRIPT_DUMP")
	if scriptFile != "" && len(os.Args) > 0 {
		if data, err := os.ReadFile(os.Args[len(os.Args)-1]); err == nil {
			_ = os.WriteFile(scriptFile, data, 0o644)
		}
	}
	recordsPath := os.Getenv("PM_FAKE_RECORDS_FILE")
	emitRecords := func() {
		if recordsPath == "" {
			return
		}
		data, err := os.ReadFile(recordsPath)
		if err != nil {
			return
		}
		_, _ = os.Stdout.Write(data)
	}
	switch mode {
	case "descendant-hang":
		signal.Ignore(syscall.SIGTERM)
		select {}
	case "records-exit":
		emitRecords()
		os.Exit(0)
	case "records-hang", "hang":
		emitRecords()
		select {}
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		_, _ = os.Stdout.WriteString("PM_READY|v1\n")
		select {}
	case "ignore-term-descendant":
		signal.Ignore(syscall.SIGTERM)
		_, _ = os.Stdout.WriteString("PM_READY|v1\n")
		spawnFakeDescendant("descendant-hang", os.Getenv("PM_FAKE_CHILD_PIDFILE"))
		select {}
	case "exit-fail":
		emitRecords()
		os.Exit(3)
	case "records-exit-zero":
		emitRecords()
		os.Exit(0)
	case "spawn-descendant":
		_, _ = os.Stdout.WriteString("PM_READY|v1\n")
		spawnFakeDescendant("descendant-hang", os.Getenv("PM_FAKE_CHILD_PIDFILE"))
		signal.Ignore(syscall.SIGTERM)
		select {}
	case "flood":
		_, _ = os.Stdout.WriteString("PM_READY|v1\n")
		w := bufio.NewWriterSize(os.Stdout, 64<<10)
		line := evRecord(1000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 1, 77, 99)
		for i := 0; i < 2_000_000; i++ {
			if _, err := fmt.Fprintln(w, line); err != nil {
				return
			}
			if i%64 == 0 {
				_ = w.Flush()
			}
		}
		_ = w.Flush()
		select {}
	case "malformed":
		_, _ = os.Stdout.WriteString("PM_READY|v1\n")
		_, _ = os.Stdout.WriteString("GARBAGE\n")
		select {}
	case "out-of-order":
		_, _ = os.Stdout.WriteString("PM_READY|v1\n")
		_, _ = os.Stdout.WriteString(evRecord(2000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 1, 77, 99) + "\n")
		_, _ = os.Stdout.WriteString(evRecord(1000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 1, 77, 99) + "\n")
		select {}
	default:
		fmt.Fprintf(os.Stderr, "unknown fake mode %q\n", mode)
		os.Exit(2)
	}
}

func spawnFakeDescendant(mode, pidFile string) {
	cmd := exec.Command(os.Args[0], "-B", "line", "descendant")
	env := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PM_FAKE_CAPTURE_BACKEND=") || strings.HasPrefix(entry, "PM_FAKE_PIDFILE=") ||
			strings.HasPrefix(entry, "PM_FAKE_PARENT_PIDFILE=") || strings.HasPrefix(entry, "PM_FAKE_CHILD_PIDFILE=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "PM_FAKE_CAPTURE_BACKEND="+mode, "PM_FAKE_PIDFILE="+pidFile)
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return
	}
	_ = cmd.Process.Release()
}

// helperProcessAlive reports whether pid exists (kill 0).
func helperProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func waitProcessGone(t *testing.T, pid int, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !helperProcessAlive(pid) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return !helperProcessAlive(pid)
}

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(data))); perr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid file %s was not written", path)
	return 0
}

func waitGoroutinesSettled(t *testing.T, baseline int, extra int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseline+extra {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("goroutines did not settle: now=%d baseline=%d allowed extra=%d", runtime.NumGoroutine(), baseline, extra)
}

func TestCaptureLifecycleFakeBackend(t *testing.T) {
	readyFixture := writeCaptureFixture(t, "PM_READY|v1")
	eventFixture := writeCaptureFixture(t,
		"PM_READY|v1",
		evRecord(1000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 99),
	)

	t.Run("records complete", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		dir := t.TempDir()
		parentPID := filepath.Join(dir, "parent.pid")
		opts := fakeCaptureOptions(t, "records-exit",
			"PM_FAKE_RECORDS_FILE="+eventFixture,
			"PM_FAKE_PARENT_PIDFILE="+parentPID,
		)
		p := readyTestProvider(t, opts)
		ch, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		obs, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
		if summary.Reason != capture.ReasonCompleted || summary.Observations != 1 || len(obs) != 1 {
			t.Fatalf("summary=%+v obs=%d", summary, len(obs))
		}
		pid := readPIDFile(t, parentPID)
		if !waitProcessGone(t, pid, 2*time.Second) {
			t.Fatalf("backend pid %d still alive", pid)
		}
		waitGoroutinesSettled(t, baseline, 2, time.Second)
	})

	t.Run("hang stop cancelled", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		dir := t.TempDir()
		parentPID := filepath.Join(dir, "parent.pid")
		opts := fakeCaptureOptions(t, "hang",
			"PM_FAKE_RECORDS_FILE="+readyFixture,
			"PM_FAKE_PARENT_PIDFILE="+parentPID,
		)
		opts.KillGrace = 100 * time.Millisecond
		p := readyTestProvider(t, opts)
		ctx, cancel := context.WithCancel(context.Background())
		ch, err := p.Capture(ctx, capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		pid := readPIDFile(t, parentPID)
		cancel()
		_, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
		if summary.Reason != capture.ReasonCancelled {
			t.Fatalf("summary = %+v", summary)
		}
		if !waitProcessGone(t, pid, 2*time.Second) {
			t.Fatalf("backend pid %d still alive after cancel", pid)
		}
		waitGoroutinesSettled(t, baseline, 2, time.Second)
	})

	t.Run("helper-side deadline with silent frontend", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		dir := t.TempDir()
		parentPID := filepath.Join(dir, "parent.pid")
		opts := fakeCaptureOptions(t, "hang",
			"PM_FAKE_RECORDS_FILE="+readyFixture,
			"PM_FAKE_PARENT_PIDFILE="+parentPID,
		)
		opts.KillGrace = 100 * time.Millisecond
		p := readyTestProvider(t, opts)
		// No frontend stop/cancel: duration is enforced by the helper timer.
		ch, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		pid := readPIDFile(t, parentPID)
		started := time.Now()
		_, _, summary := collectCaptureEvents(t, ch, 4*time.Second)
		if summary.Reason != capture.ReasonExpired {
			t.Fatalf("summary = %+v, want expired", summary)
		}
		if elapsed := time.Since(started); elapsed < 900*time.Millisecond || elapsed > 3*time.Second {
			t.Fatalf("duration timer elapsed = %s", elapsed)
		}
		if !waitProcessGone(t, pid, 2*time.Second) {
			t.Fatalf("backend pid %d still alive after expiry", pid)
		}
		waitGoroutinesSettled(t, baseline, 2, time.Second)
	})

	t.Run("ignore SIGTERM uses SIGKILL", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		dir := t.TempDir()
		parentPID := filepath.Join(dir, "parent.pid")
		opts := fakeCaptureOptions(t, "ignore-term", "PM_FAKE_PARENT_PIDFILE="+parentPID)
		opts.KillGrace = 80 * time.Millisecond
		p := readyTestProvider(t, opts)
		ctx, cancel := context.WithCancel(context.Background())
		ch, err := p.Capture(ctx, capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		pid := readPIDFile(t, parentPID)
		time.Sleep(30 * time.Millisecond)
		cancel()
		_, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
		if summary.Reason != capture.ReasonCancelled {
			t.Fatalf("summary = %+v", summary)
		}
		if !waitProcessGone(t, pid, 2*time.Second) {
			t.Fatalf("SIGTERM-ignoring backend pid %d still alive", pid)
		}
		waitGoroutinesSettled(t, baseline, 2, time.Second)
	})

	t.Run("exit early failure", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		opts := fakeCaptureOptions(t, "exit-fail", "PM_FAKE_RECORDS_FILE="+readyFixture)
		p := readyTestProvider(t, opts)
		ch, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		_, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
		if summary.Reason != capture.ReasonProviderError {
			t.Fatalf("exit failure summary = %+v, want provider_error", summary)
		}
		waitGoroutinesSettled(t, baseline, 2, time.Second)
	})

	t.Run("spawn descendant cleanup on stop", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		dir := t.TempDir()
		parentPID := filepath.Join(dir, "parent.pid")
		childPID := filepath.Join(dir, "child.pid")
		opts := fakeCaptureOptions(t, "spawn-descendant",
			"PM_FAKE_PARENT_PIDFILE="+parentPID,
			"PM_FAKE_CHILD_PIDFILE="+childPID,
		)
		opts.KillGrace = 80 * time.Millisecond
		p := readyTestProvider(t, opts)
		ctx, cancel := context.WithCancel(context.Background())
		ch, err := p.Capture(ctx, capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		parent := readPIDFile(t, parentPID)
		child := readPIDFile(t, childPID)
		if parent == child {
			t.Fatalf("descendant pid file matches parent pid %d", parent)
		}
		time.Sleep(30 * time.Millisecond)
		cancel()
		_, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
		if summary.Reason != capture.ReasonCancelled {
			t.Fatalf("summary = %+v", summary)
		}
		if !waitProcessGone(t, parent, 2*time.Second) || !waitProcessGone(t, child, 2*time.Second) {
			t.Fatalf("process group survived: parentAlive=%v childAlive=%v", helperProcessAlive(parent), helperProcessAlive(child))
		}
		waitGoroutinesSettled(t, baseline, 2, time.Second)
	})
}

func TestCaptureLifecycleFloodLimitsAndMalformed(t *testing.T) {
	t.Run("flood bounded by record limit", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		opts := fakeCaptureOptions(t, "flood")
		opts.Limits.MaxRecords = 2000
		opts.Limits.MaxOutputByte = 8 << 20
		p := readyTestProvider(t, opts)
		ch, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		_, _, summary := collectCaptureEvents(t, ch, 4*time.Second)
		if summary.Reason != capture.ReasonProviderError || !strings.Contains(summary.Message, "record limit") {
			t.Fatalf("flood summary = %+v", summary)
		}
		if summary.Observations > 2000 || summary.Flows > 1 {
			t.Fatalf("flood unbounded: obs=%d flows=%d", summary.Observations, summary.Flows)
		}
		waitGoroutinesSettled(t, baseline, 2, time.Second)
	})

	t.Run("malformed output is provider_error", func(t *testing.T) {
		opts := fakeCaptureOptions(t, "malformed")
		p := readyTestProvider(t, opts)
		ch, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		_, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
		if summary.Reason != capture.ReasonProviderError || !strings.Contains(summary.Message, "malformed") {
			t.Fatalf("malformed summary = %+v", summary)
		}
	})

	t.Run("out of order output is provider_error", func(t *testing.T) {
		opts := fakeCaptureOptions(t, "out-of-order")
		p := readyTestProvider(t, opts)
		ch, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		_, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
		if summary.Reason != capture.ReasonProviderError || !strings.Contains(summary.Message, "out-of-order") {
			t.Fatalf("out-of-order summary = %+v", summary)
		}
	})
}
