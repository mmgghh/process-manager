package procfs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func writeTask(t *testing.T, root string, pid, tid int, name string, state byte, utime, stime uint64) {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprintf("%d", pid), "task", fmt.Sprintf("%d", tid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir task: %v", err)
	}
	stat := fmt.Sprintf("%d (%s) %c 1 1 1 0 -1 4194304 0 0 0 0 %d %d 0 0 20 0 1 0 5000 0 1\n",
		tid, name, state, utime, stime)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatalf("write task stat: %v", err)
	}
}

func TestThreadsForProcessWith5000Entries(t *testing.T) {
	root := mutableFixture(t)
	for i := 0; i < 5000; i++ {
		tid := 100 + i
		writeTask(t, root, 100, tid, fmt.Sprintf("thr%d", tid), 'S', uint64(i), 0)
	}
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: root, Clock: clock})
	id := fixtureID(100, 5000)

	start := time.Now()
	list := reader.Threads(t.Context(), id)
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Errorf("5000-thread scan took too long: %v", elapsed)
	}
	if list.State != model.Measured {
		t.Fatalf("5000-thread state = %v (%s), want Measured", list.State, list.Reason)
	}
	if len(list.Threads) != 5000 {
		t.Fatalf("thread count = %d, want 5000", len(list.Threads))
	}
	if list.Truncated {
		t.Error("exactly 5000 threads reported truncated")
	}
	if list.Threads[0].TID != 100 || list.Threads[4999].TID != 5099 {
		t.Errorf("thread ordering = %d..%d, want 100..5099", list.Threads[0].TID, list.Threads[4999].TID)
	}
	if list.Threads[0].Name != "thr100" || list.Threads[0].State != model.ProcessSleeping {
		t.Errorf("thread[0] = %+v", list.Threads[0])
	}

	writeTask(t, root, 100, 5100, "overflow", 'R', 1, 1)
	truncated := reader.Threads(t.Context(), id)
	if len(truncated.Threads) != 5000 {
		t.Errorf("truncated thread list length = %d, want cap 5000", len(truncated.Threads))
	}
	if !truncated.Truncated {
		t.Error("5001 threads did not set Truncated")
	}
	if truncated.State != model.Incomplete {
		t.Errorf("truncated list state = %v (%s), want Incomplete", truncated.State, truncated.Reason)
	}
	if !strings.Contains(strings.ToLower(truncated.Reason), "trunc") && !strings.Contains(strings.ToLower(truncated.Reason), "limit") {
		t.Errorf("truncated reason = %q, want explicit limit/truncation text", truncated.Reason)
	}
	for _, th := range truncated.Threads {
		if th.TID == 5100 {
			t.Error("thread beyond 5000 cap was included")
		}
	}
}

func TestThreadDisappearsMidScan(t *testing.T) {
	root := mutableFixture(t)
	writeTask(t, root, 100, 100, "main", 'S', 1, 1)
	writeTask(t, root, 100, 101, "gone", 'S', 2, 2)
	writeTask(t, root, 100, 102, "stay", 'R', 3, 3)
	clock := newFakeClock()
	var hookCalls int
	reader := procfs.New(procfs.Options{
		Root:  root,
		Clock: clock,
		Hooks: procfs.Hooks{
			BeforeThreadRead: func(pid, tid int) {
				hookCalls++
				if pid == 100 && tid == 101 {
					_ = os.RemoveAll(filepath.Join(root, "100", "task", "101"))
				}
			},
		},
	})
	list := reader.Threads(t.Context(), fixtureID(100, 5000))
	if hookCalls == 0 {
		t.Fatal("thread hook was not called")
	}
	if len(list.Threads) != 2 {
		t.Fatalf("thread count after disappearance = %d, want 2: %+v", len(list.Threads), list.Threads)
	}
	if list.Threads[0].TID != 100 || list.Threads[1].TID != 102 {
		t.Errorf("surviving threads = %+v, want TIDs 100 and 102", list.Threads)
	}
	if list.State != model.Incomplete {
		t.Errorf("state after thread disappearance = %v (%s), want Incomplete", list.State, list.Reason)
	}
	if list.Reason == "" {
		t.Error("thread disappearance has no reason")
	}

	// Process disappearing/reused before revalidation is Exited, not mixed.
	exitRoot := mutableFixture(t)
	writeTask(t, exitRoot, 100, 100, "main", 'S', 1, 1)
	exitReader := procfs.New(procfs.Options{
		Root:  exitRoot,
		Clock: clock,
		Hooks: procfs.Hooks{
			BeforeRevalidate: func(pid int) {
				if pid == 100 {
					_ = os.RemoveAll(filepath.Join(exitRoot, "100"))
				}
			},
		},
	})
	exited := exitReader.Threads(t.Context(), fixtureID(100, 5000))
	if exited.State != model.Exited {
		t.Errorf("process exit mid-thread-scan state = %v (%s), want Exited", exited.State, exited.Reason)
	}
	if len(exited.Threads) != 0 {
		t.Errorf("exited process published threads: %+v", exited.Threads)
	}
}
