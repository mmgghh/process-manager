package procfs_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func fixtureID(pid int, start uint64) model.ProcessID {
	return model.ProcessID{BootID: "boot-fixture-1", PID: pid, StartTicks: start}
}

func TestDetailExecutableAndArgsWithDeniedFields(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})

	detail := reader.Detail(t.Context(), fixtureID(100, 5000))
	if detail.State != model.Measured {
		t.Fatalf("detail state = %v (%s), want Measured", detail.State, detail.Reason)
	}
	if detail.Process.Exe.State != model.Measured || detail.Process.Exe.Value != "/usr/bin/worker" {
		t.Errorf("Exe = %+v, want /usr/bin/worker", detail.Process.Exe)
	}
	wantArgs := []string{"worker", "--flag", "value with spaces"}
	if detail.Process.Args.State != model.Measured || !reflect.DeepEqual(detail.Process.Args.Value, wantArgs) {
		t.Errorf("Args = %+v, want %#v", detail.Process.Args, wantArgs)
	}

	deleted := reader.Detail(t.Context(), fixtureID(500, 8000))
	if deleted.Process.Exe.State != model.Measured {
		t.Fatalf("deleted exe state = %v (%s)", deleted.Process.Exe.State, deleted.Process.Exe.Reason)
	}
	if deleted.Process.Exe.Value != "/usr/bin/container (deleted)" {
		t.Errorf("deleted exe = %q, marker not preserved", deleted.Process.Exe.Value)
	}

	denied := procfs.New(procfs.Options{
		Root:  "testdata/proc",
		Clock: clock,
		Hooks: procfs.Hooks{
			ReadFile: func(path string) ([]byte, error) {
				if strings.HasSuffix(filepath.ToSlash(path), "/100/cmdline") {
					return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
				}
				return os.ReadFile(path)
			},
			Readlink: func(path string) (string, error) {
				if strings.HasSuffix(filepath.ToSlash(path), "/100/exe") {
					return "", &os.PathError{Op: "readlink", Path: path, Err: os.ErrPermission}
				}
				return os.Readlink(path)
			},
		},
	})
	deniedDetail := denied.Detail(t.Context(), fixtureID(100, 5000))
	if deniedDetail.Process.Args.State != model.Denied {
		t.Errorf("denied Args state = %v, want Denied", deniedDetail.Process.Args.State)
	}
	if deniedDetail.Process.Exe.State != model.Denied {
		t.Errorf("denied Exe state = %v, want Denied", deniedDetail.Process.Exe.State)
	}
	if deniedDetail.Process.Args.Reason == "" || deniedDetail.Process.Exe.Reason == "" {
		t.Error("denied fields have no reason")
	}
	if deniedDetail.State != model.Incomplete || deniedDetail.Process.RowState != model.Incomplete {
		t.Errorf("detail/row states = %v/%v, want Incomplete", deniedDetail.State, deniedDetail.Process.RowState)
	}
	// Denied reasons must not echo raw contents.
	if strings.Contains(deniedDetail.Reason, "worker") || strings.Contains(deniedDetail.Process.Args.Reason, "flag") {
		t.Errorf("denied reason leaked process data: %q / %q", deniedDetail.Reason, deniedDetail.Process.Args.Reason)
	}
}

func TestPSSAndSwapFromSmapsRollup(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	detail := reader.Detail(t.Context(), fixtureID(100, 5000))

	wantPSS := uint64(123 * 1024)
	wantPSSSwap := uint64(6 * 1024)
	wantSwap := uint64(8 * 1024)
	wantQuickSwap := uint64(16 * 1024)
	wantRSS := uint64(480 * 1024)

	if detail.PSS.State != model.Measured || detail.PSS.Value != wantPSS {
		t.Errorf("PSS = %+v, want Measured %d", detail.PSS, wantPSS)
	}
	if detail.PSSSwap.State != model.Measured || detail.PSSSwap.Value != wantPSSSwap {
		t.Errorf("PSSSwap = %+v, want Measured %d", detail.PSSSwap, wantPSSSwap)
	}
	if detail.SmapsSwap.State != model.Measured || detail.SmapsSwap.Value != wantSwap {
		t.Errorf("SmapsSwap = %+v, want Measured %d", detail.SmapsSwap, wantSwap)
	}
	if detail.Process.RSS.State != model.Measured || detail.Process.RSS.Value != wantRSS {
		t.Errorf("RSS = %+v, want Measured %d", detail.Process.RSS, wantRSS)
	}
	if detail.Process.Swap.State != model.Measured || detail.Process.Swap.Value != wantQuickSwap {
		t.Errorf("quick Swap = %+v, want Measured %d", detail.Process.Swap, wantQuickSwap)
	}
	if detail.PSS.Value == detail.Process.RSS.Value {
		t.Error("PSS was conflated with RSS")
	}
	if detail.PSSSwap.Value == detail.SmapsSwap.Value {
		t.Error("PSS-swap was conflated with smaps swap")
	}
}

func TestSmapsUnavailableIsNotZero(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	missing := reader.Detail(t.Context(), fixtureID(200, 7000))
	if missing.Process.RSS.State != model.Measured || missing.Process.RSS.Value != 200*1024 {
		t.Errorf("missing-smaps RSS = %+v, want measured 200 KiB", missing.Process.RSS)
	}
	for name, reading := range map[string]model.Reading[uint64]{
		"PSS":       missing.PSS,
		"PSSSwap":   missing.PSSSwap,
		"SmapsSwap": missing.SmapsSwap,
	} {
		if reading.State == model.Measured {
			t.Errorf("missing smaps %s reported as Measured zero: %+v", name, reading)
		}
		if reading.Value != 0 {
			t.Errorf("missing smaps %s value = %d, want 0 but non-measured", name, reading.Value)
		}
		if reading.Reason == "" {
			t.Errorf("missing smaps %s has no reason", name)
		}
	}

	denied := procfs.New(procfs.Options{
		Root:  "testdata/proc",
		Clock: clock,
		Hooks: procfs.Hooks{
			ReadFile: func(path string) ([]byte, error) {
				if strings.HasSuffix(filepath.ToSlash(path), "/100/smaps_rollup") {
					return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
				}
				return os.ReadFile(path)
			},
		},
	})
	deniedDetail := denied.Detail(t.Context(), fixtureID(100, 5000))
	for name, reading := range map[string]model.Reading[uint64]{
		"PSS":       deniedDetail.PSS,
		"PSSSwap":   deniedDetail.PSSSwap,
		"SmapsSwap": deniedDetail.SmapsSwap,
	} {
		if reading.State != model.Denied {
			t.Errorf("denied smaps %s state = %v, want Denied (%s)", name, reading.State, reading.Reason)
		}
		if reading.Value != 0 || reading.Reason == "" {
			t.Errorf("denied smaps %s = %+v", name, reading)
		}
	}
}

func TestDetailRejectsWrongIdentity(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	wrongStart := reader.Detail(t.Context(), fixtureID(100, 4999))
	if wrongStart.State != model.Exited || wrongStart.Process.ID.PID != 100 {
		t.Errorf("wrong start ticks detail = state %v id %+v, want Exited", wrongStart.State, wrongStart.Process.ID)
	}
	if wrongStart.Process.RowState != model.Exited {
		t.Errorf("wrong identity row state = %v, want Exited", wrongStart.Process.RowState)
	}
	wrongBoot := reader.Detail(t.Context(), model.ProcessID{BootID: "other-boot", PID: 100, StartTicks: 5000})
	if wrongBoot.State != model.Exited {
		t.Errorf("wrong boot detail state = %v, want Exited", wrongBoot.State)
	}
}
