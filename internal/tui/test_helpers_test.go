package tui

import (
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

var testTime = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func testClock() time.Time { return testTime }

func procID(pid int) model.ProcessID {
	return model.ProcessID{BootID: "boot-test", PID: pid, StartTicks: uint64(1000 + pid)}
}

func measured[T any](v T) model.Reading[T] {
	return model.Reading[T]{Value: v, State: model.Measured, ObservedAt: testTime}
}

func waiting[T any](reason string) model.Reading[T] {
	return model.Reading[T]{State: model.Waiting, Reason: reason, ObservedAt: testTime}
}

func absent[T any](state model.DataState, reason string) model.Reading[T] {
	return model.Reading[T]{State: state, Reason: reason, ObservedAt: testTime}
}

func testProc(pid, ppid int, name, user string, cpu float64, rss, swap uint64, args ...string) model.Process {
	if user == "" {
		user = "root"
	}
	return model.Process{
		ID:        procID(pid),
		PPID:      ppid,
		Name:      name,
		Exe:       measured("/usr/bin/" + name),
		Args:      measured(args),
		User:      user,
		UID:       1000,
		UIDInfo:   measured(uint32(1000)),
		UserInfo:  measured(user),
		State:     model.ProcessSleeping,
		Threads:   measured(1),
		CPU:       measured(cpu),
		RSS:       measured(rss),
		Swap:      measured(swap),
		RowState:  model.Measured,
		StartTime: testTime.Add(-2 * time.Hour),
		Uptime:    2 * time.Hour,
		NSpid:     []int{pid},
		Unit:      model.UnitMembership{State: model.Measured, Unit: "test.service", UnitType: "service", Relationship: model.UnitRelationshipMember, Source: model.UnitSourceCgroup},
	}
}

func testSnapshot(procs ...model.Process) model.ProcessSnapshot {
	if procs == nil {
		procs = []model.Process{}
	}
	return model.ProcessSnapshot{
		State:      model.Measured,
		ObservedAt: testTime.Add(-300 * time.Millisecond),
		BootID:     "boot-test",
		Processes:  procs,
	}
}

func newTestApp(width, height int, snap model.ProcessSnapshot) *App {
	return NewApp(AppOptions{
		Width:           width,
		Height:          height,
		Theme:           DefaultTheme(),
		Now:             testClock,
		Hostname:        "debian13",
		InitialSnapshot: &snap,
	})
}

func listUpdate(app *App, snap model.ProcessSnapshot) []Effect {
	return app.Update(UpdateEvent{Update: collector.Update{
		View:       app.Lens(),
		Scope:      collector.ScopeList,
		Generation: 1,
		ObservedAt: snap.ObservedAt,
		Snapshot:   &snap,
	}})
}

func detailUpdate(app *App, id model.ProcessID, detail model.ProcessDetail, threads model.ThreadList) []Effect {
	return app.Update(UpdateEvent{Update: collector.Update{
		View:       app.Lens(),
		Scope:      collector.ScopeDetail,
		Generation: 2,
		Target:     id,
		ObservedAt: testTime,
		Detail:     &detail,
		Threads:    &threads,
	}})
}

func renderText(app *App, width, height int) (*Surface, string) {
	s := NewSurface(width, height)
	app.Render(s)
	return s, s.Text()
}

func hasEffect[T Effect](effects []Effect) bool {
	for _, e := range effects {
		if _, ok := e.(T); ok {
			return true
		}
	}
	return false
}

func findEffect[T Effect](effects []Effect) (T, bool) {
	for _, e := range effects {
		if v, ok := e.(T); ok {
			return v, true
		}
	}
	var zero T
	return zero, false
}

func keyScript(t *testing.T, app *App, events ...Event) [][]Effect {
	t.Helper()
	var all [][]Effect
	for _, ev := range events {
		all = append(all, app.Update(ev))
	}
	return all
}

func runeEvents(s string) []Event {
	out := make([]Event, 0, len(s))
	for _, r := range s {
		out = append(out, KeyEvent{Key: KeyRune, Rune: r})
	}
	return out
}

func pressKey(app *App, k Key) []Effect { return app.Update(SpecialKey(k)) }
func pressRune(app *App, r rune) []Effect {
	return app.Update(KeyEvent{Key: KeyRune, Rune: r})
}

func visibleIDs(app *App) []model.ProcessID {
	return app.VisibleIDs()
}

func ptrSnapshot(s model.ProcessSnapshot) *model.ProcessSnapshot { return &s }
