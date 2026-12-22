package procfs_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func procStatText(pid int, comm, state string, ppid int, flags uint64, utime, stime uint64, threads int, start uint64, rss int64) []byte {
	toks := []any{
		state, ppid, pid, pid, 0, -1, flags,
		100, 0, 0, 0, utime, stime, 0, 0, 20, 0, threads, 0, start, 1000000, rss, "18446744073709551615",
	}
	out := fmt.Sprintf("%d (%s) ", pid, comm)
	for i, tok := range toks {
		if i > 0 {
			out += " "
		}
		out += fmt.Sprint(tok)
	}
	return []byte(out + "\n")
}

func writeProcStat(t *testing.T, root string, pid int, comm, state string, flags uint64, utime, stime uint64, start uint64) {
	t.Helper()
	writeFixtureFile(t, root, fmt.Sprintf("%d/stat", pid), procStatText(pid, comm, state, 1, flags, utime, stime, 1, start, 10))
}

func findProc(t *testing.T, snap model.ProcessSnapshot, pid int) model.Process {
	t.Helper()
	for _, p := range snap.Processes {
		if p.ID.PID == pid {
			return p
		}
	}
	t.Fatalf("process %d not found in snapshot (%d rows)", pid, len(snap.Processes))
	return model.Process{}
}

type fakeClock struct {
	now  time.Time
	mono time.Duration
}

func (c *fakeClock) Now() time.Time                   { return c.now }
func (c *fakeClock) Monotonic() time.Duration         { return c.mono }
func (c *fakeClock) advance(d time.Duration)          { c.mono += d; c.now = c.now.Add(d) }
func (c *fakeClock) setNow(t time.Time)               { c.now = t }
func (c *fakeClock) setMono(d time.Duration)          { c.mono = d }
func (c *fakeClock) addMonotonicOnly(d time.Duration) { c.mono += d }

func newFakeClock() *fakeClock {
	return &fakeClock{
		now:  time.Unix(1700001000, 0).UTC(),
		mono: 5 * time.Second,
	}
}

func copyFixtureTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copy fixture tree: %v", err)
	}
}

func mutableFixture(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "proc")
	copyFixtureTree(t, "testdata/proc", dst)
	return dst
}

func writeFixtureFile(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir fixture dir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write fixture %s: %v", rel, err)
	}
}
