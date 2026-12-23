package tui

import (
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

// Key identifies a logical key independent of the terminal adapter.
type Key int

const (
	KeyNone Key = iota
	KeyRune
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyPgUp
	KeyPgDn
	KeyHome
	KeyEnd
	KeyEnter
	KeyEsc
	KeyTab
	KeyBacktab
	KeyBackspace
	KeyDelete
	KeyCtrlC
)

// Event is an input or lifecycle event consumed by App.Update.
type Event interface{ isEvent() }

// KeyEvent is a key press or text entry event.
type KeyEvent struct {
	Key  Key
	Rune rune
	When time.Time
}

func (KeyEvent) isEvent() {}

// RuneKey constructs a printable rune key event.
func RuneKey(r rune) KeyEvent { return KeyEvent{Key: KeyRune, Rune: r} }

// SpecialKey constructs a non-rune key event.
func SpecialKey(k Key) KeyEvent { return KeyEvent{Key: k} }

// ResizeEvent reports a new terminal size in cells.
type ResizeEvent struct {
	Width  int
	Height int
	When   time.Time
}

func (ResizeEvent) isEvent() {}

// FocusEvent reports terminal focus changes.
type FocusEvent struct {
	Focused bool
	When    time.Time
}

func (FocusEvent) isEvent() {}

// TickEvent advances the UI clock so age labels refresh even without a scan.
type TickEvent struct {
	Now time.Time
}

func (TickEvent) isEvent() {}

// UpdateEvent carries a generation-tagged collector update.
type UpdateEvent struct {
	Update collector.Update
}

func (UpdateEvent) isEvent() {}

// Effect is a side effect requested by App.Update. The watch loop executes
// effects; tests can inspect them directly.
type Effect interface{ isEffect() }

// QuitEffect requests clean application exit.
type QuitEffect struct{}

func (QuitEffect) isEffect() {}

// RefreshEffect requests an asynchronous refresh of a collector scope.
type RefreshEffect struct {
	Scope collector.Scope
}

func (RefreshEffect) isEffect() {}

// ViewEffect reports that the active lens changed.
type ViewEffect struct {
	View collector.ViewID
}

func (ViewEffect) isEffect() {}

// TargetEffect reports that the selected process identity changed.
type TargetEffect struct {
	ID model.ProcessID
}

func (TargetEffect) isEffect() {}

// PauseEffect reports pause/resume changes to the watch coordinator.
type PauseEffect struct {
	Paused bool
}

func (PauseEffect) isEffect() {}

// SessionRefreshEffect requests an asynchronous restricted-data refresh for
// the active helper session generation.
type SessionRefreshEffect struct {
	Generation uint64
}

func (SessionRefreshEffect) isEffect() {}

// HeartbeatEffect requests a helper session ping for the generation.
type HeartbeatEffect struct {
	Generation uint64
}

func (HeartbeatEffect) isEffect() {}

// CaptureStartEffect tells the runtime to forward events from the capture
// stream started for this capture generation.
type CaptureStartEffect struct {
	Generation uint64
}

func (CaptureStartEffect) isEffect() {}
