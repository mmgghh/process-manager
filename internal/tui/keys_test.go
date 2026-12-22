package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

func TestLensKeysAndPortsPlaceholder(t *testing.T) {
	snap := testSnapshot(
		testProc(20, 1, "higher", "www", 50, 20<<20, 0, "higher"),
		testProc(10, 1, "lower", "www", 10, 11<<20, 0, "lower"),
	)
	app := newTestApp(120, 40, snap)
	if app.Lens() != collector.ViewProcesses {
		t.Fatalf("initial lens = %q", app.Lens())
	}
	effects := pressRune(app, '2')
	ve, ok := findEffect[ViewEffect](effects)
	if !ok || ve.View != collector.ViewPorts {
		t.Fatalf("2 key effects = %#v", effects)
	}
	if app.Lens() != collector.ViewPorts {
		t.Fatalf("lens after 2 = %q", app.Lens())
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "Ports") {
		t.Fatalf("ports placeholder not rendered:\n%s", text)
	}
	if strings.Contains(text, "higher") {
		t.Fatalf("process list rendered in Ports lens:\n%s", text)
	}
	effects = pressRune(app, '1')
	ve, ok = findEffect[ViewEffect](effects)
	if !ok || ve.View != collector.ViewProcesses {
		t.Fatalf("1 key effects = %#v", effects)
	}
	if app.Lens() != collector.ViewProcesses {
		t.Fatalf("lens after 1 = %q", app.Lens())
	}
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "higher") {
		t.Fatalf("processes not rendered after returning:\n%s", text)
	}
}

func TestQuitKeysAndInputModeDoesNotQuitOnQ(t *testing.T) {
	snap := testSnapshot(testProc(1, 0, "init", "root", 1, 1024, 0, "init"))
	app := newTestApp(80, 24, snap)
	if effects := pressRune(app, 'q'); !hasEffect[QuitEffect](effects) {
		t.Fatalf("q should quit, got %#v", effects)
	}
	app = newTestApp(80, 24, snap)
	if effects := pressKey(app, KeyCtrlC); !hasEffect[QuitEffect](effects) {
		t.Fatalf("Ctrl-C should quit, got %#v", effects)
	}
	app = newTestApp(80, 24, snap)
	pressRune(app, '/')
	if effects := pressRune(app, 'q'); hasEffect[QuitEffect](effects) {
		t.Fatalf("q typed in search input must not quit: %#v", effects)
	}
	if app.Query().Text != "q" {
		t.Fatalf("query text = %q", app.Query().Text)
	}
	if effects := pressKey(app, KeyCtrlC); !hasEffect[QuitEffect](effects) {
		t.Fatalf("Ctrl-C should quit even in input mode: %#v", effects)
	}
}

func TestNavigationKeysAndSelection(t *testing.T) {
	snap := testSnapshot(
		testProc(30, 0, "third", "root", 30, 3<<20, 0, "third"),
		testProc(20, 0, "second", "root", 20, 2<<20, 0, "second"),
		testProc(10, 0, "first", "root", 10, 1<<20, 0, "first"),
		testProc(40, 0, "fourth", "root", 5, 4<<20, 0, "fourth"),
	)
	app := newTestApp(120, 40, snap)
	ids := app.VisibleIDs()
	if len(ids) != 4 || ids[0].PID != 30 {
		t.Fatalf("initial order = %v", ids)
	}
	if app.SelectedID().PID != 30 {
		t.Fatalf("initial selected = %v", app.SelectedID())
	}
	assertSel := func(want int) {
		t.Helper()
		if got := app.SelectedID().PID; got != want {
			t.Fatalf("selected PID = %d, want %d", got, want)
		}
	}
	pressKey(app, KeyDown)
	assertSel(20)
	pressRune(app, 'j')
	assertSel(10)
	pressRune(app, 'k')
	assertSel(20)
	pressKey(app, KeyUp)
	assertSel(30)
	pressKey(app, KeyUp)
	assertSel(30) // clamp at top
	pressKey(app, KeyEnd)
	assertSel(40)
	pressKey(app, KeyDown)
	assertSel(40) // clamp at bottom
	pressKey(app, KeyHome)
	assertSel(30)
	pressKey(app, KeyPgDn)
	assertSel(40)
	pressKey(app, KeyPgUp)
	assertSel(30)
	// Navigation never changes the underlying row order and emits a target effect.
	effects := pressKey(app, KeyDown)
	te, ok := findEffect[TargetEffect](effects)
	if !ok || te.ID.PID != 20 {
		t.Fatalf("target effect = %#v from %#v", te, effects)
	}
}

