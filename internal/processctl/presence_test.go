package processctl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

const fixtureBootID = "boot-fixture-1"

func procStatFixture(pid int, startTicks uint64) string {
	return fmt.Sprintf("%d (worker) S 1 %d %d 0 -1 4194304 100 0 0 0 25 5 0 0 20 0 4 0 %d 1000000 120 18446744073709551615\n",
		pid, pid, pid, startTicks)
}

func writeProcFixture(t *testing.T, files map[string]string) procfs.Root {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir fixture: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	return procfs.Root(root)
}

func TestObservePresencePresent(t *testing.T) {
	root := procfs.Root(filepath.Join("..", "procfs", "testdata", "proc"))
	got := ObservePresence(context.Background(), root, 100, fixtureBootID)
	want := model.ProcessID{BootID: fixtureBootID, PID: 100, StartTicks: 5000}

	if got.State != model.Measured {
		t.Fatalf("ObservePresence state = %v (%s), want Measured", got.State, got.Reason)
	}
	if got.Present == nil {
		t.Fatal("ObservePresence Present = nil, want process")
	}
	if *got.Present != want {
		t.Fatalf("ObservePresence Present = %+v, want %+v", *got.Present, want)
	}
	if got.ObservedAt.IsZero() {
		t.Fatal("ObservePresence ObservedAt is zero")
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("ObservePresence result invalid: %v", err)
	}
}

func TestObservePresenceAbsent(t *testing.T) {
	root := procfs.Root(filepath.Join("..", "procfs", "testdata", "proc"))
	got := ObservePresence(context.Background(), root, 99999, fixtureBootID)

	if got.State != model.Measured {
		t.Fatalf("ObservePresence state = %v (%s), want Measured absent", got.State, got.Reason)
	}
	if got.Present != nil {
		t.Fatalf("ObservePresence Present = %+v, want nil for missing stat", *got.Present)
	}
	if got.ObservedAt.IsZero() {
		t.Fatal("ObservePresence ObservedAt is zero")
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("ObservePresence result invalid: %v", err)
	}
}

func TestObservePresencePermissionAndParseErrors(t *testing.T) {
	t.Run("stat permission denied", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{
			"sys/kernel/random/boot_id": fixtureBootID + "\n",
			"100/stat":                  procStatFixture(100, 5000),
		})
		statPath := filepath.Join(string(root), "100", "stat")
		if err := os.Chmod(statPath, 0o000); err != nil {
			t.Fatalf("chmod stat: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(statPath, 0o644) })
		if _, err := os.ReadFile(statPath); err == nil {
			t.Skip("test process can read mode-000 files (running as root); permission path not observable")
		}
		got := ObservePresence(context.Background(), root, 100, fixtureBootID)
		if got.State != model.Denied {
			t.Fatalf("ObservePresence state = %v (%s), want Denied", got.State, got.Reason)
		}
		if got.Present != nil {
			t.Fatalf("ObservePresence Present = %+v, want nil", *got.Present)
		}
		if strings.TrimSpace(got.Reason) == "" {
			t.Fatal("ObservePresence denied result has no reason")
		}
		if err := got.Validate(); err != nil {
			t.Fatalf("ObservePresence result invalid: %v", err)
		}
	})

	t.Run("stat parse error", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{
			"sys/kernel/random/boot_id": fixtureBootID + "\n",
			"100/stat":                  "not a proc stat line",
		})
		got := ObservePresence(context.Background(), root, 100, fixtureBootID)
		if got.State != model.Incomplete {
			t.Fatalf("ObservePresence state = %v (%s), want Incomplete", got.State, got.Reason)
		}
		if got.Present != nil {
			t.Fatalf("ObservePresence Present = %+v, want nil after parse failure", *got.Present)
		}
		if strings.TrimSpace(got.Reason) == "" {
			t.Fatal("ObservePresence parse failure has no reason")
		}
		if err := got.Validate(); err != nil {
			t.Fatalf("ObservePresence result invalid: %v", err)
		}
	})

	t.Run("boot id parse error", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{
			"sys/kernel/random/boot_id": "\n",
			"100/stat":                  procStatFixture(100, 5000),
		})
		got := ObservePresence(context.Background(), root, 100, fixtureBootID)
		if got.State != model.Incomplete {
			t.Fatalf("ObservePresence state = %v (%s), want Incomplete", got.State, got.Reason)
		}
		if got.Present != nil {
			t.Fatalf("ObservePresence Present = %+v, want nil after boot id parse failure", *got.Present)
		}
		if strings.TrimSpace(got.Reason) == "" {
			t.Fatal("ObservePresence boot id parse failure has no reason")
		}
	})

	t.Run("context cancelled", func(t *testing.T) {
		root := procfs.Root(filepath.Join("..", "procfs", "testdata", "proc"))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got := ObservePresence(ctx, root, 100, fixtureBootID)
		if got.State != model.Incomplete {
			t.Fatalf("ObservePresence state = %v (%s), want Incomplete", got.State, got.Reason)
		}
		if got.Present != nil {
			t.Fatalf("ObservePresence Present = %+v, want nil when cancelled", *got.Present)
		}
		if got.Reason != "cancelled" {
			t.Fatalf("ObservePresence cancelled reason = %q, want cancelled", got.Reason)
		}
	})
}

