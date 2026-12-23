package tui

import (
	"errors"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/gdamore/tcell/v3"
	tcellcolor "github.com/gdamore/tcell/v3/color"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Screen is the narrow tcell screen surface used by Run. It intentionally
// excludes SetTitle, clipboard, and notification methods so untrusted process
// strings cannot reach terminal side channels.
type Screen interface {
	Init() error
	Fini()
	Suspend() error
	Resume() error
	Size() (int, int)
	EventQ() chan tcell.Event
	SetContent(x, y int, primary rune, combining []rune, style tcell.Style)
	Show()
	Sync()
	DisableMouse()
	DisablePaste()
	EnableFocus()
	DisableFocus()
}

// NewScreen constructs a tcell screen with defense-in-depth content
// sanitization enabled and mouse reporting disabled by default.
func NewScreen(opts ...tcell.TerminfoScreenOption) (Screen, error) {
	all := append([]tcell.TerminfoScreenOption{tcell.OptSanitizeContent(true)}, opts...)
	return tcell.NewScreen(all...)
}

// NewScreenFromFiles constructs a tcell screen bound to the given terminal
// files. This allows main and PTY tests to share the same wiring without
// assuming the process's own stdin/stdout are the terminal.
func NewScreenFromFiles(stdin, stdout *os.File, opts ...tcell.TerminfoScreenOption) (Screen, error) {
	if stdin == nil || stdout == nil {
		return nil, errors.New("terminal files are required")
	}
	tty := newFileTty(stdin, stdout)
	all := append([]tcell.TerminfoScreenOption{tcell.OptSanitizeContent(true)}, opts...)
	return tcell.NewTerminfoScreenFromTty(tty, all...)
}

type fileTty struct {
	in  *os.File
	out *os.File
	fd  int

	mu      sync.Mutex
	started bool
	saved   *term.State

	sigMu   sync.Mutex
	sig     chan os.Signal
	resizeQ chan<- bool
}

func newFileTty(in, out *os.File) *fileTty {
	return &fileTty{in: in, out: out, fd: int(in.Fd())}
}

func (t *fileTty) Read(p []byte) (int, error)  { return t.in.Read(p) }
func (t *fileTty) Write(p []byte) (int, error) { return t.out.Write(p) }
func (t *fileTty) Close() error                { return nil }

func (t *fileTty) Start() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started {
		return nil
	}
	if !term.IsTerminal(t.fd) {
		return errors.New("stdin is not a terminal")
	}
	saved, err := term.MakeRaw(t.fd)
	if err != nil {
		return err
	}
	_ = t.in.SetReadDeadline(time.Time{})
	t.saved = saved
	t.started = true
	return nil
}

func (t *fileTty) Stop() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started {
		return nil
	}
	t.started = false
	_ = t.in.SetReadDeadline(time.Now())
	var err error
	if t.saved != nil {
		err = term.Restore(t.fd, t.saved)
	}
	t.NotifyResize(nil)
	return err
}

func (t *fileTty) Drain() error {
	_ = t.in.SetReadDeadline(time.Now())
	return nil
}

func (t *fileTty) NotifyResize(resizeQ chan<- bool) {
	t.sigMu.Lock()
	old := t.sig
	t.sig = nil
	t.resizeQ = resizeQ
	if old != nil {
		signal.Stop(old)
		close(old)
	}
	var sig chan os.Signal
	if resizeQ != nil {
		sig = make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGWINCH)
		t.sig = sig
	}
	t.sigMu.Unlock()
	if sig != nil {
		go func() {
			for range sig {
				select {
				case resizeQ <- true:
				default:
				}
			}
		}()
	}
}

func (t *fileTty) WindowSize() (tcell.WindowSize, error) {
	var ws tcell.WindowSize
	size, err := unix.IoctlGetWinsize(t.fd, unix.TIOCGWINSZ)
	if err != nil {
		return ws, err
	}
	w, h := int(size.Col), int(size.Row)
	if w == 0 {
		w, _ = strconv.Atoi(os.Getenv("COLUMNS"))
	}
	if w == 0 {
		w = 80
	}
	if h == 0 {
		h, _ = strconv.Atoi(os.Getenv("LINES"))
	}
	if h == 0 {
		h = 24
	}
	ws.Width = w
	ws.Height = h
	ws.PixelWidth = int(size.Xpixel)
	ws.PixelHeight = int(size.Ypixel)
	return ws, nil
}

func tcellColor(c Color) tcellcolor.Color {
	if c == ColorDefault {
		return tcell.ColorDefault
	}
	idx := int(c) - 1
	if idx < 0 {
		return tcell.ColorDefault
	}
	return tcellcolor.PaletteColor(idx)
}

func toTcellStyle(st Style) tcell.Style {
	out := tcell.StyleDefault
	if st.Fg != ColorDefault {
		out = out.Foreground(tcellColor(st.Fg))
	}
	if st.Bg != ColorDefault {
		out = out.Background(tcellColor(st.Bg))
	}
	out = out.Bold(st.Bold).Dim(st.Dim).Italic(st.Italic).Reverse(st.Reverse).Underline(st.Underline)
	return out
}

func copySurfaceToScreen(screen Screen, surface *Surface) {
	w, h := surface.Size()
	styleCache := make(map[Style]tcell.Style, 16)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cell := surface.Cell(x, y)
			if cell.Continuation {
				continue
			}
			runes := []rune(cell.Text)
			if len(runes) == 0 {
				runes = []rune{' '}
			}
			st, ok := styleCache[cell.Style]
			if !ok {
				st = toTcellStyle(cell.Style)
				styleCache[cell.Style] = st
			}
			primary := runes[0]
			var combining []rune
			if len(runes) > 1 {
				combining = runes[1:]
			}
			screen.SetContent(x, y, primary, combining, st)
		}
	}
}