func TestPauseRefreshAndAgeTick(t *testing.T) {
	snap := testSnapshot(testProc(1, 0, "init", "root", 1, 1024, 0, "init"))
	app := newTestApp(120, 40, snap)
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "data 0.3s old") {
		t.Fatalf("initial age missing:\n%s", text)
	}
	effects := pressRune(app, ' ')
	pe, ok := findEffect[PauseEffect](effects)
	if !ok || !pe.Paused || !app.Paused() {
		t.Fatalf("pause effect = %#v / %#v", pe, effects)
	}
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "PAUSED") {
		t.Fatalf("PAUSED marker missing:\n%s", text)
	}
	// Age advances on tick even while paused and without a new snapshot.
	later := testTime.Add(2 * time.Second)
	app.Update(TickEvent{Now: later})
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "data 2.3s old") {
		t.Fatalf("advanced age missing while paused:\n%s", text)
	}
	effects = pressRune(app, ' ')
	pe, ok = findEffect[PauseEffect](effects)
	if !ok || pe.Paused || app.Paused() {
		t.Fatalf("resume effect = %#v / %#v", pe, effects)
	}
	effects = pressRune(app, 'r')
	re, ok := findEffect[RefreshEffect](effects)
	if !ok || re.Scope != collector.ScopeList {
		t.Fatalf("refresh effect = %#v from %#v", re, effects)
	}
}

func TestEnterEscDetailFocusAndTabs(t *testing.T) {
	snap := testSnapshot(
		testProc(10, 0, "alpha", "www", 12, 10<<20, 0, "alpha", "--flag"),
		testProc(20, 0, "beta", "root", 2, 5<<20, 0, "beta"),
	)
	app := newTestApp(80, 24, snap)
	_, text := renderText(app, 80, 24)
	if strings.Contains(text, "Details") {
		t.Fatalf("narrow list should not show full-screen detail before Enter:\n%s", text)
	}
	effects := pressKey(app, KeyEnter)
	if !hasEffect[RefreshEffect](effects) {
		t.Fatalf("Enter should request detail refresh, got %#v", effects)
	}
	_, text = renderText(app, 80, 24)
	if !strings.Contains(text, "Details") || !strings.Contains(text, "Overview") || !strings.Contains(text, "Threads") {
		t.Fatalf("detail screen missing tabs:\n%s", text)
	}
	pressKey(app, KeyTab)
	_, text = renderText(app, 80, 24)
	if !strings.Contains(text, "Threads") {
		t.Fatalf("Threads tab not rendered:\n%s", text)
	}
	pressKey(app, KeyBacktab)
	pressKey(app, KeyEsc)
	_, text = renderText(app, 80, 24)
	if strings.Contains(text, "Details ·") {
		t.Fatalf("Esc did not leave narrow detail:\n%s", text)
	}
}

