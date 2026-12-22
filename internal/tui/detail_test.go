package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

func TestDetailOverviewAndThreadsRender(t *testing.T) {
	p := testProc(10, 1, "nginx", "www", 12.5, 184<<20, 0, "nginx", "-g", "daemon off;")
	p.State = model.ProcessRunning
	p.Threads = measured(3)
	p.StartTime = testTime.Add(-(2*24*time.Hour + 4*time.Hour + 11*time.Minute))
	p.Uptime = 2*24*time.Hour + 4*time.Hour + 11*time.Minute
	p.Exe = measured("/usr/sbin/nginx")
	p.Unit = model.UnitMembership{State: model.Measured, Unit: "nginx.service", UnitType: "service", Relationship: model.UnitRelationshipOwner, Source: model.UnitSourceSystemd}
	snap := testSnapshot(p)
	app := newTestApp(120, 40, snap)
	detail := model.ProcessDetail{
		State:      model.Measured,
		ObservedAt: testTime,
		Process:    p,
		PSS:        measured(uint64(100 << 20)),
		PSSSwap:    measured(uint64(0)),
		SmapsSwap:  measured(uint64(0)),
	}
	threads := model.ThreadList{
		State:      model.Incomplete,
		Reason:     "thread limit reached",
		ObservedAt: testTime,
		Threads: []model.Thread{
			{TID: 10, Name: "nginx", State: model.ProcessRunning, CPU: measured(7.5)},
			{TID: 11, Name: "worker", State: model.ProcessSleeping, CPU: waiting[float64]("first sample")},
		},
		Truncated: true,
	}
	pressKey(app, KeyEnter)
	detailUpdate(app, p.ID, detail, threads)
	_, text := renderText(app, 120, 40)
	for _, want := range []string{"Details · 10 nginx", "Overview", "Threads", "RSS", "PSS 100 MiB", "Executable /usr/sbin/nginx", "Arguments hidden", "started", "uptime", "2d 04:11", "nginx.service"} {
		if !strings.Contains(text, want) {
			t.Fatalf("overview missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "daemon off;") || strings.Contains(text, "-g") {
		t.Fatalf("argv visible before v:\n%s", text)
	}
	pressKey(app, KeyTab) // Threads tab
	_, text = renderText(app, 120, 40)
	for _, want := range []string{"Threads", "10", "11", "nginx", "worker", "waiting", "thread limit reached", "truncated"} {
		if !strings.Contains(text, want) {
			t.Fatalf("threads tab missing %q:\n%s", want, text)
		}
	}
	// Revealing argv shows full argument boundaries joined with spaces.
	pressKey(app, KeyBacktab)
	pressRune(app, 'v')
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "nginx -g daemon off;") {
		t.Fatalf("revealed argv missing:\n%s", text)
	}
}

func TestDetailDeniedAndMissingStatesRenderLabels(t *testing.T) {
	p := testProc(15, 1, "restricted", "www", 0, 10<<20, 0, "x")
	p.CPU = waiting[float64]("first sample")
	p.Swap = absent[uint64](model.Stale, "older than cadence")
	p.Args = absent[[]string](model.Denied, "permission denied")
	p.Exe = absent[string](model.Denied, "permission denied")
	snap := testSnapshot(p)
	app := newTestApp(120, 40, snap)
	detail := model.ProcessDetail{
		State:      model.Incomplete,
		Reason:     "smaps denied",
		ObservedAt: testTime,
		Process:    p,
		PSS:        absent[uint64](model.Denied, "permission denied"),
		PSSSwap:    absent[uint64](model.Unavailable, "unsupported"),
		SmapsSwap:  absent[uint64](model.Stale, "old sample"),
	}
	threads := model.ThreadList{State: model.Denied, Reason: "task stat denied", ObservedAt: testTime}
	pressKey(app, KeyEnter)
	detailUpdate(app, p.ID, detail, threads)
	_, text := renderText(app, 120, 40)
	lower := strings.ToLower(text)
	for _, want := range []string{"waiting", "stale", "restricted", "denied", "unavailable", "incomplete", "smaps denied"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("detail label %q missing:\n%s", want, text)
		}
	}
	pressKey(app, KeyTab)
	_, text = renderText(app, 120, 40)
	lower = strings.ToLower(text)
	if !strings.Contains(lower, "denied") || !strings.Contains(lower, "task stat denied") {
		t.Fatalf("denied threads state not labeled:\n%s", text)
	}
}

