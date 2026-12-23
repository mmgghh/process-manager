package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/mmgghh/process-manager/internal/model"
)

type fakeScreen struct {
	mu sync.Mutex

	width  int
	height int
	events chan tcell.Event
	shows  chan struct{}

	cells map[[2]int]fakeCell

	initErr      error
	initAt       time.Time
	initCalls    atomic.Int32
	finiCalls    atomic.Int32
	suspendCalls atomic.Int32
	resumeCalls  atomic.Int32
	showCalls    atomic.Int32
	syncCalls    atomic.Int32
	disableMouse atomic.Int32
	disablePaste atomic.Int32
	enableFocus  atomic.Int32
	disableFocus atomic.Int32
}

type fakeCell struct {
	text  string
	style tcell.Style
}

func newFakeScreen(w, h int) *fakeScreen {
	return &fakeScreen{
		width:  w,
		height: h,
		events: make(chan tcell.Event, 32),
		shows:  make(chan struct{}, 16),
		cells:  make(map[[2]int]fakeCell),
	}
}

func (f *fakeScreen) Init() error {
	f.mu.Lock()
	f.initAt = time.Now()
	f.mu.Unlock()
	f.initCalls.Add(1)
	return f.initErr
}
func (f *fakeScreen) initTime() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.initAt
}
func (f *fakeScreen) Fini()          { f.finiCalls.Add(1) }
func (f *fakeScreen) Suspend() error { f.suspendCalls.Add(1); return nil }
func (f *fakeScreen) Resume() error  { f.resumeCalls.Add(1); return nil }
func (f *fakeScreen) Size() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.width, f.height
}
func (f *fakeScreen) EventQ() chan tcell.Event { return f.events }
func (f *fakeScreen) SetContent(x, y int, primary rune, combining []rune, style tcell.Style) {
	f.mu.Lock()
	defer f.mu.Unlock()
	text := string(primary) + string(combining)
	f.cells[[2]int{x, y}] = fakeCell{text: text, style: style}
}
func (f *fakeScreen) Show() {
	f.showCalls.Add(1)
	select {
	case f.shows <- struct{}{}:
	default:
	}
}
func (f *fakeScreen) Sync()         { f.syncCalls.Add(1) }
func (f *fakeScreen) DisableMouse() { f.disableMouse.Add(1) }
func (f *fakeScreen) DisablePaste() { f.disablePaste.Add(1) }
func (f *fakeScreen) EnableFocus()  { f.enableFocus.Add(1) }
func (f *fakeScreen) DisableFocus() { f.disableFocus.Add(1) }
func (f *fakeScreen) resize(w, h int) {
	f.mu.Lock()
	f.width, f.height = w, h
	f.mu.Unlock()
}
func (f *fakeScreen) text() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := make([]string, f.height)
	for y := 0; y < f.height; y++ {
		var b strings.Builder
		for x := 0; x < f.width; x++ {
			c := f.cells[[2]int{x, y}]
			if c.text == "" {
				b.WriteByte(' ')
			} else {
				b.WriteString(c.text)
			}
		}
		rows[y] = b.String()
	}
	return strings.Join(rows, "\n")
}
func (f *fakeScreen) waitShow(t *testing.T) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-f.shows:
			return
		case <-deadline:
			t.Fatalf("timed out waiting for screen Show")
		}
	}
}

type fakeSource struct {
	snap    model.ProcessSnapshot
	detail  model.ProcessDetail
	threads model.ThreadList
	calls   atomic.Int32
}

func (s *fakeSource) Snapshot(ctx context.Context) model.ProcessSnapshot {
	s.calls.Add(1)
	return s.snap
}
func (s *fakeSource) Detail(ctx context.Context, id model.ProcessID) model.ProcessDetail {
	return s.detail
}
func (s *fakeSource) Threads(ctx context.Context, id model.ProcessID) model.ThreadList {
	return s.threads
}

func waitRun(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatalf("Run did not return")
		return nil
	}
}

func TestFirstFrameBudgetOnceScreenInitialized(t *testing.T) {
	source := &fakeSource{snap: testSnapshot(testProc(1, 0, "init", "root", 1, 1024, 0, "init"))}
	scr := newFakeScreen(120, 40)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tick := make(chan time.Time)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, scr, Deps{Source: source, Tick: tick, Now: testClock})
	}()
	scr.waitShow(t)
	elapsed := time.Since(scr.initTime())
	t.Logf("first frame after screen init: %v", elapsed)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("first frame took %v after screen init, budget is 500ms", elapsed)
	}
	cancel()
	_ = waitRun(t, done)
}

func TestRunRendersSanitizedContentHandlesResizeFocusAndQuit(t *testing.T) {
	evil := testProc(10, 0, "evil\x1b[2Jname", "www", 12, 10<<20, 0, "evil", "--arg=\x1b]52;c;x\x07")
	source := &fakeSource{snap: testSnapshot(evil)}
	scr := newFakeScreen(100, 30)
	theme := DefaultTheme()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, scr, Deps{
			Source:   source,
			Now:      testClock,
			Hostname: "debian13",
			Theme:    &theme,
		})
	}()
	scr.waitShow(t)
	text := scr.text()
	if !strings.Contains(text, "Process Inspector") {
		t.Fatalf("header not rendered:\n%s", text)
	}
	for _, line := range strings.Split(text, "\n") {
		assertSafeDisplay(t, line)
	}
	if scr.initCalls.Load() != 1 || scr.disableMouse.Load() != 1 || scr.disablePaste.Load() != 1 {
		t.Fatalf("screen setup calls init=%d mouse=%d paste=%d", scr.initCalls.Load(), scr.disableMouse.Load(), scr.disablePaste.Load())
	}
	if scr.enableFocus.Load() != 1 {
		t.Fatalf("focus reporting not enabled")
	}

	// Save the last binary frame for style/content checks after resize.
	scr.resize(80, 24)
	scr.events <- tcell.NewEventResize(80, 24)
	// Wait until a render happens at the new size.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-scr.shows:
			goto resized
		case <-deadline:
			t.Fatalf("no Show after resize")
		}
	}