func TestObservePresenceRejectsBootIDMismatch(t *testing.T) {
	root := procfs.Root(filepath.Join("..", "procfs", "testdata", "proc"))
	got := ObservePresence(context.Background(), root, 100, "different-boot")

	if got.State != model.Incomplete {
		t.Fatalf("ObservePresence state = %v (%s), want Incomplete", got.State, got.Reason)
	}
	if got.Present != nil {
		t.Fatalf("ObservePresence Present = %+v, want nil on boot id mismatch", *got.Present)
	}
	if !strings.Contains(got.Reason, "boot id") {
		t.Fatalf("ObservePresence mismatch reason = %q, want boot id reason", got.Reason)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("ObservePresence result invalid: %v", err)
	}
}

func TestReadEffectiveUID(t *testing.T) {
	t.Run("parses effective uid", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{
			"100/status": "Name:\tworker\nUid:\t1\t2345\t6\t7\n",
		})
		uid, state, reason := ReadEffectiveUID(root, 100)
		if state != model.Measured {
			t.Fatalf("ReadEffectiveUID state = %v (%s), want Measured", state, reason)
		}
		if uid != 2345 {
			t.Fatalf("ReadEffectiveUID = %d, want effective uid 2345", uid)
		}
		if reason != "" {
			t.Fatalf("ReadEffectiveUID measured reason = %q, want empty", reason)
		}
	})

	t.Run("missing status", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{})
		uid, state, reason := ReadEffectiveUID(root, 100)
		if state != model.Incomplete {
			t.Fatalf("ReadEffectiveUID state = %v (%s), want Incomplete", state, reason)
		}
		if uid != 0 {
			t.Fatalf("ReadEffectiveUID = %d, want 0 for missing status", uid)
		}
		if strings.TrimSpace(reason) == "" {
			t.Fatal("ReadEffectiveUID missing status has no reason")
		}
	})

	t.Run("permission denied", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{
			"100/status": "Name:\tworker\nUid:\t1\t2345\t6\t7\n",
		})
		statusPath := filepath.Join(string(root), "100", "status")
		if err := os.Chmod(statusPath, 0o000); err != nil {
			t.Fatalf("chmod status: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(statusPath, 0o644) })
		if _, err := os.ReadFile(statusPath); err == nil {
			t.Skip("test process can read mode-000 files (running as root); permission path not observable")
		}
		uid, state, reason := ReadEffectiveUID(root, 100)
		if state != model.Denied {
			t.Fatalf("ReadEffectiveUID state = %v (%s), want Denied", state, reason)
		}
		if uid != 0 {
			t.Fatalf("ReadEffectiveUID = %d, want 0 for denied status", uid)
		}
		if strings.TrimSpace(reason) == "" {
			t.Fatal("ReadEffectiveUID denied status has no reason")
		}
	})

	t.Run("parse error", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{
			"100/status": "Name:\tworker\nUid:\tnot-a-number\n",
		})
		uid, state, reason := ReadEffectiveUID(root, 100)
		if state != model.Incomplete {
			t.Fatalf("ReadEffectiveUID state = %v (%s), want Incomplete", state, reason)
		}
		if uid != 0 {
			t.Fatalf("ReadEffectiveUID = %d, want 0 for parse error", uid)
		}
		if strings.TrimSpace(reason) == "" {
			t.Fatal("ReadEffectiveUID parse error has no reason")
		}
	})

	t.Run("missing uid", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{
			"100/status": "Name:\tworker\nThreads:\t4\n",
		})
		uid, state, reason := ReadEffectiveUID(root, 100)
		if state != model.Incomplete {
			t.Fatalf("ReadEffectiveUID state = %v (%s), want Incomplete", state, reason)
		}
		if uid != 0 {
			t.Fatalf("ReadEffectiveUID = %d, want 0 for missing uid", uid)
		}
		if strings.TrimSpace(reason) == "" {
			t.Fatal("ReadEffectiveUID missing uid has no reason")
		}
	})

	t.Run("invalid pid", func(t *testing.T) {
		root := writeProcFixture(t, map[string]string{})
		uid, state, reason := ReadEffectiveUID(root, 0)
		if state != model.Incomplete {
			t.Fatalf("ReadEffectiveUID state = %v (%s), want Incomplete", state, reason)
		}
		if uid != 0 {
			t.Fatalf("ReadEffectiveUID = %d, want 0 for invalid pid", uid)
		}
		if strings.TrimSpace(reason) == "" {
			t.Fatal("ReadEffectiveUID invalid pid has no reason")
		}
	})
}

func TestPresenceResultRefusesPresentOnNonMeasured(t *testing.T) {
	// Guard the model contract this package relies on: non-measured presence
	// must never carry a Present pointer.
	got := ObservePresence(context.Background(), procfs.Root(filepath.Join("..", "procfs", "testdata", "proc")), 100, "wrong-boot")
	if got.State == model.Measured {
		t.Fatalf("unexpected Measured state for boot id mismatch: %+v", got)
	}
	if got.Present != nil {
		t.Fatalf("non-measured presence carries Present: %+v", got)
	}
}

func TestObservePresenceErrorsDoNotLeakFixtureContents(t *testing.T) {
	root := writeProcFixture(t, map[string]string{
		"sys/kernel/random/boot_id": fixtureBootID + "\n",
		"100/stat":                  "secret-line (private) 123",
	})
	got := ObservePresence(context.Background(), root, 100, fixtureBootID)
	if got.State != model.Incomplete || got.Present != nil {
		t.Fatalf("ObservePresence parse failure = %+v, want Incomplete nil Present", got)
	}
	if strings.Contains(got.Reason, "secret") || strings.Contains(got.Reason, "private") {
		t.Fatalf("ObservePresence reason leaked untrusted content: %q", got.Reason)
	}
}