func TestHelpOverlay(t *testing.T) {
	snap := testSnapshot(testProc(10, 0, "alpha", "www", 12, 10<<20, 0, "alpha"))
	app := newTestApp(120, 40, snap)
	pressRune(app, '?')
	_, text := renderText(app, 120, 40)
	for _, want := range []string{"Help", "Space", "quit", "Ctrl-C", "Enter"} {
		if !strings.Contains(text, want) {
			t.Fatalf("help missing %q:\n%s", want, text)
		}
	}
	// Other keys are ignored while help is open.
	pressRune(app, 's')
	if !strings.Contains(app.SortName(), "cpu") {
		t.Fatalf("help overlay allowed key to change state")
	}
	pressRune(app, '?')
	_, text = renderText(app, 120, 40)
	if strings.Contains(text, "Help —") {
		t.Fatalf("help did not close:\n%s", text)
	}
	pressRune(app, '?')
	pressKey(app, KeyEsc)
	_, text = renderText(app, 120, 40)
	if strings.Contains(text, "Help —") {
		t.Fatalf("Esc did not close help:\n%s", text)
	}
}

func TestSortCyclesReverseAndStableOrder(t *testing.T) {
	snap := testSnapshot(
		testProc(1, 0, "lowcpu-huge", "root", 1, 900<<20, 10, "a"),
		testProc(2, 0, "midcpu-mid", "root", 50, 100<<20, 500, "b"),
		testProc(3, 0, "highcpu-tiny", "root", 90, 10<<20, 1, "c"),
	)
	app := newTestApp(120, 40, snap)
	if got := visibleIDs(app); got[0].PID != 3 || got[1].PID != 2 || got[2].PID != 1 {
		t.Fatalf("cpu desc order = %v", got)
	}
	pressRune(app, 's') // RAM
	if got := visibleIDs(app); got[0].PID != 1 || got[1].PID != 2 || got[2].PID != 3 {
		t.Fatalf("ram desc order = %v", got)
	}
	pressRune(app, 's') // swap
	if got := visibleIDs(app); got[0].PID != 2 || got[1].PID != 1 || got[2].PID != 3 {
		t.Fatalf("swap desc order = %v", got)
	}
	pressRune(app, 's') // CPU again
	pressRune(app, 'S')
	if got := visibleIDs(app); got[0].PID != 1 || got[1].PID != 2 || got[2].PID != 3 {
		t.Fatalf("cpu asc order after reverse = %v", got)
	}
	// Selection continuity: descending CPU order selected PID 3 initially;
	// after sorts selection remains PID 3.
	if app.SelectedID().PID != 3 {
		t.Fatalf("selected changed during sort: %v", app.SelectedID())
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(text), "sort") {
		t.Fatalf("header should show sort mode:\n%s", text)
	}
}

func TestTreeToggleWithContextAncestors(t *testing.T) {
	snap := testSnapshot(
		testProc(10, 0, "parent", "root", 1, 1<<20, 0, "parent"),
		testProc(20, 10, "middle", "root", 2, 2<<20, 0, "middle"),
		testProc(30, 20, "target", "www", 30, 3<<20, 0, "target"),
		testProc(40, 10, "sibling", "root", 4, 4<<20, 0, "sibling"),
	)
	app := newTestApp(120, 40, snap)
	// Filter by owner so only target matches; ancestors become dim context.
	pressRune(app, 'f')
	for _, ev := range runeEvents("www") {
		app.Update(ev)
	}
	pressKey(app, KeyEnter)
	if got := visibleIDs(app); len(got) != 1 || got[0].PID != 30 {
		t.Fatalf("filtered ids = %v", got)
	}
	pressRune(app, 't')
	ids := visibleIDs(app)
	if len(ids) != 1 || ids[0].PID != 30 {
		t.Fatalf("tree selectable ids = %v, context must not be selectable", ids)
	}
	if app.RowCount() != 1 {
		t.Fatalf("match/selectable count = %d, want 1", app.RowCount())
	}
	s, text := renderText(app, 120, 40)
	if !strings.Contains(text, "parent") || !strings.Contains(text, "middle") || !strings.Contains(text, "target") {
		t.Fatalf("tree context missing:\n%s", text)
	}
	if strings.Contains(text, "sibling") {
		t.Fatalf("nonmatching sibling should be hidden in tree:\n%s", text)
	}
	// Context ancestor rows use the muted/dim style.
	foundContext := false
	for y := 0; y < 24; y++ {
		rowText := s.RowText(y)
		if !strings.Contains(rowText, "parent") {
			continue
		}
		for x := 0; x < 80; x++ {
			c := s.Cell(x, y)
			if c.Text != " " && c.Style == DefaultTheme().Muted {
				foundContext = true
				break
			}
		}
		if foundContext {
			break
		}
	}
	if !foundContext {
		t.Fatalf("context ancestor not rendered with muted style")
	}
	// Navigation skips context rows and stays on the matching target.
	pressKey(app, KeyUp)
	pressKey(app, KeyDown)
	if app.SelectedID().PID != 30 {
		t.Fatalf("navigation selected context row: %v", app.SelectedID())
	}
	pressRune(app, 't')
}