resized:
	// Focus loss/regain keeps the app alive and forces a sync on regain.
	scr.events <- tcell.NewEventFocus(false)
	scr.events <- tcell.NewEventFocus(true)
	deadline = time.After(2 * time.Second)
	for scr.syncCalls.Load() == 0 {
		select {
		case <-deadline:
			t.Fatalf("focus regain did not call Sync")
		default:
			time.Sleep(time.Millisecond)
		}
	}

	// Ctrl-C exits cleanly and Fini restores the terminal.
	scr.events <- tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModNone)
	if err := waitRun(t, done); err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if scr.finiCalls.Load() != 1 {
		t.Fatalf("Fini calls = %d, want 1", scr.finiCalls.Load())
	}
}

func TestRunQuitsOnQAndRendersDetRenderedDetail(t *testing.T) {
	p := testProc(10, 0, "alpha", "www", 5, 8<<20, 0, "alpha", "--secret-arg")
	source := &fakeSource{snap: testSnapshot(p)}
	scr := newFakeScreen(120, 40)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, scr, Deps{Source: source, Now: testClock, Hostname: "debian13"})
	}()
	scr.waitShow(t)
	deadline := time.After(2 * time.Second)
	for !strings.Contains(scr.text(), "alpha") {
		select {
		case <-scr.shows:
		case <-deadline:
			t.Fatalf("process rows not rendered:\n%s", scr.text())
		}
	}
	scr.events <- tcell.NewEventKey(tcell.KeyRune, "v", tcell.ModNone)
	deadline = time.After(2 * time.Second)
	for {
		select {
		case <-scr.shows:
			if strings.Contains(scr.text(), "--secret-arg") {
				goto revealed
			}
		case <-deadline:
			t.Fatalf("v reveal not rendered:\n%s", scr.text())
		}
	}
revealed:
	scr.events <- tcell.NewEventKey(tcell.KeyRune, "q", tcell.ModNone)
	if err := waitRun(t, done); err != nil {
		t.Fatalf("Run q error: %v", err)
	}
	if scr.finiCalls.Load() != 1 {
		t.Fatalf("Fini calls = %d", scr.finiCalls.Load())
	}
}

func TestRunContextCancelAndInitFailureRestorePaths(t *testing.T) {
	scr := newFakeScreen(80, 24)
	ctx, cancel := context.WithCancel(context.Background())
	source := &fakeSource{snap: testSnapshot(testProc(1, 0, "init", "root", 1, 1024, 0, "init"))}
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, scr, Deps{Source: source, Now: testClock, Hostname: "h"})
	}()
	scr.waitShow(t)
	cancel()
	if err := waitRun(t, done); err != nil {
		t.Fatalf("cancel Run error: %v", err)
	}
	if scr.finiCalls.Load() != 1 {
		t.Fatalf("Fini calls after cancel = %d", scr.finiCalls.Load())
	}

	bad := newFakeScreen(80, 24)
	bad.initErr = errors.New("terminal init failed")
	if err := Run(context.Background(), bad, Deps{Source: source}); err == nil {
		t.Fatalf("Init failure should return an error")
	}
}

type spyScreen struct {
	*fakeScreen
	titleCalls        atomic.Int32
	notificationCalls atomic.Int32
	clipboardCalls    atomic.Int32
}

func (s *spyScreen) SetTitle(string)                 { s.titleCalls.Add(1) }
func (s *spyScreen) ShowNotification(string, string) { s.notificationCalls.Add(1) }
func (s *spyScreen) SetClipboard([]byte)             { s.clipboardCalls.Add(1) }
func (s *spyScreen) GetClipboard()                   { s.clipboardCalls.Add(1) }

func TestRunNeverCallsTitleNotificationOrClipboard(t *testing.T) {
	source := &fakeSource{snap: testSnapshot(testProc(10, 0, "evil\x1b]0;title\x07", "root", 1, 1024, 0, "evil"))}
	base := newFakeScreen(100, 30)
	spy := &spyScreen{fakeScreen: base}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, spy, Deps{Source: source, Now: testClock, Hostname: "h"})
	}()
	base.waitShow(t)
	base.events <- tcell.NewEventKey(tcell.KeyRune, "q", tcell.ModNone)
	if err := waitRun(t, done); err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if spy.titleCalls.Load() != 0 || spy.notificationCalls.Load() != 0 || spy.clipboardCalls.Load() != 0 {
		t.Fatalf("terminal side channels called: title=%d notify=%d clipboard=%d",
			spy.titleCalls.Load(), spy.notificationCalls.Load(), spy.clipboardCalls.Load())
	}
}

// Ensure the narrow Screen abstraction is satisfied by a real tcell.Screen.
var _ Screen = (tcell.Screen)(nil)
