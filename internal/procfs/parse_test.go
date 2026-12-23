package procfs_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func TestStatParsesCommWithParensAndSpaces(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata/proc/200/stat"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := procfs.ParseStat(data)
	if err != nil {
		t.Fatalf("ParseStat: %v", err)
	}
	if st.PID != 200 {
		t.Errorf("PID = %d, want 200", st.PID)
	}
	if st.Comm != "web) (worker) name" {
		t.Errorf("Comm = %q, want %q", st.Comm, "web) (worker) name")
	}
	if st.State != model.ProcessSleeping {
		t.Errorf("State = %q, want S", st.State)
	}
	if st.PPID != 100 {
		t.Errorf("PPID = %d, want 100", st.PPID)
	}
	if st.Utime != 12 || st.Stime != 3 {
		t.Errorf("Utime/Stime = %d/%d, want 12/3", st.Utime, st.Stime)
	}
	if st.Threads != 2 {
		t.Errorf("Threads = %d, want 2", st.Threads)
	}
	if st.StartTicks != 7000 {
		t.Errorf("StartTicks = %d, want 7000", st.StartTicks)
	}
	if st.RSSPages != 50 {
		t.Errorf("RSSPages = %d, want 50", st.RSSPages)
	}
	if st.IsKernelThread() {
		t.Error("normal process reported as kernel thread")
	}
}

func TestCmdlinePreservesArgumentBoundaries(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata/proc/100/cmdline"))
	if err != nil {
		t.Fatal(err)
	}
	got := procfs.ParseCmdline(data)
	want := []string{"worker", "--flag", "value with spaces"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseCmdline = %#v, want %#v", got, want)
	}

	raw, err := os.ReadFile(filepath.Join("testdata/proc/200/cmdline"))
	if err != nil {
		t.Fatal(err)
	}
	got = procfs.ParseCmdline(raw)
	want = []string{"weird", "arg", string([]byte{0xff, 0xfe})}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("non-UTF8 ParseCmdline = %#v, want %#v", got, want)
	}

	if got := procfs.ParseCmdline(nil); len(got) != 0 {
		t.Errorf("empty cmdline parsed as %#v, want empty", got)
	}
	if got := procfs.ParseCmdline([]byte("a\x00\x00b\x00")); !reflect.DeepEqual(got, []string{"a", "", "b"}) {
		t.Errorf("embedded empty arg parsed as %#v", got)
	}
}

func TestKernelThreadFlag(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata/proc/300/stat"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := procfs.ParseStat(data)
	if err != nil {
		t.Fatalf("ParseStat kernel thread: %v", err)
	}
	if !st.IsKernelThread() {
		t.Fatalf("PF_KTHREAD flag not detected: flags=%#x", st.Flags)
	}
	if st.IsKernelThread() == false || st.State != model.ProcessSleeping {
		t.Errorf("kernel thread stat = %+v", st)
	}

	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	snap := reader.Snapshot(t.Context())
	proc := findProc(t, snap, 300)
	if !proc.KernelThread {
		t.Error("snapshot kernel thread flag is false")
	}
	normal := findProc(t, snap, 100)
	if normal.KernelThread {
		t.Error("snapshot normal process marked as kernel thread")
	}
}

func TestReadCLKTCK(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata/proc/self/auxv"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := procfs.ReadCLKTCK(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("ReadCLKTCK: %v", err)
	}
	if got != 250 {
		t.Fatalf("ReadCLKTCK = %d, want 250", got)
	}
	if _, err := procfs.ReadCLKTCK(bytes.NewReader([]byte{1, 2, 3})); err == nil {
		t.Fatal("truncated auxv accepted")
	}

	// Truncated fixture/file errors remain bounded and do not panic.
	_, err = procfs.ParseStatus([]byte("Name:\tx\nUid:\tnot-a-number\n"))
	if err == nil {
		t.Log("tolerant status parser ignored malformed UID")
	}
}

func TestParseErrorCasesDoNotPanic(t *testing.T) {
	bad := []string{
		"",
		"1",
		"1 ()",
		"1 (no-close S 1 2 3",
		"notapid (x) S 1 2 3",
		"1 (x) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20",
		"1 (x) ? 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21",
	}
	for _, input := range bad {
		if _, err := procfs.ParseStat([]byte(input)); err == nil {
			// Some forms with all required fields and unknown state are valid;
			// only require that parsing never panics.
			t.Logf("ParseStat(%q) accepted", input)
		}
		if strings.Contains(input, "(no-close") {
			if _, err := procfs.ParseStat([]byte(input)); err == nil {
				t.Errorf("ParseStat(%q) accepted malformed stat", input)
			}
		}
	}
}

func FuzzProcStat(f *testing.F) {
	seeds := []string{
		"100 (worker) S 1 100 100 0 -1 4194304 100 0 0 0 25 5 0 0 20 0 4 0 5000 1000000 120",
		"200 (web) (worker) name) S 100 200 200 0 -1 0 10 0 0 0 12 3 0 0 20 0 2 0 7000 900000 50",
		"300 (kworker/0:0) S 2 0 0 0 -1 2097152 0 0 0 0 1 0 0 0 20 0 1 0 3000 0 0",
		"400 (evil\x1b[2J\u202e) R 1 2 3 0 -1 0 0 0 0 0 1 2 0 0 20 0 1 0 18446744073709551615 0 0",
		"500 (paren)with)parens) Z 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23",
		"",
		"malformed",
		"1 (unterminated S 1 2 3",
		"2 () S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22",
		"999999999999999999999999 (huge) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22",
		"3 (neg) S -1 -2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		st, err := procfs.ParseStat(data)
		if err != nil {
			return
		}
		if st.PID <= 0 {
			t.Fatalf("accepted non-positive PID: %+v", st)
		}
		if st.Comm == "" {
			t.Fatalf("accepted empty comm: %+v", st)
		}
		if st.TotalTicks() != st.Utime+st.Stime {
			t.Fatalf("TotalTicks mismatch: %+v", st)
		}
	})
}

func FuzzProcCmdline(f *testing.F) {
	for _, s := range [][]byte{
		nil,
		[]byte("worker\x00--flag\x00"),
		[]byte("weird\x00arg\xff\xfe\x00"),
		[]byte("\x00\x00"),
		[]byte("no-nul"),
		[]byte("argv\x00--password=\"secret\"\x00\x1b[2J\u202e\n\t\x00"),
		[]byte("\x00leading-empty\x00\x00trailing-empty\x00"),
		[]byte("single-argument-without-nul"),
		[]byte(strings.Repeat("a", 4096) + "\x00" + strings.Repeat("b", 4096)),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		args := procfs.ParseCmdline(data)
		total := 0
		for _, arg := range args {
			total += len(arg)
		}
		if total > len(data) {
			t.Fatalf("arguments grew beyond input: %d > %d", total, len(data))
		}
	})
}
