package tui

import (
	"strings"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
)

func TestFormatHelpers(t *testing.T) {
	if got := FormatBytesCompact(184 << 20); got != "184M" {
		t.Errorf("FormatBytesCompact = %q", got)
	}
	if got := FormatBytes(184 << 20); got != "184 MiB" {
		t.Errorf("FormatBytes = %q", got)
	}
	if got := FormatBytes(512); got != "512 B" {
		t.Errorf("FormatBytes small = %q", got)
	}
	if got := FormatCPU(12.5); got != "12.5%" {
		t.Errorf("FormatCPU = %q", got)
	}
	if got := FormatAge(0.3); got != "0.3s" {
		t.Errorf("FormatAge = %q", got)
	}
	for _, tc := range []struct {
		state model.DataState
		want  string
	}{
		{model.Waiting, "waiting"},
		{model.Stale, "stale"},
		{model.Denied, "restricted"},
		{model.Unavailable, "unavailable"},
		{model.Exited, "exited"},
		{model.Incomplete, "missing"},
	} {
		reason := ""
		if tc.state == model.Incomplete {
			reason = "missing file"
		}
		if got := AbsentLabel(tc.state, reason); !strings.Contains(got, tc.want) {
			t.Errorf("AbsentLabel(%v) = %q, want contains %q", tc.state, got, tc.want)
		}
	}
}

func TestProcessListColumnsDropLowPriorityBeforeCommand(t *testing.T) {
	snap := goldenSnapshot()
	for _, width := range []int{40, 60, 80, 109, 120, 200} {
		app := newTestApp(width, 24, snap)
		_, text := renderText(app, width, 24)
		if !strings.Contains(text, "PID") || !strings.Contains(text, "COMMAND") {
			t.Fatalf("width %d lost required columns:\n%s", width, text)
		}
		if !strings.Contains(text, "nginx") {
			t.Fatalf("width %d lost command content:\n%s", width, text)
		}
		if width >= 110 && !strings.Contains(text, "Details") {
			t.Fatalf("width %d missing detail pane:\n%s", width, text)
		}
	}
}

func TestPortsLensPlaceholderAndEscapeClear(t *testing.T) {
	snap := testSnapshot(testProc(10, 0, "alpha", "www", 10, 10<<20, 0, "alpha"))
	app := newTestApp(80, 24, snap)
	pressRune(app, '2')
	_, text := renderText(app, 80, 24)
	if !strings.Contains(text, "Ports") {
		t.Fatalf("ports placeholder missing:\n%s", text)
	}
	if !strings.Contains(text, "Loading sockets") && !strings.Contains(text, "No sockets") {
		t.Fatalf("empty Ports lens should show honest loading/empty state:\n%s", text)
	}
	pressKey(app, KeyEsc)
	if app.Lens() != "processes" {
		t.Fatalf("Esc from Ports did not return to Processes: %q", app.Lens())
	}
}