func TestKernelThreadToggle(t *testing.T) {
	kernel := testProc(2, 0, "kworker/0:1", "root", 0, 0, 0, "")
	kernel.KernelThread = true
	snap := testSnapshot(
		testProc(1, 0, "normal", "root", 1, 1<<20, 0, "normal"),
		kernel,
	)
	app := newTestApp(120, 40, snap)
	if ids := app.VisibleIDs(); len(ids) != 1 || ids[0].PID != 1 {
		t.Fatalf("kernel thread visible by default: %v", ids)
	}
	_, text := renderText(app, 120, 40)
	if strings.Contains(text, "kworker") {
		t.Fatalf("kernel thread rendered while hidden:\n%s", text)
	}
	pressRune(app, 'k')
	if ids := app.VisibleIDs(); len(ids) != 2 {
		t.Fatalf("kernel toggle show ids = %v", ids)
	}
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "kworker") {
		t.Fatalf("kernel thread missing when shown:\n%s", text)
	}
	pressRune(app, 'k')
	if ids := app.VisibleIDs(); len(ids) != 1 {
		t.Fatalf("kernel toggle hide ids = %v", ids)
	}
}

func TestFilterOwnerUnitStateRecentCPU(t *testing.T) {
	// CPU 12% process stays sleeping; recent CPU must include sleeping processes
	// with measurable activity in the last window.
	sleepingActive := testProc(1, 0, "active-sleeper", "www", 12, 10<<20, 0, "s1")
	stopped := testProc(2, 0, "stopped-www", "www", 0, 10<<20, 0, "s2")
	stopped.State = model.ProcessStopped
	stopped.CPU = measured[float64](0)
	otherUser := testProc(3, 0, "root-worker", "root", 25, 20<<20, 0, "s3")
	otherUnit := testProc(4, 0, "other-unit", "www", 30, 30<<20, 0, "s4")
	otherUnit.Unit.Unit = "ssh.service"
	waitingCPU := testProc(5, 0, "waiting-cpu", "www", 0, 40<<20, 0, "s5")
	waitingCPU.CPU = waiting[float64]("first sample")
	snap := testSnapshot(sleepingActive, stopped, otherUser, otherUnit, waitingCPU)
	app := newTestApp(120, 40, snap)

	pressRune(app, 'f')
	if !app.InputActive() {
		t.Fatalf("f should open filter input")
	}
	for _, ev := range runeEvents("www") {
		app.Update(ev)
	}
	if ids := app.VisibleIDs(); len(ids) != 4 {
		t.Fatalf("owner filter ids = %v", ids)
	}
	pressKey(app, KeyTab) // unit field
	for _, ev := range runeEvents("test.service") {
		app.Update(ev)
	}
	// All four www rows have test.service except otherUnit has ssh.service.
	if ids := app.VisibleIDs(); len(ids) != 3 {
		t.Fatalf("unit filter ids = %v", ids)
	}
	pressKey(app, KeyTab) // state field
	pressRune(app, ' ')   // All -> R
	pressRune(app, ' ')   // R -> S
	ids := app.VisibleIDs()
	foundActive := false
	for _, id := range ids {
		if id.PID == 1 {
			foundActive = true
		}
		if id.PID == 2 {
			t.Fatalf("stopped state survived state=S filter: %v", ids)
		}
	}
	if !foundActive {
		t.Fatalf("sleeping active row missing from state=S filter: %v", ids)
	}
	pressKey(app, KeyTab) // recent CPU toggle
	pressRune(app, ' ')
	ids = app.VisibleIDs()
	if len(ids) != 1 || ids[0].PID != 1 {
		t.Fatalf("recent-CPU filter ids = %v, want active sleeper PID 1", ids)
	}
	_, text := renderText(app, 120, 40)
	for _, want := range []string{"owner", "unit", "state", "recent"} {
		if !strings.Contains(strings.ToLower(text), want) {
			t.Fatalf("filter bar missing %q:\n%s", want, text)
		}
	}
	// Esc clears filters and closes filter mode.
	pressKey(app, KeyEsc)
	if app.InputActive() {
		t.Fatalf("Esc did not close filter input")
	}
	if ids := app.VisibleIDs(); len(ids) != 5 {
		t.Fatalf("filters not cleared on Esc: %v", ids)
	}
}