func TestThreadListLargeRendersVirtualized(t *testing.T) {
	p := testProc(10, 0, "threaded", "root", 1, 1<<20, 0, "threaded")
	app := newTestApp(120, 40, testSnapshot(p))
	threads := model.ThreadList{State: model.Measured, ObservedAt: testTime}
	for i := 0; i < 5000; i++ {
		threads.Threads = append(threads.Threads, model.Thread{
			TID:   1000 + i,
			Name:  "worker",
			State: model.ProcessSleeping,
			CPU:   waiting[float64]("first sample"),
		})
	}
	pressKey(app, KeyEnter)
	detailUpdate(app, p.ID, model.ProcessDetail{State: model.Measured, ObservedAt: testTime, Process: p}, threads)
	pressKey(app, KeyTab)
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "1000") {
		t.Fatalf("first thread missing:\n%s", text)
	}
	if strings.Contains(text, "5999") {
		t.Fatalf("last thread should be off-screen before scrolling:\n%s", text)
	}
	// Navigation scrolls the virtualized thread list.
	pressKey(app, KeyEnd)
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "5999") {
		t.Fatalf("End did not scroll to last thread:\n%s", text)
	}
	if strings.Contains(text, "1000") {
		t.Fatalf("first thread should be off-screen after scrolling to end:\n%s", text)
	}
	pressKey(app, KeyHome)
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "1000") {
		t.Fatalf("Home did not return to first thread:\n%s", text)
	}
}

func TestExitedSelectedProcessKeepsLastReadingMarkedExited(t *testing.T) {
	p := testProc(10, 1, "worker", "www", 12, 123<<20, 0, "worker")
	app := newTestApp(120, 40, testSnapshot(p))
	if app.SelectedID() != p.ID {
		t.Fatalf("initial selection = %v", app.SelectedID())
	}
	exited := p
	exited.RowState = model.Exited
	exited.Reason = "process exited"
	next := model.ProcessSnapshot{
		State:      model.Measured,
		ObservedAt: testTime,
		BootID:     "boot-test",
		Exited:     []model.Process{exited},
	}
	app.Update(UpdateEvent{Update: collectorUpdateListForTest(app, next, 2)})
	if app.SelectedID() != p.ID {
		t.Fatalf("selection lost after exit: %v", app.SelectedID())
	}
	if ids := app.VisibleIDs(); len(ids) != 1 || ids[0] != p.ID {
		t.Fatalf("exited selected row not visible: %v", ids)
	}
	s, text := renderText(app, 120, 40)
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "exited") {
		t.Fatalf("exited label missing:\n%s", text)
	}
	if !strings.Contains(text, "123") {
		t.Fatalf("last RSS reading missing:\n%s", text)
	}
	// The row remains marked Exited in the cell styles/labels even after another refresh.
	app.Update(UpdateEvent{Update: collectorUpdateListForTest(app, model.ProcessSnapshot{
		State: model.Measured, ObservedAt: testTime, BootID: "boot-test",
		Exited: []model.Process{exited},
	}, 3)})
	_, text = renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(text), "exited") {
		t.Fatalf("exited label disappeared on refresh:\n%s", text)
	}
	_ = s

	// Even when the snapshot omits Exited, a previously selected live row is
	// retained as Exited rather than silently selecting another row.
	app2 := newTestApp(80, 24, testSnapshot(p, testProc(20, 1, "other", "www", 1, 1<<20, 0, "other")))
	app2.Update(UpdateEvent{Update: collectorUpdateListForTest(app2, model.ProcessSnapshot{
		State: model.Measured, ObservedAt: testTime, BootID: "boot-test",
		Processes: []model.Process{testProc(20, 1, "other", "www", 1, 1<<20, 0, "other")},
	}, 2)})
	if app2.SelectedID() != p.ID {
		t.Fatalf("selected exited row lost when Exited slice empty: %v", app2.SelectedID())
	}
	_, text = renderText(app2, 80, 24)
	if !strings.Contains(strings.ToLower(text), "exited") {
		t.Fatalf("fallback exited label missing:\n%s", text)
	}
}

func collectorUpdateListForTest(app *App, snap model.ProcessSnapshot, gen uint64) collector.Update {
	return collector.Update{
		View:       app.Lens(),
		Scope:      collector.ScopeList,
		Generation: gen,
		ObservedAt: snap.ObservedAt,
		Snapshot:   &snap,
	}
}
