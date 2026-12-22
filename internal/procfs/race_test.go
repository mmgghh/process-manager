package procfs_test

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func TestPIDReuseStartsFreshBaseline(t *testing.T) {
	root := mutableFixture(t)
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: root, Clock: clock})

	first := reader.Snapshot(t.Context())
	old := findProc(t, first, 100)
	if old.ID.StartTicks != 5000 || old.CPU.State != model.Waiting {
		t.Fatalf("initial identity/CPU = %d/%v", old.ID.StartTicks, old.CPU.State)
	}

	clock.advance(time.Second)
	writeProcStat(t, root, 100, "worker-reused", "S", 4194304, 525, 5, 6000)
	snap2 := reader.Snapshot(t.Context())
	reused := findProc(t, snap2, 100)
	if reused.ID.StartTicks != 6000 {
		t.Fatalf("new instance StartTicks = %d, want 6000", reused.ID.StartTicks)
	}
	if reused.CPU.State != model.Waiting {
		t.Fatalf("reused PID CPU state = %v (%s), want fresh baseline Waiting (old delta not transferred)",
			reused.CPU.State, reused.CPU.Reason)
	}
	if reused.CPU.Value != 0 {
		t.Errorf("reused PID CPU value = %v, want 0 while Waiting", reused.CPU.Value)
	}

	clock.advance(time.Second)
	writeProcStat(t, root, 100, "worker-reused", "S", 4194304, 775, 5, 6000)
	snap3 := reader.Snapshot(t.Context())
	next := findProc(t, snap3, 100)
	if next.ID.StartTicks != 6000 {
		t.Fatalf("third StartTicks = %d, want 6000", next.ID.StartTicks)
	}
	if next.CPU.State != model.Measured || math.Abs(next.CPU.Value-100.0) > 0.001 {
		t.Fatalf("new instance second CPU sample = %v (%s), want Measured 100%%", next.CPU.Value, next.CPU.Reason)
	}
}

func TestExitMidReadDoesNotPublishMixedInstance(t *testing.T) {
	t.Run("exit", func(t *testing.T) {
		root := mutableFixture(t)
		clock := newFakeClock()
		var hooked bool
		reader := procfs.New(procfs.Options{
			Root:  root,
			Clock: clock,
			Hooks: procfs.Hooks{
				AfterStatRead: func(pid int) {
					if pid == 100 && !hooked {
						hooked = true
						_ = os.RemoveAll(filepath.Join(root, "100"))
					}
				},
			},
		})
		snap := reader.Snapshot(t.Context())
		for _, p := range snap.Processes {
			if p.ID.PID == 100 {
				t.Fatalf("published partial row for process that exited mid-read: %+v", p)
			}
		}
		findProc(t, snap, 200)
		if !hooked {
			t.Fatal("test hook was not reached")
		}
	})

	t.Run("pid reuse", func(t *testing.T) {
		root := mutableFixture(t)
		clock := newFakeClock()
		var hooked bool
		reader := procfs.New(procfs.Options{
			Root:  root,
			Clock: clock,
			Hooks: procfs.Hooks{
				AfterStatRead: func(pid int) {
					if pid == 100 && !hooked {
						hooked = true
						writeProcStat(t, root, 100, "replacement", "S", 4194304, 1, 0, 6001)
					}
				},
			},
		})
		snap := reader.Snapshot(t.Context())
		for _, p := range snap.Processes {
			if p.ID.PID == 100 {
				t.Fatalf("published mixed row across identity change: %+v", p)
			}
		}
		if !hooked {
			t.Fatal("test hook was not reached")
		}
	})
}