func TestSearchInputMatchCaseExactNameAndEsc(t *testing.T) {
	worker := testProc(1, 0, "Worker", "root", 1, 1<<20, 0, "Worker")
	python := testProc(2, 0, "python", "root", 2, 2<<20, 0, "python")
	python3 := testProc(3, 0, "python3", "root", 3, 3<<20, 0, "python3")
	exePython := testProc(4, 0, "runner", "root", 4, 4<<20, 0, "runner")
	exePython.Exe = measured("/usr/bin/python")
	snap := testSnapshot(worker, python, python3, exePython)
	app := newTestApp(120, 40, snap)

	pressRune(app, '/')
	for _, ev := range runeEvents("work") {
		app.Update(ev)
	}
	if ids := app.VisibleIDs(); len(ids) != 1 || ids[0].PID != 1 {
		t.Fatalf("case-insensitive substring ids = %v", ids)
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "Match case") || !strings.Contains(text, "Exact name") {
		t.Fatalf("search bar missing toggles:\n%s", text)
	}
	pressKey(app, KeyTab) // Match case field
	pressRune(app, ' ')
	if ids := app.VisibleIDs(); len(ids) != 0 {
		t.Fatalf("Match case should exclude Worker for query work: %v", ids)
	}
	pressRune(app, ' ') // back off
	if ids := app.VisibleIDs(); len(ids) != 1 {
		t.Fatalf("turning Match case off restored ids = %v", ids)
	}
	// Esc clears query and closes input.
	pressKey(app, KeyEsc)
	if app.InputActive() || app.Query().Text != "" {
		t.Fatalf("Esc did not clear search: %#v", app.Query())
	}
	if ids := app.VisibleIDs(); len(ids) != 4 {
		t.Fatalf("clear search ids = %v", ids)
	}

	// Exact name search over python/python3/runner(exe python).
	pressRune(app, '/')
	for _, ev := range runeEvents("python") {
		app.Update(ev)
	}
	pressKey(app, KeyTab) // Match case
	pressKey(app, KeyTab) // Exact name
	pressRune(app, ' ')
	ids := visibleIDs(app)
	seen := map[int]bool{}
	for _, id := range ids {
		seen[id.PID] = true
	}
	if !seen[2] || !seen[4] || seen[3] {
		t.Fatalf("exact python search ids = %v, want 2 and 4 but not 3", ids)
	}
	if ids[0].PID != 2 {
		t.Fatalf("exact reported name should rank before exact exe: %v", ids)
	}
	pressKey(app, KeyEsc)
}

