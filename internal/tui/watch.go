package tui

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/systemd"
)

// Deps supplies data sources and environment for the interactive screen loop.
type Deps struct {
	Source   collector.Source
	Network  collector.NetworkSource
	Reader   *procfs.Reader
	Resolver systemd.Resolver
	Clock    collector.Clock
	Interval time.Duration
	// Tick overrides the once-per-second age ticker for deterministic tests.
	Tick     <-chan time.Time
	Now      func() time.Time
	Hostname string
	Theme    *Theme
	Getenv   func(string) string
	// Launcher opens optional approved helper scopes (sudo launcher in main).
	Launcher access.Launcher
	// Actions executes local confirmed lifecycle actions. Nil yields a typed
	// unavailable result rather than pretending success.
	Actions action.Executor
}

// Run initializes screen, runs the interactive event loop until q/Ctrl-C or
// context cancellation, and always restores the terminal.
func Run(ctx context.Context, screen Screen, deps Deps) error {
	if screen == nil {
		return errors.New("nil screen")
	}
	source := deps.Source
	if source == nil && deps.Reader != nil {
		source = newUnitSource(deps.Reader, deps.Resolver)
	}
	if source == nil {
		return errors.New("no process source configured")
	}
	clock := deps.Clock
	if clock == nil {
		clock = collector.SystemClock{}
	}
	if err := screen.Init(); err != nil {
		return err
	}
	defer screen.Fini()
	screen.DisableMouse()
	screen.DisablePaste()
	screen.EnableFocus()

	nowFn := deps.Now
	if nowFn == nil {
		nowFn = clock.Now
	}
	getenv := deps.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	theme := ThemeForEnv(getenv)
	if deps.Theme != nil {
		theme = *deps.Theme
	}
	hostname := deps.Hostname
	if hostname == "" {
		if h, err := os.Hostname(); err == nil {
			hostname = h
		}
	}
	if hostname == "" {
		hostname = "localhost"
	}

	w, h := screen.Size()
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	suspend := func() func() {
		_ = screen.Suspend()
		return func() {
			_ = screen.Resume()
			screen.Sync()
		}
	}
	app := NewApp(AppOptions{
		Width:    w,
		Height:   h,
		Theme:    theme,
		Now:      nowFn,
		Hostname: hostname,
		Launcher: deps.Launcher,
		Suspend:  suspend,
	})
	defer app.Close()
	coord := collector.NewCoordinator(collector.Options{
		Source:   source,
		Network:  deps.Network,
		Clock:    clock,
		Interval: deps.Interval,
	})
	defer coord.Close()

	sessionResults := make(chan SessionResultEvent, 8)
	heartbeatResults := make(chan HeartbeatResultEvent, 8)
	captureEvents := make(chan CaptureStreamEvent, 64)
	actionResults := make(chan ActionResultEvent, 8)
	forwardCapture := func(gen uint64, stream <-chan capture.Event) {
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-stream:
				if !ok {
					select {
					case captureEvents <- CaptureStreamEvent{Generation: gen, Closed: true}:
					case <-ctx.Done():
					}
					return
				}
				select {
				case captureEvents <- CaptureStreamEvent{Generation: gen, Event: ev}:
				case <-ctx.Done():
					return
				}
			}
		}
	}
	surface := NewSurface(w, h)
	renderFrame := func() {
		sw, sh := screen.Size()
		if sw <= 0 || sh <= 0 {
			return
		}
		if sw != w || sh != h {
			w, h = sw, sh
			surface = NewSurface(w, h)
		}
		app.Render(surface)
		copySurfaceToScreen(screen, surface)
		screen.Show()
		app.ClearDirty()
	}

	handleEffects := func(effects []Effect) bool {
		for _, eff := range effects {
			switch e := eff.(type) {
			case QuitEffect:
				return true
			case RefreshEffect:
				coord.Refresh(e.Scope)
			case ViewEffect:
				coord.SetView(e.View)
			case TargetEffect:
				coord.SetTarget(e.ID)
			case PauseEffect:
				coord.SetPaused(e.Paused)
			case SessionRefreshEffect:
				if app.session == nil || app.session.gen != e.Generation || !app.helperValid() {
					continue
				}
				fetch, ok := app.TakeSessionFetch()
				if ok && fetch.Generation == e.Generation {
					go func(f sessionFetch) {
						res := executeSessionFetch(ctx, f)
						select {
						case sessionResults <- res:
						case <-ctx.Done():
						}
					}(fetch)
				}
			case HeartbeatEffect:
				if client, gen, ok := app.takeSessionHeartbeat(e.Generation); ok {
					go func(c *access.Client, g uint64) {
						pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
						defer cancel()
						_, err := c.Ping(pingCtx)
						select {
						case heartbeatResults <- HeartbeatResultEvent{Generation: g, Err: err}:
						case <-ctx.Done():
						}
					}(client, gen)
				}
			case CaptureStartEffect:
				if stream, gen, ok := app.ActivateCaptureStream(); ok {
					go forwardCapture(gen, stream)
				}
			case ActionExecuteEffect:
				req, client, gen, ok := app.TakeActionExecution()
				if !ok || gen != e.Generation {
					continue
				}
				observedAt := nowFn()
				go func(req model.ActionRequest, client *access.Client, gen uint64, observedAt time.Time) {
					res := ActionResultEvent{Generation: gen}
					switch req.Elevation {
					case model.ActionElevationHelper:
						if client == nil {
							res.Result = actionFailureResult(req.Kind, model.Unavailable,
								"helper action client unavailable", observedAt)
						} else {
							result, err := client.ExecuteAction(ctx)
							res.Result, res.Err = result, err
						}
					case model.ActionElevationLocal:
						if deps.Actions == nil {
							res.Result = actionFailureResult(req.Kind, model.Unavailable,
								"action executor unavailable", observedAt)
						} else {
							result, err := deps.Actions.Execute(ctx, req)
							res.Result, res.Err = result, err
						}
					default:
						res.Result = actionFailureResult(req.Kind, model.Unavailable,
							"unsupported action elevation", observedAt)
					}
					select {
					case actionResults <- res:
					case <-ctx.Done():
					}
				}(req, client, gen, observedAt)
			}
		}
		return false
	}
	renderIfDirty := func() {
		if app.Dirty() {
			renderFrame()
		}
	}
	// First frame renders immediately before any scan completes so input is
	// usable and startup latency stays bounded.
	renderFrame()

	ageTicker := deps.Tick
	var realTicker *time.Ticker
	if ageTicker == nil {
		realTicker = time.NewTicker(time.Second)
		defer realTicker.Stop()
		ageTicker = realTicker.C
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-screen.EventQ():
			if !ok {
				return nil
			}
			switch e := ev.(type) {
			case *tcell.EventResize:
				ew, eh := e.Size()
				screen.Sync()
				if ew > 0 && eh > 0 {
					w, h = ew, eh
					surface = NewSurface(w, h)
				}
				app.Update(ResizeEvent{Width: ew, Height: eh, When: nowFn()})
				renderFrame()
			case *tcell.EventFocus:
				app.Update(FocusEvent{Focused: e.Focused, When: nowFn()})
				if e.Focused {
					screen.Sync()
					renderFrame()
				}
			case *tcell.EventError:
				return errors.New("terminal event error")
			default:
				appEv, ok := mapTcellEvent(ev, nowFn())
				if !ok {
					continue
				}
				effects := app.Update(appEv)
				if handleEffects(effects) {
					return nil
				}
				renderIfDirty()
			}
		case upd, ok := <-coord.Updates():
			if !ok {
				return nil
			}
			effects := app.Update(UpdateEvent{Update: upd})
			if handleEffects(effects) {
				return nil
			}
			renderIfDirty()
		case res := <-sessionResults:
			effects := app.Update(res)
			if handleEffects(effects) {
				return nil
			}
			renderIfDirty()
		case res := <-heartbeatResults:
			effects := app.Update(res)
			if handleEffects(effects) {
				return nil
			}
			renderIfDirty()
		case res := <-captureEvents:
			effects := app.Update(res)
			if handleEffects(effects) {
				return nil
			}
			renderIfDirty()
		case res := <-actionResults:
			effects := app.Update(res)
			if handleEffects(effects) {
				return nil
			}
			renderIfDirty()
		case <-ageTicker:
			effects := app.Update(TickEvent{Now: nowFn()})
			if handleEffects(effects) {
				return nil
			}
			renderIfDirty()
		}
	}
}

