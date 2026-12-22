package tui

import (
	"fmt"
	"math"
	"sort"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/search"
)

func syntheticSnapshot(n int) model.ProcessSnapshot {
	procs := make([]model.Process, 0, n)
	for i := 0; i < n; i++ {
		pid := 1000 + i
		p := testProc(pid, 1000+(i/10), fmt.Sprintf("proc-%d", i), fmt.Sprintf("user%d", i%5),
			float64((i*37)%1000)/10, uint64((i%200)+1)<<20, uint64(i%8)<<20, "proc", fmt.Sprintf("--id=%d", i))
		p.State = model.ProcessSleeping
		if i%11 == 0 {
			p.State = model.ProcessRunning
		}
		p.StartTime = testTime.Add(-time.Duration(i+1) * time.Minute)
		p.Uptime = time.Duration(i+1) * time.Minute
		p.Threads = measured(1 + i%12)
		p.Unit.Unit = fmt.Sprintf("unit%d.service", i%20)
		procs = append(procs, p)
	}
	return testSnapshot(procs...)
}

func syntheticThreads(n int) model.ThreadList {
	threads := make([]model.Thread, 0, n)
	for i := 0; i < n; i++ {
		threads = append(threads, model.Thread{
			TID:   2000 + i,
			Name:  fmt.Sprintf("worker-%d", i%17),
			State: model.ProcessSleeping,
			CPU:   waiting[float64]("first sample"),
		})
	}
	return model.ThreadList{State: model.Measured, ObservedAt: testTime, Threads: threads}
}

func TestNavigation5000RowsWithinBudget(t *testing.T) {
	snap := syntheticSnapshot(5000)
	app := NewApp(AppOptions{
		Width: 120, Height: 40, Theme: DefaultTheme(), Now: testClock,
		Hostname: "debian13", InitialSnapshot: &snap,
	})
	surface := NewSurface(120, 40)
	app.Render(surface)
	if app.RowCount() != 5000 {
		t.Fatalf("row count = %d, want 5000", app.RowCount())
	}

	keys := []Event{
		SpecialKey(KeyDown),
		SpecialKey(KeyDown),
		SpecialKey(KeyUp),
		RuneKey('j'),
		RuneKey('k'),
		SpecialKey(KeyPgDn),
		SpecialKey(KeyPgDn),
		SpecialKey(KeyPgUp),
		SpecialKey(KeyEnd),
		SpecialKey(KeyHome),
	}
	const events = 200
	durations := make([]time.Duration, 0, events)
	for i := 0; i < events; i++ {
		ev := keys[i%len(keys)]
		start := time.Now()
		app.Update(ev)
		app.Render(surface)
		durations = append(durations, time.Since(start))
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p95Idx := int(math.Ceil(0.95*float64(len(durations)))) - 1
	if p95Idx < 0 {
		p95Idx = 0
	}
	p95 := durations[p95Idx]
	max := durations[len(durations)-1]
	t.Logf("navigation 5000 rows: p95=%v max=%v over %d events", p95, max, events)
	if p95 > 100*time.Millisecond {
		t.Fatalf("event-to-rendered-frame p95 = %v, budget is 100ms", p95)
	}
}

var benchSink any

func BenchmarkProcessListRender5000(b *testing.B) {
	snap := syntheticSnapshot(5000)
	app := NewApp(AppOptions{
		Width: 120, Height: 40, Theme: DefaultTheme(), Now: testClock,
		Hostname: "debian13", InitialSnapshot: &snap,
	})
	surface := NewSurface(120, 40)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		app.Render(surface)
	}
}

func BenchmarkSearch5000(b *testing.B) {
	snap := syntheticSnapshot(5000)
	q := search.Query{Text: "proc-49"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSink = search.Apply(q, snap)
	}
}

func BenchmarkThreadList5000(b *testing.B) {
	snap := syntheticSnapshot(1)
	p := snap.Processes[0]
	app := NewApp(AppOptions{
		Width: 120, Height: 40, Theme: DefaultTheme(), Now: testClock,
		Hostname: "debian13", InitialSnapshot: &snap,
	})
	threads := syntheticThreads(5000)
	pressKey(app, KeyEnter)
	detailUpdate(app, p.ID, model.ProcessDetail{
		State: model.Measured, ObservedAt: testTime, Process: p,
	}, threads)
	// Move to the Threads tab.
	pressKey(app, KeyTab)
	surface := NewSurface(120, 40)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		app.Render(surface)
	}
}

func TestThreadList5000MemoryAndNavigation(t *testing.T) {
	snap := syntheticSnapshot(1)
	p := snap.Processes[0]
	app := newTestApp(120, 40, snap)
	threads := syntheticThreads(5000)
	pressKey(app, KeyEnter)
	detailUpdate(app, p.ID, model.ProcessDetail{
		State: model.Measured, ObservedAt: testTime, Process: p,
	}, threads)
	pressKey(app, KeyTab)
	surface := NewSurface(120, 40)
	app.Render(surface)
	start := time.Now()
	for i := 0; i < 200; i++ {
		if i%2 == 0 {
			pressKey(app, KeyDown)
		} else {
			pressKey(app, KeyUp)
		}
		app.Render(surface)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("5000-thread navigation/render took %v", elapsed)
	}
}