func TestArgvRevealedOnlyByVAndResetsOnTargetChangeAndClose(t *testing.T) {
	p1 := testProc(10, 0, "alpha", "www", 10, 10<<20, 0, "alpha", "--token=secret-one")
	p2 := testProc(20, 0, "beta", "www", 5, 5<<20, 0, "beta", "--token=secret-two")
	app := newTestApp(120, 40, testSnapshot(p1, p2))
	_, text := renderText(app, 120, 40)
	if strings.Contains(text, "secret-one") || strings.Contains(text, "--token") {
		t.Fatalf("argv leaked in list or hidden details:\n%s", text)
	}
	if !strings.Contains(text, "Arguments hidden") {
		t.Fatalf("hidden arguments hint missing:\n%s", text)
	}
	pressRune(app, 'v')
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "secret-one") || !strings.Contains(text, "--token=secret-one") {
		t.Fatalf("v did not reveal argv:\n%s", text)
	}
	// Changing target hides argv and resets reveal.
	pressKey(app, KeyDown)
	_, text = renderText(app, 120, 40)
	if strings.Contains(text, "secret-one") || strings.Contains(text, "secret-two") {
		t.Fatalf("argv stayed visible after target change:\n%s", text)
	}
	if !strings.Contains(text, "Arguments hidden") {
		t.Fatalf("hidden hint missing after target change:\n%s", text)
	}
	pressRune(app, 'v')
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "secret-two") {
		t.Fatalf("argv not revealed for new target:\n%s", text)
	}
	// Esc returns to list and hides argv again.
	pressKey(app, KeyEnter)
	pressKey(app, KeyEsc)
	_, text = renderText(app, 120, 40)
	if strings.Contains(text, "secret-two") {
		t.Fatalf("Esc closing detail did not hide argv:\n%s", text)
	}
	pressRune(app, 'v')
	pressRune(app, '2')
	pressRune(app, '1')
	_, text = renderText(app, 120, 40)
	if strings.Contains(text, "secret-two") || !strings.Contains(text, "Arguments hidden") {
		t.Fatalf("view change did not reset argv reveal:\n%s", text)
	}
}

func TestAT04InjectedArgvControlBytesNeverAffectSurface(t *testing.T) {
	evilArgs := []string{
		"evil",
		"\x1b[2J\x1b]52;c;c2VjcmV0\x07",
		"\u009b31m\u202e\n\r\t\xff",
	}
	p := testProc(10, 0, "evil\x1b[31mname", "www", 10, 10<<20, 0, evilArgs...)
	app := newTestApp(120, 40, testSnapshot(p))
	pressKey(app, KeyEnter)
	pressRune(app, 'v')
	s, text := renderText(app, 120, 40)
	for _, line := range strings.Split(text, "\n") {
		assertSafeDisplay(t, line)
	}
	for y := 0; y < 40; y++ {
		for x := 0; x < 120; x++ {
			c := s.Cell(x, y)
			assertSafeDisplay(t, c.Text)
		}
	}
	// Escaped forms are visible/inert, never executed.
	if !strings.Contains(text, `\x1b[2J`) || !strings.Contains(text, `\u202e`) {
		t.Fatalf("expected visible escapes in rendered argv:\n%s", text)
	}
	allowedStyles := map[Style]bool{}
	theme := DefaultTheme()
	for _, tok := range []Token{TokenText, TokenMuted, TokenAccent, TokenSelected, TokenWarning, TokenDanger, TokenLabel, TokenRule} {
		allowedStyles[theme.Style(tok)] = true
	}
	for y := 0; y < 40; y++ {
		for x := 0; x < 120; x++ {
			c := s.Cell(x, y)
			if !allowedStyles[c.Style] {
				t.Fatalf("unexpected style %#v at %d,%d (possible escape style injection)", c.Style, x, y)
			}
		}
	}
}