func mapTcellEvent(ev tcell.Event, now time.Time) (Event, bool) {
	switch e := ev.(type) {
	case *tcell.EventKey:
		if !e.Pressed() {
			return nil, false
		}
		key := e.Key()
		mod := e.Modifiers()
		str := e.Str()
		if key == tcell.KeyCtrlC || (key == tcell.KeyRune && mod&tcell.ModCtrl != 0 && strings.EqualFold(str, "c")) {
			return KeyEvent{Key: KeyCtrlC, When: now}, true
		}
		switch key {
		case tcell.KeyRune:
			if str == "" || mod&tcell.ModCtrl != 0 {
				return nil, false
			}
			runes := []rune(str)
			if len(runes) == 0 {
				return nil, false
			}
			return KeyEvent{Key: KeyRune, Rune: runes[0], When: now}, true
		case tcell.KeyUp:
			return KeyEvent{Key: KeyUp, When: now}, true
		case tcell.KeyDown:
			return KeyEvent{Key: KeyDown, When: now}, true
		case tcell.KeyLeft:
			return KeyEvent{Key: KeyLeft, When: now}, true
		case tcell.KeyRight:
			return KeyEvent{Key: KeyRight, When: now}, true
		case tcell.KeyPgUp:
			return KeyEvent{Key: KeyPgUp, When: now}, true
		case tcell.KeyPgDn:
			return KeyEvent{Key: KeyPgDn, When: now}, true
		case tcell.KeyHome:
			return KeyEvent{Key: KeyHome, When: now}, true
		case tcell.KeyEnd:
			return KeyEvent{Key: KeyEnd, When: now}, true
		case tcell.KeyEnter:
			return KeyEvent{Key: KeyEnter, When: now}, true
		case tcell.KeyEsc:
			return KeyEvent{Key: KeyEsc, When: now}, true
		case tcell.KeyTab:
			if mod&tcell.ModShift != 0 {
				return KeyEvent{Key: KeyBacktab, When: now}, true
			}
			return KeyEvent{Key: KeyTab, When: now}, true
		case tcell.KeyBacktab:
			return KeyEvent{Key: KeyBacktab, When: now}, true
		case tcell.KeyBackspace, tcell.KeyBackspace2:
			return KeyEvent{Key: KeyBackspace, When: now}, true
		case tcell.KeyDelete:
			return KeyEvent{Key: KeyDelete, When: now}, true
		}
	case *tcell.EventResize:
		w, h := e.Size()
		return ResizeEvent{Width: w, Height: h, When: now}, true
	case *tcell.EventFocus:
		return FocusEvent{Focused: e.Focused, When: now}, true
	}
	return nil, false
}
