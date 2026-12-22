package procfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

// Root is an injectable procfs root directory, normally "/proc".
type Root string

// DefaultRoot is the host procfs mount point.
const DefaultRoot Root = "/proc"

// Path joins relative procfs path elements beneath the root.
func (r Root) Path(parts ...string) string {
	elements := make([]string, 0, len(parts)+1)
	elements = append(elements, string(r))
	elements = append(elements, parts...)
	return filepath.Join(elements...)
}

// String returns the root directory path.
func (r Root) String() string { return string(r) }

// ReadBootID reads and validates the kernel boot ID beneath this root.
func (r Root) ReadBootID() (string, error) {
	data, err := os.ReadFile(r.Path("sys", "kernel", "random", "boot_id"))
	if err != nil {
		return "", err
	}
	return parseBootID(data)
}

// ReadStartTicks reads just the pinned start ticks of pid beneath this root.
func (r Root) ReadStartTicks(pid int) (uint64, error) {
	if pid <= 0 {
		return 0, errors.New("procfs: invalid pid")
	}
	data, err := os.ReadFile(r.Path(strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, err
	}
	st, err := ParseStat(data)
	if err != nil {
		return 0, err
	}
	if st.PID != pid {
		return 0, errors.New("procfs: stat pid mismatch")
	}
	return st.StartTicks, nil
}

// ReadProcessID reads the pinned identity of pid beneath this root.
func (r Root) ReadProcessID(pid int) (model.ProcessID, error) {
	if pid <= 0 {
		return model.ProcessID{}, errors.New("procfs: invalid pid")
	}
	bootID, err := r.ReadBootID()
	if err != nil {
		return model.ProcessID{}, err
	}
	startTicks, err := r.ReadStartTicks(pid)
	if err != nil {
		return model.ProcessID{}, err
	}
	return model.ProcessID{BootID: bootID, PID: pid, StartTicks: startTicks}, nil
}

// Hooks provides deterministic test seams around filesystem reads and races.
// Production callers leave Hooks zero-valued.
type Hooks struct {
	AfterStatRead    func(pid int)
	BeforeRevalidate func(pid int)
	BeforeThreadRead func(pid, tid int)
	LookupUser       func(uid uint32) (string, error)
	ReadFile         func(path string) ([]byte, error)
	Readlink         func(path string) (string, error)
}

// Options configures a Reader. Zero values select /proc and SystemClock.
type Options struct {
	Root     string
	Clock    Clock
	Hooks    Hooks
	Selected model.ProcessID
}

type cpuBaseline struct {
	ticks uint64
	mono  time.Duration
}

// Reader reads procfs snapshots and details through an injectable root.
type Reader struct {
	root  Root
	clock Clock
	hooks Hooks

	mu           sync.Mutex
	clkTCK       uint64
	baselines    map[model.ProcessID]cpuBaseline
	lastBootID   string
	selected     model.ProcessID
	selectedLast *model.Process
}

// New creates a procfs Reader. An empty Root means /proc, and a nil Clock
// means SystemClock.
func New(opts Options) *Reader {
	root := Root(opts.Root)
	if root == "" {
		root = DefaultRoot
	}
	clock := opts.Clock
	if clock == nil {
		clock = SystemClock{}
	}
	r := &Reader{
		root:      root,
		clock:     clock,
		hooks:     opts.Hooks,
		clkTCK:    100,
		baselines: make(map[model.ProcessID]cpuBaseline),
		selected:  opts.Selected,
	}
	if data, err := r.readFile(r.path("self", "auxv")); err == nil {
		if ticks, err := ReadCLKTCK(bytes.NewReader(data)); err == nil {
			r.clkTCK = ticks
		}
	}
	return r
}

// SetSelected sets the process identity whose last reading is retained in
// ProcessSnapshot.Exited after it ends. It resets any cached reading.
func (r *Reader) SetSelected(id model.ProcessID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.selected == id {
		return
	}
	r.selected = id
	r.selectedLast = nil
}

func (r *Reader) path(parts ...string) string {
	elements := make([]string, 0, len(parts)+1)
	elements = append(elements, string(r.root))
	elements = append(elements, parts...)
	return filepath.Join(elements...)
}

func (r *Reader) pidPath(pid int, parts ...string) string {
	elements := make([]string, 0, len(parts)+2)
	elements = append(elements, strconv.Itoa(pid))
	elements = append(elements, parts...)
	return r.path(elements...)
}

func (r *Reader) readFile(path string) ([]byte, error) {
	if r.hooks.ReadFile != nil {
		return r.hooks.ReadFile(path)
	}
	return os.ReadFile(path)
}

func (r *Reader) readlink(path string) (string, error) {
	if r.hooks.Readlink != nil {
		return r.hooks.Readlink(path)
	}
	return os.Readlink(path)
}

func (r *Reader) readDir(path string) ([]os.DirEntry, error) {
	return os.ReadDir(path)
}

func (r *Reader) clockTick() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clkTCK == 0 {
		return 100
	}
	return r.clkTCK
}

// readBoundedFile reads at most limit bytes from path and reports whether the
// file had additional bytes. It never loads an unbounded procfs file.
func (r *Reader) readBoundedFile(path string, limit int) ([]byte, bool, error) {
	if limit <= 0 {
		return nil, false, errors.New("procfs: invalid read limit")
	}
	if r.hooks.ReadFile != nil {
		data, err := r.hooks.ReadFile(path)
		if err != nil {
			return nil, false, err
		}
		if len(data) > limit {
			return data[:limit], true, nil
		}
		return data, false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	buf := make([]byte, limit+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, false, err
	}
	if n > limit {
		return buf[:limit], true, nil
	}
	return buf[:n], false, nil
}

func parseBootID(data []byte) (string, error) {
	id := strings.TrimSpace(string(data))
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "\x00\r\n\t ") {
		return "", errors.New("procfs: invalid boot id")
	}
	return id, nil
}

func (r *Reader) readBootID() (string, error) {
	data, err := r.readFile(r.path("sys", "kernel", "random", "boot_id"))
	if err != nil {
		return "", err
	}
	return parseBootID(data)
}

func fileErrorState(err error) (model.DataState, string) {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return model.Denied, "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		return model.Incomplete, "missing file"
	default:
		return model.Unavailable, "unavailable"
	}
}

func readFileWithContextError(err error) (model.DataState, string) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return model.Incomplete, "cancelled"
	}
	return fileErrorState(err)
}