func TestLayoutsWideVsNarrowAndAdaptiveColumns(t *testing.T) {
	snap := testSnapshot(
		testProc(10, 0, "alpha", "www", 12, 10<<20, 1<<20, "alpha"),
		testProc(20, 0, "beta", "root", 2, 5<<20, 0, "beta"),
	)
	wide := newTestApp(120, 40, snap)
	_, wideText := renderText(wide, 120, 40)
	if !strings.Contains(wideText, "Details") {
		t.Fatalf("wide layout missing detail pane:\n%s", wideText)
	}
	if !strings.Contains(wideText, "PID") || !strings.Contains(wideText, "COMMAND") ||
		!strings.Contains(wideText, "CPU%") || !strings.Contains(wideText, "RSS") ||
		!strings.Contains(wideText, "USER") || !strings.Contains(wideText, "UNIT") ||
		!strings.Contains(wideText, "STATE") {
		t.Fatalf("wide layout columns missing:\n%s", wideText)
	}
	if !strings.Contains(wideText, "UNIT") {
		t.Fatalf("wide layout should include unit column:\n%s", wideText)
	}
	narrow := newTestApp(80, 24, snap)
	_, narrowText := renderText(narrow, 80, 24)
	if strings.Contains(narrowText, "Details") {
		t.Fatalf("narrow list should not show detail pane:\n%s", narrowText)
	}
	if !strings.Contains(narrowText, "PID") || !strings.Contains(narrowText, "COMMAND") {
		t.Fatalf("narrow layout missing columns:\n%s", narrowText)
	}
	if strings.Contains(narrowText, "SWAP") {
		t.Fatalf("narrow layout should drop low-priority SWAP column:\n%s", narrowText)
	}
	if !strings.Contains(narrowText, "alpha") || !strings.Contains(narrowText, "beta") {
		t.Fatalf("command column truncated away:\n%s", narrowText)
	}
	// Threshold at 110 columns.
	app109 := newTestApp(109, 30, snap)
	_, t109 := renderText(app109, 109, 30)
	if strings.Contains(t109, "Details") {
		t.Fatalf("109 columns should use narrow layout")
	}
	app110 := newTestApp(110, 30, snap)
	_, t110 := renderText(app110, 110, 30)
	if !strings.Contains(t110, "Details") {
		t.Fatalf("110 columns should use master-detail layout:\n%s", t110)
	}
	// Narrow Enter opens full-screen detail; Esc returns to list.
	pressKey(narrow, KeyEnter)
	_, detailText := renderText(narrow, 80, 24)
	if !strings.Contains(detailText, "Details") || !strings.Contains(detailText, "Overview") {
		t.Fatalf("narrow detail missing:\n%s", detailText)
	}
	pressKey(narrow, KeyEsc)
	_, listText := renderText(narrow, 80, 24)
	if strings.Contains(listText, "Details ·") {
		t.Fatalf("Esc did not return narrow detail to list:\n%s", listText)
	}
}

func TestMissingRestrictedStaleAndNoColorLabels(t *testing.T) {
	p := testProc(10, 0, "missing-fields", "www", 0, 0, 0, "x")
	p.CPU = waiting[float64]("first sample")
	p.RSS = absent[uint64](model.Denied, "permission denied")
	p.Swap = absent[uint64](model.Stale, "older than cadence")
	p.Threads = absent[int](model.Unavailable, "procfs unavailable")
	p.UserInfo = absent[string](model.Denied, "permission denied")
	p.Args = absent[[]string](model.Denied, "permission denied")
	p.Exe = absent[string](model.Incomplete, "missing file")
	p.Unit.State = model.Denied
	p.Unit.Reason = "permission denied"
	snap := testSnapshot(p)
	app := newTestApp(120, 40, snap)
	// Add detail with denied PSS and exited flag on a second row.
	d := model.ProcessDetail{
		State:      model.Incomplete,
		Reason:     "smaps denied",
		ObservedAt: testTime,
		Process:    p,
		PSS:        absent[uint64](model.Denied, "permission denied"),
		PSSSwap:    absent[uint64](model.Unavailable, "not supported"),
		SmapsSwap:  absent[uint64](model.Stale, "old sample"),
	}
	pressKey(app, KeyEnter)
	detailUpdate(app, p.ID, d, model.ThreadList{State: model.Measured, ObservedAt: testTime})
	_, text := renderText(app, 120, 40)
	lower := strings.ToLower(text)
	for _, want := range []string{"waiting", "denied", "stale", "unavailable", "missing", "restricted", "incomplete"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("label %q missing:\n%s", want, text)
		}
	}
	pressRune(app, 'v')
	_, text = renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(text), "restricted") {
		t.Fatalf("denied argv label missing after reveal:\n%s", text)
	}

	// NoColor theme never emits color values.
	noColor := NewApp(AppOptions{Width: 120, Height: 40, Theme: NoColorTheme(), Now: testClock, Hostname: "debian13", InitialSnapshot: &snap})
	s, _ := renderText(noColor, 120, 40)
	for y := 0; y < 40; y++ {
		for x := 0; x < 120; x++ {
			st := s.Cell(x, y).Style
			if st.Fg != ColorDefault || st.Bg != ColorDefault {
				t.Fatalf("no-color style has color %#v at %d,%d", st, x, y)
			}
		}
	}
}

