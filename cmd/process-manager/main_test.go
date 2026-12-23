package main

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openTestPTY(t *testing.T, cols, rows int) (master, slave *os.File) {
	t.Helper()
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open /dev/ptmx: %v", err)
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		unix.Close(fd)
		t.Fatalf("unlock pty: %v", err)
	}
	ptn, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		unix.Close(fd)
		t.Fatalf("get pty number: %v", err)
	}
	if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)}); err != nil {
		unix.Close(fd)
		t.Fatalf("set winsize: %v", err)
	}
	slavePath := fmt.Sprintf("/dev/pts/%d", ptn)
	slave, err = os.OpenFile(slavePath, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		unix.Close(fd)
		t.Fatalf("open pty slave %s: %v", slavePath, err)
	}
	master = os.NewFile(uintptr(fd), "/dev/ptmx")
	t.Cleanup(func() {
		_ = slave.Close()
		_ = master.Close()
	})
	return master, slave
}

func stripTerminalEscapes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c == 0x1b {
			if i+1 >= len(s) {
				break
			}
			next := s[i+1]
			switch next {
			case '[':
				i += 2
				for i < len(s) {
					ch := s[i]
					i++
					if ch >= 0x40 && ch <= 0x7e {
						break
					}
				}
				continue
			case ']':
				i += 2
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
				continue
			default:
				i += 2
				continue
			}
		}
		if c < 0x20 || c == 0x7f {
			i++
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func TestPTYSmokeStartsRendersHeaderListsProcessesQuitsAndRestoresTerminal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PTY smoke test is Linux-specific")
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TCELL_NEGOTIATE", "disable")
	t.Setenv("NO_COLOR", "1")

	master, slave := openTestPTY(t, 100, 30)
	initial, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatalf("get initial termios: %v", err)
	}

	stderrFile, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer stderrFile.Close()

	var mu sync.Mutex
	var raw bytes.Buffer
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				mu.Lock()
				raw.Write(buf[:n])
				mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	done := make(chan int, 1)
	startedAt := time.Now()
	go func() {
		done <- run(nil, slave, slave, stderrFile)
	}()

	waitFor := func(needle string, timeout time.Duration) {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for {
			mu.Lock()
			clean := stripTerminalEscapes(raw.String())
			mu.Unlock()
			if strings.Contains(clean, needle) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %q in terminal output; cleaned output:\n%s", needle, clean)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("Process Inspector", 5*time.Second)
	headerAt := time.Since(startedAt)
	waitFor("PID", 5*time.Second)
	waitFor("COMMAND", 5*time.Second)
	waitFor("systemd", 5*time.Second)
	firstFrame := time.Since(startedAt)
	t.Logf("PTY cold start: header=%v first meaningful frame=%v", headerAt, firstFrame)
	if firstFrame > 1500*time.Millisecond {
		t.Fatalf("cold start to first meaningful frame = %v, budget is 1.5s", firstFrame)
	}
	if _, err := master.Write([]byte("q")); err != nil {
		t.Fatalf("write q: %v", err)
	}
	select {
	case code := <-done:
		if code != 0 {
			stderrFile.Seek(0, 0)
			buf := make([]byte, 4096)
			n, _ := stderrFile.Read(buf)
			t.Fatalf("run exit code = %d, stderr=%q", code, string(buf[:n]))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("run did not quit after q; output:\n%s", stripTerminalEscapes(raw.String()))
	}

	// Terminal modes must be restored after clean quit.
	after, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatalf("get restored termios: %v", err)
	}
	if after.Iflag != initial.Iflag || after.Oflag != initial.Oflag || after.Lflag != initial.Lflag || after.Cflag != initial.Cflag {
		t.Fatalf("terminal modes not restored: initial=%+v after=%+v", initial, after)
	}
	if after.Cc[unix.VMIN] != initial.Cc[unix.VMIN] || after.Cc[unix.VTIME] != initial.Cc[unix.VTIME] {
		t.Fatalf("terminal cc not restored: initial VMIN=%d VTIME=%d after VMIN=%d VTIME=%d",
			initial.Cc[unix.VMIN], initial.Cc[unix.VTIME], after.Cc[unix.VMIN], after.Cc[unix.VTIME])
	}
	_ = master.Close()
	select {
	case <-readDone:
	case <-time.After(time.Second):
	}
}