func TestSnapshotKeepsExitedSelectionSeparate(t *testing.T) {
	root := mutableFixture(t)
	clock := newFakeClock()
	selected := model.ProcessID{BootID: "boot-fixture-1", PID: 100, StartTicks: 5000}
	reader := procfs.New(procfs.Options{Root: root, Clock: clock, Selected: selected})

	snap1 := reader.Snapshot(t.Context())
	live := findProc(t, snap1, 100)
	if live.ID != selected || live.RowState != model.Measured {
		t.Fatalf("initial live row = %+v", live)
	}
	if len(snap1.Exited) != 0 {
		t.Fatalf("unexpected exited rows before exit: %+v", snap1.Exited)
	}

	// Same PID is reused by a new instance.
	writeProcStat(t, root, 100, "replacement", "S", 4194304, 2, 1, 7000)
	writeFixtureFile(t, root, "100/comm", []byte("replacement\n"))
	writeFixtureFile(t, root, "100/cmdline", []byte("replacement\x00--new\x00"))
	writeFixtureFile(t, root, "100/status", []byte("Name:\treplacement\nState:\tS (sleeping)\nPid:\t100\nPPid:\t1\nUid:\t1000\t1000\t1000\t1000\nNSpid:\t100\nThreads:\t1\nVmRSS:\t      8 kB\nVmSwap:\t      0 kB\n"))
	_ = os.Remove(filepath.Join(root, "100", "smaps_rollup"))

	snap2 := reader.Snapshot(t.Context())
	var newLive *model.Process
	for i := range snap2.Processes {
		p := &snap2.Processes[i]
		if p.ID.PID == 100 {
			newLive = p
		}
	}
	if newLive == nil {
		t.Fatal("replacement process missing from current snapshot")
	}
	if newLive.ID.StartTicks != 7000 || newLive.Name != "replacement" {
		t.Fatalf("current row = %+v, want new instance", *newLive)
	}
	if len(snap2.Exited) != 1 {
		t.Fatalf("exited rows = %d, want 1 separate selected row", len(snap2.Exited))
	}
	exited := snap2.Exited[0]
	if exited.ID != selected {
		t.Errorf("exited ID = %+v, want original %+v", exited.ID, selected)
	}
	if exited.RowState != model.Exited {
		t.Errorf("exited row state = %v, want Exited", exited.RowState)
	}
	if exited.Name != "worker" || exited.Reason == "" {
		t.Errorf("exited row did not retain last reading: name=%q reason=%q", exited.Name, exited.Reason)
	}
	if exited.ID == newLive.ID {
		t.Error("exited selection collided with new PID instance")
	}

	oldDetail := reader.Detail(t.Context(), selected)
	if oldDetail.State != model.Exited || oldDetail.Process.ID != selected {
		t.Errorf("old detail = state %v id %+v, want Exited for original identity", oldDetail.State, oldDetail.Process.ID)
	}
	if oldDetail.Process.RowState != model.Exited {
		t.Errorf("old detail row state = %v, want Exited", oldDetail.Process.RowState)
	}
	newDetail := reader.Detail(t.Context(), newLive.ID)
	if newDetail.State == model.Exited {
		t.Errorf("new instance detail incorrectly marked Exited: %+v", newDetail)
	}
	if newDetail.Process.ID != newLive.ID {
		t.Errorf("new detail identity = %+v, want %+v", newDetail.Process.ID, newLive.ID)
	}
}

func TestBootIDChangeInvalidatesBaselines(t *testing.T) {
	root := mutableFixture(t)
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: root, Clock: clock})

	first := reader.Snapshot(t.Context())
	if first.BootID != "boot-fixture-1" {
		t.Fatalf("initial BootID = %q", first.BootID)
	}

	clock.advance(time.Second)
	writeFixtureFile(t, root, "sys/kernel/random/boot_id", []byte("boot-fixture-2\n"))
	writeProcStat(t, root, 100, "worker", "S", 4194304, 525, 5, 5000)
	second := reader.Snapshot(t.Context())
	if second.BootID != "boot-fixture-2" {
		t.Fatalf("new BootID = %q", second.BootID)
	}
	proc := findProc(t, second, 100)
	if proc.ID.BootID != "boot-fixture-2" {
		t.Errorf("ProcessID BootID = %q, want new boot", proc.ID.BootID)
	}
	if proc.CPU.State != model.Waiting {
		t.Errorf("CPU after boot change = %v (%s), want Waiting with fresh baseline", proc.CPU.State, proc.CPU.Reason)
	}
	if !strings.Contains(strings.ToLower(proc.CPU.Reason), "baseline") && !strings.Contains(strings.ToLower(proc.CPU.Reason), "first") {
		t.Logf("CPU waiting reason after boot change: %q", proc.CPU.Reason)
	}
}