func TestSearchMatchFieldIdentifiedInUI(t *testing.T) {
	p := testProc(10, 0, "curl", "www", 1, 1<<20, 0, "curl", "--url=https://secret-search.example")
	app := newTestApp(120, 40, testSnapshot(p))
	pressRune(app, '/')
	for _, ev := range runeEvents("secret-search") {
		app.Update(ev)
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "match") || !strings.Contains(text, "argv") {
		t.Fatalf("matched field not identified in UI:\n%s", text)
	}
}

func TestUpdateGenerationAndTargetStalenessRejected(t *testing.T) {
	p1 := testProc(10, 0, "alpha", "root", 2, 1<<20, 0, "alpha")
	p2 := testProc(20, 0, "beta", "root", 1, 2<<20, 0, "beta")
	app := newTestApp(120, 40, testSnapshot(p1, p2))
	if app.SelectedID().PID != 10 {
		t.Fatalf("initial selection = %d, want 10", app.SelectedID().PID)
	}
	// Stale view update is ignored.
	staleView := updateWithView(app, collector.ViewPorts, collector.ScopeList, 99, testSnapshot(p1))
	app.Update(staleView)
	if len(app.VisibleIDs()) != 2 {
		t.Fatalf("stale view update changed rows: %v", app.VisibleIDs())
	}
	// Stale generation for current view is ignored.
	app.Update(UpdateEvent{Update: collector.Update{
		View: app.Lens(), Scope: collector.ScopeList, Generation: 5,
		ObservedAt: testTime, Snapshot: pointerSnapshot(testSnapshot(p1, p2)),
	}})
	genBefore := app.UpdateGeneration(collector.ScopeList)
	app.Update(UpdateEvent{Update: collector.Update{
		View: app.Lens(), Scope: collector.ScopeList, Generation: genBefore - 1,
		ObservedAt: testTime, Snapshot: pointerSnapshot(testSnapshot(p2)),
	}})
	if ids := app.VisibleIDs(); len(ids) != 2 || ids[0].PID != 10 {
		t.Fatalf("older generation replaced rows: %v", ids)
	}
	// Detail update for a different target (stale after selection change) is ignored.
	pressKey(app, KeyDown) // select p2
	app.Update(UpdateEvent{Update: collector.Update{
		View: app.Lens(), Scope: collector.ScopeDetail, Generation: 3,
		Target: p1.ID, ObservedAt: testTime,
		Detail:  &model.ProcessDetail{State: model.Measured, Process: p1},
		Threads: &model.ThreadList{State: model.Measured},
	}})
	_, text := renderText(app, 120, 40)
	if strings.Contains(text, "Details · 10") {
		t.Fatalf("stale detail for old target rendered:\n%s", text)
	}
	if !strings.Contains(text, "Details · 20") {
		t.Fatalf("current selected detail title missing:\n%s", text)
	}
}

func updateWithView(app *App, view collector.ViewID, scope collector.Scope, gen uint64, snap model.ProcessSnapshot) UpdateEvent {
	return UpdateEvent{Update: collector.Update{View: view, Scope: scope, Generation: gen, ObservedAt: snap.ObservedAt, Snapshot: &snap}}
}

func pointerSnapshot(s model.ProcessSnapshot) *model.ProcessSnapshot { return &s }
