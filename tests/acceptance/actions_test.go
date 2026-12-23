package acceptance

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/systemd"
	"github.com/mmgghh/process-manager/internal/tui"
)

const (
	actionFixtureOperatorUID = uint32(1000)
	actionFixtureOtherUID    = uint32(2000)
	actionFixtureBootID      = "boot-action-acceptance"
	actionFixturePID         = 4242
	actionFixtureStartTicks  = uint64(9001)
	actionFixtureSocket      = "/run/user/1000/docker.sock"
	actionFixtureContainerID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

var actionFixtureNow = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func actionMeasured[T any](v T) model.Reading[T] {
	return model.Reading[T]{Value: v, State: model.Measured, ObservedAt: actionFixtureNow}
}

func actionFixtureProcessID(pid int) model.ProcessID {
	return model.ProcessID{BootID: actionFixtureBootID, PID: pid, StartTicks: actionFixtureStartTicks}
}

func actionFixtureProcess(pid int, uid uint32) model.Process {
	return model.Process{
		ID:        actionFixtureProcessID(pid),
		PPID:      1,
		Name:      "worker",
		Exe:       actionMeasured("/usr/bin/worker"),
		Args:      actionMeasured([]string{"worker", "--serve"}),
		User:      "operator",
		UID:       uid,
		UIDInfo:   actionMeasured(uid),
		UserInfo:  actionMeasured("operator"),
		State:     model.ProcessSleeping,
		RowState:  model.Measured,
		Threads:   actionMeasured(2),
		CPU:       actionMeasured(1.5),
		RSS:       actionMeasured(uint64(8 << 20)),
		Swap:      actionMeasured(uint64(0)),
		StartTime: actionFixtureNow.Add(-time.Hour),
		Uptime:    time.Hour,
		NSpid:     []int{pid},
		Unit: model.UnitMembership{
			State: model.Measured, Unit: "worker.service", UnitType: "service",
			Relationship: model.UnitRelationshipMember, Source: model.UnitSourceCgroup,
		},
	}
}

func actionFixtureSnapshot(procs ...model.Process) model.ProcessSnapshot {
	return model.ProcessSnapshot{
		State:      model.Measured,
		ObservedAt: actionFixtureNow.Add(-time.Second),
		BootID:     actionFixtureBootID,
		Processes:  procs,
	}
}

func actionFixtureApp(t *testing.T, launcher access.Launcher, procs ...model.Process) *tui.App {
	t.Helper()
	snap := actionFixtureSnapshot(procs...)
	return tui.NewApp(tui.AppOptions{
		Width:           140,
		Height:          45,
		Theme:           tui.DefaultTheme(),
		Now:             func() time.Time { return actionFixtureNow },
		Hostname:        "debian13",
		InitialSnapshot: &snap,
		Launcher:        launcher,
		OperatorUID:     actionFixtureOperatorUID,
	})
}

func actionKey(app *tui.App, key tui.Key) []tui.Effect {
	return app.Update(tui.KeyEvent{Key: key, When: actionFixtureNow})
}

func actionRune(app *tui.App, r rune) []tui.Effect {
	return app.Update(tui.KeyEvent{Key: tui.KeyRune, Rune: r, When: actionFixtureNow})
}

func actionType(app *tui.App, s string) {
	for _, r := range s {
		actionRune(app, r)
	}
}

func actionOpenChoose(t *testing.T, app *tui.App) tui.ActionView {
	t.Helper()
	actionRune(app, 'x')
	av := app.Action()
	if !av.Open || av.Phase != tui.ActionChoose {
		t.Fatalf("x did not open action choose modal: %+v", av)
	}
	return av
}

func actionPlanItem(t *testing.T, plan action.Plan, kind model.ActionKind) action.PlanItem {
	t.Helper()
	for _, item := range plan.Items {
		if item.Kind == kind {
			return item
		}
	}
	t.Fatalf("plan missing action %q: %+v", kind, plan)
	return action.PlanItem{}
}

func actionPlanUnavailable(t *testing.T, plan action.Plan, kind model.ActionKind) action.UnavailableAction {
	t.Helper()
	for _, unavailable := range plan.Unavailable {
		if unavailable.Kind == kind {
			return unavailable
		}
	}
	t.Fatalf("plan missing unavailable action %q: %+v", kind, plan)
	return action.UnavailableAction{}
}

func writeActionProcRoot(t *testing.T, pid int, startTicks uint64, uid uint32) procfs.Root {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"sys/kernel/random/boot_id": actionFixtureBootID + "\n",
		fmt.Sprintf("%d/stat", pid): fmt.Sprintf(
			"%d (worker) S 1 %d %d 0 -1 4194304 100 0 0 0 25 5 0 0 20 0 4 0 %d 1000000 120 18446744073709551615\n",
			pid, pid, pid, startTicks),
		fmt.Sprintf("%d/status", pid): fmt.Sprintf("Name:\tworker\nUid:\t%d\t%d\t%d\t%d\n", uid, uid, uid, uid),
	}
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir proc fixture: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write proc fixture: %v", err)
		}
	}
	return procfs.Root(root)
}

type actionFixturePIDFD struct {
	fd      int
	exited  bool
	closed  bool
	signals []unix.Signal
	sendErr error
}

func (f *actionFixturePIDFD) FD() int      { return f.fd }
func (f *actionFixturePIDFD) Exited() bool { return f.exited }
func (f *actionFixturePIDFD) Close() error { f.closed = true; f.fd = -1; return nil }
func (f *actionFixturePIDFD) SendSignal(sig unix.Signal) error {
	if f.closed {
		return errors.New("fixture pidfd closed")
	}
	f.signals = append(f.signals, sig)
	return f.sendErr
}

func newActionFixtureService(t *testing.T, fd *actionFixturePIDFD, observe func(context.Context, procfs.Root, int, string) model.ProcessPresence) *action.Service {
	t.Helper()
	root := writeActionProcRoot(t, actionFixturePID, actionFixtureStartTicks, actionFixtureOperatorUID)
	return action.NewService(action.Options{
		Root:           root,
		Now:            func() time.Time { return actionFixtureNow },
		EUID:           func() uint32 { return actionFixtureOperatorUID },
		ObserveTimeout: 10 * time.Millisecond,
		PollInterval:   time.Millisecond,
		OpenPIDFD: func(pid int) (action.PIDFD, error) {
			if pid != actionFixturePID {
				return nil, fmt.Errorf("unexpected pid %d", pid)
			}
			return fd, nil
		},
		Observe: observe,
		ReadUID: func(procfs.Root, int) (uint32, model.DataState, string) {
			return actionFixtureOperatorUID, model.Measured, ""
		},
	})
}

func actionFixtureTarget(signal model.SignalName) model.ActionRequest {
	return model.ActionRequest{
		Kind:      model.ActionSignalProcess,
		Elevation: model.ActionElevationLocal,
		Process: &model.ProcessTarget{
			Process: model.ProcessID{BootID: actionFixtureBootID, PID: actionFixturePID, StartTicks: actionFixtureStartTicks},
			UID:     actionFixtureOperatorUID,
			Signal:  signal,
		},
	}
}

func actionFixtureContainerTarget() model.ContainerTarget {
	initProc := actionFixtureProcessID(actionFixturePID)
	return model.ContainerTarget{
		EngineSocket: actionFixtureSocket,
		ContainerID:  actionFixtureContainerID,
		StartedAt:    actionFixtureNow.Add(-30 * time.Minute),
		InitProcess:  &initProc,
		CgroupID:     777,
		NetNSInode:   4026532628,
	}
}

// ---------------------------------------------------------------------------
// Gate validation helpers (used by deterministic gate checks and live gates)
// ---------------------------------------------------------------------------

func actionGateRequested(getenv func(string) string, name string) bool {
	if getenv == nil {
		return false
	}
	v := strings.TrimSpace(getenv(name))
	return v != "" && v != "0"
}

type actionLocalPrereqs struct {
	Linux  bool
	Procfs bool
	Pidfd  bool
	// Operator requires an ordinary non-root operator account (no helper/root).
	Operator bool
}

func validateActionLocalGate(getenv func(string) string, p actionLocalPrereqs) (bool, error) {
	if !actionGateRequested(getenv, "PM_TEST_ACTIONS") {
		return false, nil
	}
	if !p.Linux {
		return true, errors.New("PM_TEST_ACTIONS=1 requires Linux")
	}
	if !p.Procfs {
		return true, errors.New("PM_TEST_ACTIONS=1 requires readable host procfs (stat and boot_id)")
	}
	if !p.Pidfd {
		return true, errors.New("PM_TEST_ACTIONS=1 requires pidfd_open/pidfd_send_signal support")
	}
	if !p.Operator {
		return true, errors.New("PM_TEST_ACTIONS=1 requires an ordinary non-root operator account")
	}
	return true, nil
}

func realActionLocalPrereqs() actionLocalPrereqs {
	p := actionLocalPrereqs{
		Linux:    runtime.GOOS == "linux",
		Operator: os.Geteuid() != 0,
	}
	if _, err := os.Stat("/proc/self/stat"); err == nil {
		if data, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil && strings.TrimSpace(string(data)) != "" {
			p.Procfs = true
		}
	}
	if fd, err := unix.PidfdOpen(os.Getpid(), 0); err == nil {
		p.Pidfd = true
		_ = unix.Close(fd)
	}
	return p
}

type actionHelperGateInput struct {
	Operator               bool
	HelperPath             string
	HelperExecutable       bool
	SudoExecutable         bool
	InstalledHelper        bool
	SudoersValid           bool
	HelperMatchesInstalled bool
}

func validateActionHelperGate(getenv func(string) string, in actionHelperGateInput) (bool, string, error) {
	if !actionGateRequested(getenv, "PM_TEST_HELPER_ACTIONS") {
		return false, "", nil
	}
	if !in.Operator {
		return true, "", errors.New("PM_TEST_HELPER_ACTIONS=1 requires an ordinary non-root operator account with sudo")
	}
	helperPath := strings.TrimSpace(in.HelperPath)
	if helperPath == "" {
		return true, "", errors.New("PM_HELPER_PATH is required for PM_TEST_HELPER_ACTIONS=1 (set to built dist/process-manager-helper)")
	}
	if !strings.HasPrefix(helperPath, "/") || strings.ContainsAny(helperPath, "\x00\r\n") {
		return true, "", errors.New("PM_HELPER_PATH must be an absolute path without control characters")
	}
	if !in.HelperExecutable {
		return true, "", errors.New("PM_HELPER_PATH is not an executable regular file")
	}
	if !in.SudoExecutable {
		return true, "", errors.New("PM_TEST_HELPER_ACTIONS=1 requires executable /usr/bin/sudo")
	}
	if !in.InstalledHelper {
		return true, "", errors.New("PM_TEST_HELPER_ACTIONS=1 requires installed executable /usr/libexec/process-manager/helper")
	}
	if !in.HelperMatchesInstalled {
		return true, "", errors.New("PM_HELPER_PATH does not match installed /usr/libexec/process-manager/helper")
	}
	if !in.SudoersValid {
		return true, "", errors.New("PM_TEST_HELPER_ACTIONS=1 requires /etc/sudoers.d/process-manager mode 440 root:root")
	}
	return true, helperPath, nil
}

func actionFileSHA256(path string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

func actionHelperArtifactsMatch(installedPath, builtPath string) bool {
	installedSum, err := actionFileSHA256(installedPath)
	if err != nil {
		return false
	}
	builtSum, err := actionFileSHA256(builtPath)
	if err != nil {
		return false
	}
	return installedSum == builtSum
}

func realActionHelperGateInput() actionHelperGateInput {
	in := actionHelperGateInput{
		Operator:   os.Geteuid() != 0,
		HelperPath: strings.TrimSpace(os.Getenv("PM_HELPER_PATH")),
	}
	if in.HelperPath != "" {
		if info, err := os.Stat(in.HelperPath); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			in.HelperExecutable = true
		}
	}
	if info, err := os.Stat("/usr/bin/sudo"); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
		in.SudoExecutable = true
	}
	if info, err := os.Stat(acceptanceHelperPath); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
		in.InstalledHelper = true
	}
	if info, err := os.Stat("/etc/sudoers.d/process-manager"); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0o440 {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid == 0 && st.Gid == 0 {
			in.SudoersValid = true
		}
	}
	if in.HelperExecutable && in.InstalledHelper {
		in.HelperMatchesInstalled = actionHelperArtifactsMatch(acceptanceHelperPath, in.HelperPath)
	}
	return in
}

func validateActionDockerGate(getenv func(string) string) (bool, string, model.DockerMode, error) {
	if getenv == nil {
		return false, "", "", nil
	}
	modeRaw := strings.TrimSpace(getenv("PM_TEST_DOCKER_MODE"))
	hostRaw := strings.TrimSpace(getenv("PM_TEST_DOCKER_HOST"))
	if modeRaw == "" && hostRaw == "" {
		return false, "", "", nil
	}
	if modeRaw == "" {
		return true, "", "", errors.New("PM_TEST_DOCKER_MODE is required when the live Docker gate is requested")
	}
	if hostRaw == "" {
		return true, "", "", errors.New("PM_TEST_DOCKER_HOST is required when PM_TEST_DOCKER_MODE is set")
	}
	var mode model.DockerMode
	switch strings.ToLower(modeRaw) {
	case "rootless":
		mode = model.DockerModeRootless
	case "standard":
		mode = model.DockerModeSystem
	default:
		return true, "", "", fmt.Errorf("PM_TEST_DOCKER_MODE=%q is invalid (want rootless or standard)", modeRaw)
	}
	path := hostRaw
	if strings.HasPrefix(path, "unix://") {
		path = strings.TrimPrefix(path, "unix://")
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\x00\r\n") {
		return true, "", "", fmt.Errorf("PM_TEST_DOCKER_HOST=%q must be an absolute Unix socket path or unix:///path", hostRaw)
	}
	info, err := os.Stat(path)
	if err != nil {
		return true, "", "", fmt.Errorf("Docker socket %s unavailable: %v", path, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return true, "", "", fmt.Errorf("Docker host %s is not a Unix socket", path)
	}
	return true, path, mode, nil
}

// ---------------------------------------------------------------------------
// Deterministic action fixtures
// ---------------------------------------------------------------------------

func TestActionUnprivilegedStandardContainerHelperPlanFixture(t *testing.T) {
	proc := actionFixtureProcess(140, actionFixtureOperatorUID)
	container := model.Container{
		ID: actionFixtureContainerID, Name: "web", State: "running", DataState: model.Measured,
		StartedAt: actionFixtureNow, HostPID: proc.ID.PID, CgroupID: 0, NetNSInode: 0,
	}
	initProc := proc.ID
	target := model.ContainerTarget{
		EngineSocket: actionFixtureSocket,
		ContainerID:  actionFixtureContainerID,
		StartedAt:    actionFixtureNow,
		InitProcess:  &initProc,
	}
	if err := target.Validate(); err != nil {
		t.Fatalf("partial container target invalid: %v", err)
	}
	systemPlan := action.BuildPlan(action.PlanInput{
		OperatorUID: actionFixtureOperatorUID, Process: &proc, Container: &container,
		ContainerTarget: &target, EngineSocket: actionFixtureSocket, DockerMode: model.DockerModeSystem,
	})
	if item := actionPlanItem(t, systemPlan, model.ActionRestartContainer); item.Elevation != model.ActionElevationHelper {
		t.Fatalf("standard partial container elevation = %q, want helper", item.Elevation)
	}
	if unavailable := actionPlanUnavailable(t, systemPlan, model.ActionRestartUnmanaged); unavailable.Reason != "container main process" {
		t.Fatalf("container main process without Process.ContainerID unmanaged unavailable = %+v", unavailable)
	}
	rootlessPlan := action.BuildPlan(action.PlanInput{
		OperatorUID: actionFixtureOperatorUID, Process: &proc, Container: &container,
		ContainerTarget: &target, EngineSocket: actionFixtureSocket, DockerMode: model.DockerModeRootless,
	})
	if unavailable := actionPlanUnavailable(t, rootlessPlan, model.ActionRestartContainer); unavailable.Reason != "complete container target required" {
		t.Fatalf("rootless partial container unavailable = %+v, want complete container target required", unavailable)
	}
}

func TestActionDefaultPlanAndConfirmationFixtures(t *testing.T) {
	t.Run("local and helper elevation", func(t *testing.T) {
		localProc := actionFixtureProcess(101, actionFixtureOperatorUID)
		localPlan := action.BuildPlan(action.PlanInput{OperatorUID: actionFixtureOperatorUID, Process: &localProc})
		if signalItem := actionPlanItem(t, localPlan, model.ActionSignalProcess); signalItem.Elevation != model.ActionElevationLocal {
			t.Fatalf("local signal elevation = %q, want local", signalItem.Elevation)
		}
		if item := actionPlanItem(t, localPlan, model.ActionRestartUnmanaged); item.Elevation != model.ActionElevationLocal {
			t.Fatalf("local unmanaged elevation = %q, want local", item.Elevation)
		}

		otherProc := actionFixtureProcess(102, actionFixtureOtherUID)
		otherPlan := action.BuildPlan(action.PlanInput{OperatorUID: actionFixtureOperatorUID, Process: &otherProc})
		if item := actionPlanItem(t, otherPlan, model.ActionSignalProcess); item.Elevation != model.ActionElevationHelper {
			t.Fatalf("other-uid signal elevation = %q, want helper", item.Elevation)
		}
		if unavailable := actionPlanUnavailable(t, otherPlan, model.ActionRestartUnmanaged); unavailable.Reason != "operator-owned process required" {
			t.Fatalf("other-uid unmanaged unavailable = %+v", unavailable)
		}

		for _, tc := range []struct {
			name      string
			manager   model.UnitManager
			elevation model.ActionElevation
		}{
			{"user service local", model.UnitManagerUser, model.ActionElevationLocal},
			{"system service helper", model.UnitManagerSystem, model.ActionElevationHelper},
		} {
			proc := actionFixtureProcess(103, actionFixtureOperatorUID)
			proc.Unit = model.UnitMembership{
				State: model.Measured, Unit: "worker.service", UnitType: "service",
				Relationship: model.UnitRelationshipOwner, MainPID: proc.ID.PID,
				Source: model.UnitSourceSystemd, Manager: tc.manager,
			}
			plan := action.BuildPlan(action.PlanInput{OperatorUID: actionFixtureOperatorUID, Process: &proc})
			if item := actionPlanItem(t, plan, model.ActionRestartUnit); item.Elevation != tc.elevation {
				t.Fatalf("%s elevation = %q, want %q", tc.name, item.Elevation, tc.elevation)
			}
		}

		target := actionFixtureContainerTarget()
		container := model.Container{
			ID: actionFixtureContainerID, Name: "web", State: "running", DataState: model.Measured,
			StartedAt: target.StartedAt, HostPID: actionFixturePID, CgroupID: target.CgroupID, NetNSInode: target.NetNSInode,
		}
		for _, tc := range []struct {
			mode      model.DockerMode
			elevation model.ActionElevation
		}{
			{model.DockerModeRootless, model.ActionElevationLocal},
			{model.DockerModeSystem, model.ActionElevationHelper},
		} {
			plan := action.BuildPlan(action.PlanInput{
				OperatorUID:     actionFixtureOperatorUID,
				Container:       &container,
				ContainerTarget: &target,
				EngineSocket:    target.EngineSocket,
				DockerMode:      tc.mode,
			})
			if item := actionPlanItem(t, plan, model.ActionRestartContainer); item.Elevation != tc.elevation {
				t.Fatalf("docker mode %s elevation = %q, want %q", tc.mode, item.Elevation, tc.elevation)
			}
		}
	})

	t.Run("SIGKILL requires second confirmation", func(t *testing.T) {
		proc := actionFixtureProcess(110, actionFixtureOperatorUID)
		app := actionFixtureApp(t, nil, proc)
		actionOpenChoose(t, app)
		// Multiple actions are offered (signal + unmanaged), so digits select
		// actions; cycle the signal to KILL (allowlisted order TERM,HUP,INT,KILL).
		actionKey(app, tui.KeyRight)
		actionKey(app, tui.KeyRight)
		actionKey(app, tui.KeyRight)
		actionKey(app, tui.KeyEnter)
		av := app.Action()
		if av.Phase != tui.ActionConfirm || av.Request.Process == nil || av.Request.Process.Signal != model.SignalKILL {
			t.Fatalf("confirm state = %+v, want SIGKILL confirmation", av)
		}
		effects := actionKey(app, tui.KeyEnter)
		if hasTUIEffect[tui.ActionExecuteEffect](effects) {
			t.Fatalf("first SIGKILL confirmation emitted execute effect: %#v", effects)
		}
		if av = app.Action(); av.Phase != tui.ActionKillConfirm {
			t.Fatalf("phase after first SIGKILL confirm = %v, want ActionKillConfirm", av.Phase)
		}
		if _, _, _, ok := app.TakeActionExecution(); ok {
			t.Fatal("first SIGKILL confirmation made execution pending")
		}
		actionKey(app, tui.KeyEsc)
		if app.Action().Open {
			t.Fatal("Esc did not cancel SIGKILL confirmation")
		}

		actionOpenChoose(t, app)
		actionKey(app, tui.KeyRight)
		actionKey(app, tui.KeyRight)
		actionKey(app, tui.KeyRight)
		actionKey(app, tui.KeyEnter)
		actionKey(app, tui.KeyEnter)
		if av = app.Action(); av.Phase != tui.ActionKillConfirm {
			t.Fatalf("phase after first SIGKILL confirmation (reopen) = %v, want ActionKillConfirm", av.Phase)
		}
		effects = actionKey(app, tui.KeyEnter)
		if !hasTUIEffect[tui.ActionExecuteEffect](effects) {
			t.Fatalf("second SIGKILL confirmation did not emit execute effect: %#v", effects)
		}
		req, _, gen, ok := app.TakeActionExecution()
		if !ok || gen == 0 || req.Process == nil || req.Process.Signal != model.SignalKILL {
			t.Fatalf("pending SIGKILL execution = %+v gen=%d ok=%v", req, gen, ok)
		}

		// TERM still confirms in one step.
		termProc := actionFixtureProcess(111, actionFixtureOperatorUID)
		termApp := actionFixtureApp(t, nil, termProc)
		actionOpenChoose(t, termApp)
		actionKey(termApp, tui.KeyEnter)
		effects = actionKey(termApp, tui.KeyEnter)
		if !hasTUIEffect[tui.ActionExecuteEffect](effects) {
			t.Fatalf("TERM confirmation did not emit execute effect: %#v", effects)
		}
		termReq, _, _, ok := termApp.TakeActionExecution()
		if !ok || termReq.Process == nil || termReq.Process.Signal != model.SignalTERM {
			t.Fatalf("pending TERM execution = %+v ok=%v", termReq, ok)
		}
	})

	t.Run("unmanaged no-shell fixture", func(t *testing.T) {
		proc := actionFixtureProcess(120, actionFixtureOperatorUID)
		app := actionFixtureApp(t, nil, proc)
		actionOpenChoose(t, app)
		actionRune(app, '2') // select Restart unmanaged command
		actionKey(app, tui.KeyEnter)
		av := app.Action()
		if av.Phase != tui.ActionConfigUnmanaged {
			t.Fatalf("phase = %v, want ActionConfigUnmanaged", av.Phase)
		}
		if av.UnmanagedExecutable != "/usr/bin/worker" || av.UnmanagedDir != "/" {
			t.Fatalf("unmanaged defaults = exe %q dir %q", av.UnmanagedExecutable, av.UnmanagedDir)
		}
		actionKey(app, tui.KeyTab) // working directory
		actionKey(app, tui.KeyTab) // arguments
		actionType(app, "--flag ';'")
		actionKey(app, tui.KeyEnter)
		av = app.Action()
		if av.Phase != tui.ActionConfirm || av.Request.Unmanaged == nil {
			t.Fatalf("unmanaged confirm state = %+v", av)
		}
		if got := av.Request.Unmanaged.Args; len(got) != 2 || got[0] != "--flag" || got[1] != ";" {
			t.Fatalf("parsed unmanaged args = %#v, want [--flag ;]", got)
		}
		effects := actionKey(app, tui.KeyEnter)
		if !hasTUIEffect[tui.ActionExecuteEffect](effects) {
			t.Fatalf("unmanaged confirm did not emit execute effect: %#v", effects)
		}
		req, _, _, ok := app.TakeActionExecution()
		if !ok || req.Kind != model.ActionRestartUnmanaged || req.Elevation != model.ActionElevationLocal ||
			req.Unmanaged == nil || len(req.Unmanaged.Args) != 2 || req.Unmanaged.Args[1] != ";" {
			t.Fatalf("pending unmanaged execution = %+v ok=%v", req, ok)
		}

		badProc := actionFixtureProcess(121, actionFixtureOperatorUID)
		badApp := actionFixtureApp(t, nil, badProc)
		actionOpenChoose(t, badApp)
		actionRune(badApp, '2')
		actionKey(badApp, tui.KeyEnter)
		actionKey(badApp, tui.KeyTab)
		actionKey(badApp, tui.KeyTab)
		actionType(badApp, "a ; b")
		effects = actionKey(badApp, tui.KeyEnter)
		if hasTUIEffect[tui.ActionExecuteEffect](effects) {
			t.Fatalf("unquoted shell metacharacters emitted execute effect: %#v", effects)
		}
		av = badApp.Action()
		if av.Phase != tui.ActionConfigUnmanaged || !strings.Contains(strings.ToLower(av.Error), "unsupported shell syntax") {
			t.Fatalf("unquoted shell syntax state = phase %v error %q", av.Phase, av.Error)
		}

		if _, err := action.ParseCommandArgs("a ; b"); err == nil || !strings.Contains(err.Error(), "unsupported shell syntax") {
			t.Fatalf("ParseCommandArgs unquoted shell syntax err = %v", err)
		}
		args, err := action.ParseCommandArgs("'a ; b' \"c|d\" e\\;f")
		if err != nil {
			t.Fatalf("ParseCommandArgs quoted literal: %v", err)
		}
		wantArgs := []string{"a ; b", "c|d", "e;f"}
		if len(args) != len(wantArgs) {
			t.Fatalf("quoted args = %#v, want %#v", args, wantArgs)
		}
		for i := range wantArgs {
			if args[i] != wantArgs[i] {
				t.Fatalf("quoted args = %#v, want %#v", args, wantArgs)
			}
		}
	})

	t.Run("failure labels without root", func(t *testing.T) {
		otherProc := actionFixtureProcess(130, actionFixtureOtherUID)
		app := actionFixtureApp(t, nil, otherProc)
		av := actionOpenChoose(t, app)
		if item := actionPlanItem(t, av.Plan, model.ActionSignalProcess); item.Elevation != model.ActionElevationHelper {
			t.Fatalf("other-uid plan signal elevation = %q, want helper", item.Elevation)
		}
		text := strings.ToLower(renderTUI(app, 140, 45))
		if !strings.Contains(text, "helper unavailable") || !strings.Contains(text, "no elevated mutation can run") {
			t.Fatalf("missing helper-unavailable modal warning:\n%s", text)
		}
		actionKey(app, tui.KeyEnter)
		effects := actionKey(app, tui.KeyEnter)
		if hasTUIEffect[tui.ActionExecuteEffect](effects) {
			t.Fatalf("helper action without launcher emitted execute effect: %#v", effects)
		}
		av = app.Action()
		if av.Phase != tui.ActionFailed || !strings.Contains(av.Error, "Helper unavailable") {
			t.Fatalf("helper unavailable state = phase %v error %q", av.Phase, av.Error)
		}
		text = strings.ToLower(renderTUI(app, 140, 45))
		if !strings.Contains(text, "action failed") || !strings.Contains(text, "helper unavailable") {
			t.Fatalf("render missing helper unavailable failure labels:\n%s", text)
		}

		root := writeActionProcRoot(t, actionFixturePID, actionFixtureStartTicks, actionFixtureOperatorUID)
		openCalls := 0
		svc := action.NewService(action.Options{
			Root:           root,
			Now:            func() time.Time { return actionFixtureNow },
			EUID:           func() uint32 { return actionFixtureOperatorUID },
			ObserveTimeout: 10 * time.Millisecond,
			PollInterval:   time.Millisecond,
			OpenPIDFD: func(int) (action.PIDFD, error) {
				openCalls++
				return &actionFixturePIDFD{fd: 33}, nil
			},
			Observe: func(context.Context, procfs.Root, int, string) model.ProcessPresence {
				return model.ProcessPresence{State: model.Measured, ObservedAt: actionFixtureNow}
			},
			ReadUID: func(procfs.Root, int) (uint32, model.DataState, string) {
				return actionFixtureOperatorUID, model.Measured, ""
			},
		})

		helperReq := actionFixtureTarget(model.SignalTERM)
		helperReq.Elevation = model.ActionElevationHelper
		res, err := svc.Execute(context.Background(), helperReq)
		if err != nil {
			t.Fatalf("helper elevation fixture Execute: %v", err)
		}
		if err := res.Validate(); err != nil {
			t.Fatalf("invalid helper elevation fixture result: %v", err)
		}
		if res.State != model.Denied || res.Reason != "helper elevation required" || res.Accepted {
			t.Fatalf("helper elevation fixture result = %+v", res)
		}

		uidReq := actionFixtureTarget(model.SignalTERM)
		uidReq.Process.UID = actionFixtureOtherUID
		res, err = svc.Execute(context.Background(), uidReq)
		if err != nil {
			t.Fatalf("uid mismatch fixture Execute: %v", err)
		}
		if res.State != model.Denied || res.Reason != "uid mismatch" || res.Accepted {
			t.Fatalf("uid mismatch fixture result = %+v", res)
		}
		if openCalls != 0 {
			t.Fatalf("denied local fixtures opened pidfd %d times, want 0", openCalls)
		}

		unmanagedTarget := model.UnmanagedTarget{
			Original:   model.ProcessID{BootID: actionFixtureBootID, PID: actionFixturePID, StartTicks: actionFixtureStartTicks},
			UID:        actionFixtureOperatorUID,
			Executable: "/bin/true",
			Dir:        "/",
		}
		unmanagedHelper := model.ActionRequest{
			Kind:      model.ActionRestartUnmanaged,
			Elevation: model.ActionElevationHelper,
			Unmanaged: &unmanagedTarget,
		}
		res, err = svc.Execute(context.Background(), unmanagedHelper)
		if err != nil {
			t.Fatalf("unmanaged helper fixture Execute: %v", err)
		}
		if res.State != model.Denied || res.Reason != "helper elevation required" || res.Accepted {
			t.Fatalf("unmanaged helper fixture result = %+v", res)
		}
		if openCalls != 0 {
			t.Fatalf("unmanaged helper fixture opened pidfd %d times, want 0", openCalls)
		}

		// Render the typed denied result label without root.
		localProc := actionFixtureProcess(131, actionFixtureOperatorUID)
		resultApp := actionFixtureApp(t, nil, localProc)
		actionOpenChoose(t, resultApp)
		actionKey(resultApp, tui.KeyEnter)
		actionKey(resultApp, tui.KeyEnter)
		_, _, gen, ok := resultApp.TakeActionExecution()
		if !ok {
			t.Fatal("result fixture did not produce pending execution")
		}
		resultApp.Update(tui.ActionResultEvent{Generation: gen, Result: res})
		text = strings.ToLower(renderTUI(resultApp, 140, 45))
		if !strings.Contains(text, "typed failure") || !strings.Contains(text, "denied") {
			t.Fatalf("typed denied result not rendered:\n%s", text)
		}
	})
}

func TestActionFixtureReportsExitedSuccessorAndNotObserved(t *testing.T) {
	originalID := model.ProcessID{BootID: actionFixtureBootID, PID: actionFixturePID, StartTicks: actionFixtureStartTicks}
	successorID := model.ProcessID{BootID: actionFixtureBootID, PID: actionFixturePID + 1, StartTicks: actionFixtureStartTicks + 1}
	now := actionFixtureNow

	cases := []struct {
		name           string
		fdExited       bool
		observe        func(context.Context, procfs.Root, int, string) model.ProcessPresence
		wantState      model.DataState
		wantReason     string
		wantPresence   model.DataState
		wantPresent    *model.ProcessID
		wantLabels     []string
		wantAccepted   bool
		wantSent       bool
		wantPresencePt *model.ProcessID
	}{
		{
			name:     "exited original",
			fdExited: true,
			observe: func(context.Context, procfs.Root, int, string) model.ProcessPresence {
				t.Fatal("observe called for exited pidfd")
				return model.ProcessPresence{}
			},
			wantState:    model.Exited,
			wantReason:   "process exited",
			wantPresence: model.Exited,
			wantLabels:   []string{"typed failure", "exited", "process exited"},
		},
		{
			name:     "confirmed absent without successor",
			fdExited: false,
			observe: func(context.Context, procfs.Root, int, string) model.ProcessPresence {
				return model.ProcessPresence{State: model.Measured, ObservedAt: now}
			},
			wantState:    model.Measured,
			wantReason:   "",
			wantPresence: model.Measured,
			wantLabels:   []string{"accepted: yes", "exited (confirmed absent)"},
			wantAccepted: true,
			wantSent:     true,
		},
		{
			name:     "successor observed",
			fdExited: false,
			observe: func(context.Context, procfs.Root, int, string) model.ProcessPresence {
				return model.ProcessPresence{State: model.Measured, ObservedAt: now, Present: &successorID}
			},
			wantState:      model.Measured,
			wantReason:     "successor observed",
			wantPresence:   model.Measured,
			wantLabels:     []string{"accepted: yes", "successor observed"},
			wantAccepted:   true,
			wantSent:       true,
			wantPresencePt: &successorID,
		},
		{
			name:     "still present not observed",
			fdExited: false,
			observe: func(context.Context, procfs.Root, int, string) model.ProcessPresence {
				return model.ProcessPresence{State: model.Measured, ObservedAt: now, Present: &originalID}
			},
			wantState:      model.Measured,
			wantReason:     "still present at deadline",
			wantPresence:   model.Measured,
			wantLabels:     []string{"still present", "successor not observed", "still present at deadline"},
			wantAccepted:   true,
			wantSent:       true,
			wantPresencePt: &originalID,
		},
		{
			name:     "presence not observed",
			fdExited: false,
			observe: func(context.Context, procfs.Root, int, string) model.ProcessPresence {
				return model.ProcessPresence{State: model.Incomplete, Reason: "not observed", ObservedAt: now}
			},
			wantState:    model.Incomplete,
			wantReason:   "not observed",
			wantPresence: model.Incomplete,
			wantLabels:   []string{"incomplete", "not observed"},
			wantAccepted: true,
			wantSent:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fd := &actionFixturePIDFD{fd: 41, exited: tc.fdExited}
			svc := newActionFixtureService(t, fd, tc.observe)
			result, err := svc.Execute(context.Background(), actionFixtureTarget(model.SignalTERM))
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if err := result.Validate(); err != nil {
				t.Fatalf("result invalid: %v", err)
			}
			if result.Kind != model.ActionSignalProcess {
				t.Fatalf("result kind = %q", result.Kind)
			}
			if result.State != tc.wantState || result.Reason != tc.wantReason {
				t.Fatalf("result state/reason = %v/%q, want %v/%q", result.State, result.Reason, tc.wantState, tc.wantReason)
			}
			if result.Accepted != tc.wantAccepted || result.Sent != tc.wantSent {
				t.Fatalf("result accepted/sent = %v/%v, want %v/%v", result.Accepted, result.Sent, tc.wantAccepted, tc.wantSent)
			}
			if result.Presence.State != tc.wantPresence {
				t.Fatalf("presence state = %v, want %v", result.Presence.State, tc.wantPresence)
			}
			if tc.wantPresencePt == nil {
				if result.Presence.Present != nil {
					t.Fatalf("presence Present = %+v, want nil", result.Presence.Present)
				}
			} else if result.Presence.Present == nil || !result.Presence.Present.Equal(*tc.wantPresencePt) {
				t.Fatalf("presence Present = %+v, want %+v", result.Presence.Present, *tc.wantPresencePt)
			}
			if !fd.closed {
				t.Fatal("action service did not close pidfd after execution")
			}

			proc := actionFixtureProcess(actionFixturePID, actionFixtureOperatorUID)
			app := actionFixtureApp(t, nil, proc)
			actionOpenChoose(t, app)
			actionKey(app, tui.KeyEnter)
			effects := actionKey(app, tui.KeyEnter)
			if !hasTUIEffect[tui.ActionExecuteEffect](effects) {
				t.Fatalf("confirm did not emit execute effect: %#v", effects)
			}
			_, _, gen, ok := app.TakeActionExecution()
			if !ok {
				t.Fatal("pending execution missing")
			}
			resultApp := app
			resultApp.Update(tui.ActionResultEvent{Generation: gen, Result: result})
			if av := resultApp.Action(); av.Phase != tui.ActionResult {
				t.Fatalf("result phase = %v, want ActionResult (%+v)", av.Phase, av)
			}
			text := strings.ToLower(renderTUI(resultApp, 140, 45))
			for _, label := range tc.wantLabels {
				if !strings.Contains(text, strings.ToLower(label)) {
					t.Fatalf("rendered result missing %q:\n%s", label, text)
				}
			}
		})
	}
}

func TestActionHelperProtocolFixtureRequiresOneShotScope(t *testing.T) {
	ctx := context.Background()
	launcher := access.NewFakeLauncher(access.FakeAllow)

	actionReq := actionFixtureTarget(model.SignalTERM)
	actionReq.Elevation = model.ActionElevationHelper
	actionClient, err := launcher.Open(ctx, access.ScopeRequest{Kind: access.ScopeAction, Action: &actionReq}, nil)
	if err != nil {
		t.Fatalf("open action scope fixture: %v", err)
	}
	t.Cleanup(func() { _ = actionClient.Close() })
	grant, ok := actionClient.Grant()
	if !ok || grant.Kind != access.ScopeAction {
		t.Fatalf("action grant = %+v ok=%v", grant, ok)
	}
	wantOps := []access.Operation{access.OperationActionExecute, access.OperationPing, access.OperationClose}
	if len(grant.Operations) != len(wantOps) {
		t.Fatalf("action grant operations = %v, want %v", grant.Operations, wantOps)
	}
	for i := range wantOps {
		if grant.Operations[i] != wantOps[i] {
			t.Fatalf("action grant operations = %v, want %v", grant.Operations, wantOps)
		}
	}
	if ping, err := actionClient.Ping(ctx); err != nil || ping.Version != access.ProtocolVersion || access.ProtocolVersion != 2 {
		t.Fatalf("action scope ping = %+v err=%v, want protocol v2", ping, err)
	}
	if _, err := actionClient.Detail(ctx); access.ErrorCode(err) != access.CodeOutOfScope {
		t.Fatalf("detail on action scope err = %v, want out_of_scope", err)
	}
	if _, err := actionClient.Threads(ctx); access.ErrorCode(err) != access.CodeOutOfScope {
		t.Fatalf("threads on action scope err = %v, want out_of_scope", err)
	}
	result, err := actionClient.ExecuteAction(ctx)
	if err != nil {
		t.Fatalf("action.execute fixture: %v", err)
	}
	if err := result.Validate(); err != nil || result.Kind != model.ActionSignalProcess || !result.Accepted || !result.Sent {
		t.Fatalf("action.execute fixture result = %+v err=%v", result, err)
	}
	if _, err := actionClient.ExecuteAction(ctx); access.ErrorCode(err) != access.CodeSessionClosed {
		t.Fatalf("second action.execute err = %v, want session_closed", err)
	}

	pid := actionFixtureProcessID(actionFixturePID)
	readClient, err := launcher.Open(ctx, access.ScopeRequest{Kind: access.ScopeProcess, Process: &pid}, nil)
	if err != nil {
		t.Fatalf("open process scope fixture: %v", err)
	}
	t.Cleanup(func() { _ = readClient.Close() })
	readGrant, ok := readClient.Grant()
	if !ok || readGrant.Kind != access.ScopeProcess || readGrant.Allows(access.MethodActionExecute) {
		t.Fatalf("process grant = %+v ok=%v", readGrant, ok)
	}
	if _, err := readClient.ExecuteAction(ctx); access.ErrorCode(err) != access.CodeOutOfScope {
		t.Fatalf("action.execute on process scope err = %v, want out_of_scope", err)
	}
	if detail, err := readClient.Detail(ctx); err != nil || detail.State != model.Measured {
		t.Fatalf("process detail after rejected action.execute = %+v err=%v", detail, err)
	}

	localReq := actionFixtureTarget(model.SignalTERM)
	if _, err := launcher.Open(ctx, access.ScopeRequest{Kind: access.ScopeAction, Action: &localReq}, nil); access.ErrorCode(err) != access.CodeInvalidParams {
		t.Fatalf("local-elevation action scope err = %v, want invalid_params", err)
	}
	unmanagedTarget := model.UnmanagedTarget{
		Original:   pid,
		UID:        actionFixtureOperatorUID,
		Executable: "/bin/true",
		Dir:        "/",
	}
	unmanagedHelper := model.ActionRequest{
		Kind:      model.ActionRestartUnmanaged,
		Elevation: model.ActionElevationHelper,
		Unmanaged: &unmanagedTarget,
	}
	if _, err := launcher.Open(ctx, access.ScopeRequest{Kind: access.ScopeAction, Action: &unmanagedHelper}, nil); access.ErrorCode(err) != access.CodeInvalidParams {
		t.Fatalf("unmanaged helper action scope err = %v, want invalid_params", err)
	}
}

func TestActionLiveLocalGateRequiresEnvironment(t *testing.T) {
	envOff := func(string) string { return "" }
	if requested, err := validateActionLocalGate(envOff, actionLocalPrereqs{}); requested || err != nil {
		t.Fatalf("unset local gate = requested %v err %v, want fixture-only false/nil", requested, err)
	}
	envZero := func(string) string { return "0" }
	if requested, err := validateActionLocalGate(envZero, actionLocalPrereqs{}); requested || err != nil {
		t.Fatalf("local gate=0 = requested %v err %v, want fixture-only false/nil", requested, err)
	}
	// Unset gate runs the fixture path only and never requires live prerequisites.
	localProc := actionFixtureProcess(140, actionFixtureOperatorUID)
	plan := action.BuildPlan(action.PlanInput{OperatorUID: actionFixtureOperatorUID, Process: &localProc})
	if item := actionPlanItem(t, plan, model.ActionSignalProcess); item.Elevation != model.ActionElevationLocal {
		t.Fatalf("fixture plan elevation = %q, want local", item.Elevation)
	}

	envOn := func(name string) string {
		if name == "PM_TEST_ACTIONS" {
			return "1"
		}
		return ""
	}
	missingCases := []struct {
		name       string
		prereqs    actionLocalPrereqs
		wantErrSub string
	}{
		{"not linux", actionLocalPrereqs{Procfs: true, Pidfd: true, Operator: true}, "Linux"},
		{"procfs missing", actionLocalPrereqs{Linux: true, Pidfd: true, Operator: true}, "procfs"},
		{"pidfd missing", actionLocalPrereqs{Linux: true, Procfs: true, Operator: true}, "pidfd"},
		{"root operator missing", actionLocalPrereqs{Linux: true, Procfs: true, Pidfd: true}, "non-root operator"},
	}
	for _, tc := range missingCases {
		t.Run(tc.name, func(t *testing.T) {
			requested, err := validateActionLocalGate(envOn, tc.prereqs)
			if !requested {
				t.Fatal("PM_TEST_ACTIONS=1 was treated as not requested")
			}
			if err == nil {
				t.Fatal("PM_TEST_ACTIONS=1 with missing prerequisites returned nil error (would skip instead of fail)")
			}
			if !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("gate error = %q, want substring %q", err, tc.wantErrSub)
			}
		})
	}
	requested, err := validateActionLocalGate(envOn, actionLocalPrereqs{Linux: true, Procfs: true, Pidfd: true, Operator: true})
	if !requested || err != nil {
		t.Fatalf("satisfied local gate = requested %v err %v, want true/nil", requested, err)
	}
}

func TestActionDockerGateRequiresModeAndSocket(t *testing.T) {
	envOff := func(string) string { return "" }
	requested, path, mode, err := validateActionDockerGate(envOff)
	if requested || path != "" || mode != "" || err != nil {
		t.Fatalf("unset docker gate = %v/%q/%q/%v, want fixture-only", requested, path, mode, err)
	}

	socketPath := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen fixture docker socket: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	env := func(modeRaw, hostRaw string) func(string) string {
		return func(name string) string {
			switch name {
			case "PM_TEST_DOCKER_MODE":
				return modeRaw
			case "PM_TEST_DOCKER_HOST":
				return hostRaw
			default:
				return ""
			}
		}
	}
	errorCases := []struct {
		name    string
		mode    string
		host    string
		wantSub string
	}{
		{"mode without host", "rootless", "", "PM_TEST_DOCKER_HOST is required"},
		{"host without mode", "", "unix://" + socketPath, "PM_TEST_DOCKER_MODE is required"},
		{"invalid mode", "bogus", "unix://" + socketPath, "rootless or standard"},
		{"relative host", "rootless", "docker.sock", "absolute Unix socket"},
		{"missing socket", "rootless", "unix://" + filepath.Join(t.TempDir(), "missing.sock"), "unavailable"},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			requested, _, _, err := validateActionDockerGate(env(tc.mode, tc.host))
			if !requested {
				t.Fatal("docker gate was treated as not requested")
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("docker gate error = %v, want substring %q", err, tc.wantSub)
			}
		})
	}
	regularFile := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}
	if requested, _, _, err := validateActionDockerGate(env("standard", "unix://"+regularFile)); !requested || err == nil || !strings.Contains(err.Error(), "not a Unix socket") {
		t.Fatalf("regular file docker host = %v/%v, want not-a-Unix-socket error", requested, err)
	}

	for _, tc := range []struct {
		modeRaw string
		hostRaw string
		want    model.DockerMode
	}{
		{"rootless", "unix://" + socketPath, model.DockerModeRootless},
		{"standard", socketPath, model.DockerModeSystem},
	} {
		requested, gotPath, gotMode, err := validateActionDockerGate(env(tc.modeRaw, tc.hostRaw))
		if !requested || err != nil || gotPath != socketPath || gotMode != tc.want {
			t.Fatalf("docker gate %s = %v/%q/%q/%v, want %q/%v", tc.modeRaw, requested, gotPath, gotMode, err, socketPath, tc.want)
		}
	}
}

func TestActionMainProductionWiringFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "cmd", "process-manager", "main.go"))
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	source := string(data)
	compact := strings.Join(strings.Fields(source), " ")
	for _, snippet := range []string{
		`"github.com/mmgghh/process-manager/internal/action"`,
		`action.NewService(action.Options{`,
		`Root: procfs.Root("/proc")`,
		`UnitRestarter: systemd.NewUserRestarter()`,
		`ContainerRestarter: func(engine model.DockerEngine) docker.ActionRestarter { return docker.NewActionRestarter(engine) }`,
		`Unmanaged: action.OSUnmanagedLauncher{}`,
		`Actions: actions`,
	} {
		if !strings.Contains(compact, snippet) {
			t.Fatalf("main.go missing required production action wiring %q", snippet)
		}
	}
}

func TestActionGateScriptsFixture(t *testing.T) {
	acceptanceScript, err := os.ReadFile(filepath.Join("..", "..", "scripts", "acceptance.sh"))
	if err != nil {
		t.Fatalf("read scripts/acceptance.sh: %v", err)
	}
	for _, needle := range []string{
		"PM_TEST_ACTIONS",
		"PM_TEST_HELPER_ACTIONS",
		"PM_HELPER_PATH",
		"actions-local",
		"helper-actions",
		"ACCEPTANCE_ACTIONS",
		"ACCEPTANCE_HELPER_ACTIONS",
		"does not match installed",
		"cmp -s",
	} {
		if !strings.Contains(string(acceptanceScript), needle) {
			t.Fatalf("scripts/acceptance.sh missing action gate wiring %q", needle)
		}
	}

	helperSmokePath := filepath.Join("..", "..", "scripts", "tests", "helper-smoke.sh")
	helperSmoke, err := os.ReadFile(helperSmokePath)
	if err != nil {
		t.Fatalf("read helper-smoke.sh: %v", err)
	}
	for _, needle := range []string{
		"PM_HELPER_PATH",
		"/usr/libexec/process-manager/helper",
		"cmp -s",
		"PROTOCOL_VERSION = 2",
	} {
		if !strings.Contains(string(helperSmoke), needle) {
			t.Fatalf("helper-smoke.sh missing %q", needle)
		}
	}
	for _, forbidden := range []string{`"v": 1`, `"v":1`, `result.get("version") != 1`} {
		if strings.Contains(string(helperSmoke), forbidden) {
			t.Fatalf("helper-smoke.sh still contains protocol v1 frame text %q", forbidden)
		}
	}

	smokePath := filepath.Join("..", "..", "scripts", "tests", "helper-actions-smoke.sh")
	info, err := os.Stat(smokePath)
	if err != nil {
		t.Fatalf("scripts/tests/helper-actions-smoke.sh missing: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatal("scripts/tests/helper-actions-smoke.sh is not executable")
	}
	smoke, err := os.ReadFile(smokePath)
	if err != nil {
		t.Fatalf("read helper-actions-smoke.sh: %v", err)
	}
	for _, needle := range []string{
		"PM_TEST_HELPER_ACTIONS",
		"PM_HELPER_PATH",
		"action.execute",
		"opt-in required",
		"does not match installed",
		"cmp -s",
	} {
		if !strings.Contains(string(smoke), needle) {
			t.Fatalf("helper-actions-smoke.sh missing %q", needle)
		}
	}

	template, err := os.ReadFile(filepath.Join("..", "..", "docs", "release-report-template.md"))
	if err != nil {
		t.Fatalf("read release-report-template.md: %v", err)
	}
	for _, needle := range []string{
		"PM_TEST_ACTIONS",
		"PM_TEST_HELPER_ACTIONS",
		"helper-actions-smoke.sh",
	} {
		if !strings.Contains(string(template), needle) {
			t.Fatalf("docs/release-report-template.md missing action gate cell/documentation %q", needle)
		}
	}
}

func TestActionHelperGateRequiresEnvironment(t *testing.T) {
	envOff := func(string) string { return "" }
	if requested, path, err := validateActionHelperGate(envOff, actionHelperGateInput{}); requested || path != "" || err != nil {
		t.Fatalf("unset helper action gate = %v/%q/%v, want fixture-only", requested, path, err)
	}
	envOn := func(name string) string {
		if name == "PM_TEST_HELPER_ACTIONS" {
			return "1"
		}
		return ""
	}
	satisfied := actionHelperGateInput{
		Operator: true, HelperPath: "/tmp/process-manager-helper", HelperExecutable: true,
		SudoExecutable: true, InstalledHelper: true, SudoersValid: true, HelperMatchesInstalled: true,
	}
	requested, path, err := validateActionHelperGate(envOn, satisfied)
	if !requested || path != satisfied.HelperPath || err != nil {
		t.Fatalf("satisfied helper gate = %v/%q/%v, want requested/path/nil", requested, path, err)
	}
	cases := []struct {
		name       string
		in         actionHelperGateInput
		wantSubstr string
	}{
		{"root operator", func() actionHelperGateInput { in := satisfied; in.Operator = false; return in }(), "non-root operator"},
		{"missing helper path", func() actionHelperGateInput { in := satisfied; in.HelperPath = ""; return in }(), "PM_HELPER_PATH is required"},
		{"relative helper path", func() actionHelperGateInput {
			in := satisfied
			in.HelperPath = "dist/process-manager-helper"
			return in
		}(), "absolute path"},
		{"control helper path", func() actionHelperGateInput { in := satisfied; in.HelperPath = "/tmp/helper\nx"; return in }(), "control"},
		{"helper not executable", func() actionHelperGateInput { in := satisfied; in.HelperExecutable = false; return in }(), "executable regular file"},
		{"sudo missing", func() actionHelperGateInput { in := satisfied; in.SudoExecutable = false; return in }(), "/usr/bin/sudo"},
		{"installed helper missing", func() actionHelperGateInput { in := satisfied; in.InstalledHelper = false; return in }(), "/usr/libexec/process-manager/helper"},
		{"built artifact mismatch", func() actionHelperGateInput { in := satisfied; in.HelperMatchesInstalled = false; return in }(), "does not match installed /usr/libexec/process-manager/helper"},
		{"sudoers invalid", func() actionHelperGateInput { in := satisfied; in.SudoersValid = false; return in }(), "/etc/sudoers.d/process-manager"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requested, _, err := validateActionHelperGate(envOn, tc.in)
			if !requested {
				t.Fatal("PM_TEST_HELPER_ACTIONS=1 was treated as not requested")
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("helper gate error = %v, want substring %q", err, tc.wantSubstr)
			}
		})
	}
}

func TestActionHelperArtifactMatching(t *testing.T) {
	dir := t.TempDir()
	installed := filepath.Join(dir, "installed-helper")
	built := filepath.Join(dir, "built-helper")
	other := filepath.Join(dir, "other-helper")
	if err := os.WriteFile(installed, []byte("identical built helper artifact"), 0o755); err != nil {
		t.Fatalf("write installed fixture: %v", err)
	}
	if err := os.WriteFile(built, []byte("identical built helper artifact"), 0o755); err != nil {
		t.Fatalf("write built fixture: %v", err)
	}
	if err := os.WriteFile(other, []byte("different helper artifact"), 0o755); err != nil {
		t.Fatalf("write other fixture: %v", err)
	}
	if !actionHelperArtifactsMatch(installed, built) {
		t.Fatal("identical installed/built fixture hashes did not match")
	}
	if !actionHelperArtifactsMatch(built, built) {
		t.Fatal("same-path helper artifact did not match itself")
	}
	if actionHelperArtifactsMatch(installed, other) {
		t.Fatal("different installed/built fixture hashes matched")
	}
	if actionHelperArtifactsMatch(installed, filepath.Join(dir, "missing")) {
		t.Fatal("missing built fixture matched installed helper")
	}
	if actionHelperArtifactsMatch(filepath.Join(dir, "missing"), built) {
		t.Fatal("missing installed fixture matched built helper")
	}
}

// ---------------------------------------------------------------------------
// Live opt-in gates (only mutate disposable test-created resources)
// ---------------------------------------------------------------------------

type actionChildProcess struct {
	cmd      *exec.Cmd
	pid      int
	stderr   *bytes.Buffer
	done     chan struct{}
	waitErr  error
	stopOnce sync.Once
}

func startActionChild(t *testing.T) *actionChildProcess {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PM_ACCEPTANCE_WORKLOAD=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "PM_ACCEPTANCE_WORKLOAD=action-child")
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("action child stdout pipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start action child: %v", err)
	}
	child := &actionChildProcess{cmd: cmd, pid: cmd.Process.Pid, stderr: &stderr, done: make(chan struct{})}
	go func() {
		child.waitErr = cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(child.stop)

	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			lineCh <- scanner.Text()
			return
		}
		if err := scanner.Err(); err != nil {
			errCh <- err
			return
		}
		errCh <- errors.New("action child closed stdout before READY")
	}()
	select {
	case line := <-lineCh:
		if line != "READY" {
			child.stop()
			t.Fatalf("action child READY line = %q", line)
		}
	case err := <-errCh:
		child.stop()
		t.Fatalf("action child failed before READY: %v stderr=%q", err, stderr.String())
	case <-time.After(5 * time.Second):
		child.stop()
		t.Fatalf("timed out waiting for action child READY; stderr=%q", stderr.String())
	}
	return child
}

func (c *actionChildProcess) stop() {
	c.stopOnce.Do(func() {
		select {
		case <-c.done:
			return
		default:
		}
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		select {
		case <-c.done:
		case <-time.After(3 * time.Second):
		}
	})
}

func (c *actionChildProcess) alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

func (c *actionChildProcess) waitExit(timeout time.Duration) bool {
	select {
	case <-c.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func newProductionActionService() *action.Service {
	return action.NewService(action.Options{
		Root:               procfs.Root("/proc"),
		UnitRestarter:      systemd.NewUserRestarter(),
		ContainerRestarter: func(engine model.DockerEngine) docker.ActionRestarter { return docker.NewActionRestarter(engine) },
		Unmanaged:          action.OSUnmanagedLauncher{},
	})
}

func waitActionProcessGone(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := procfs.Root("/proc").ReadStartTicks(pid); err != nil {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	_, err := procfs.Root("/proc").ReadStartTicks(pid)
	return err != nil
}

func terminateActionProcess(pid int, want model.ProcessID) {
	current, err := procfs.Root("/proc").ReadProcessID(pid)
	if err != nil || !current.Equal(want) {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func sameActionDir(a, b string) bool {
	eval := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return filepath.Clean(path)
	}
	return eval(a) == eval(b)
}

func TestActionLiveLocalStopAndUnmanagedRestart(t *testing.T) {
	requested, err := validateActionLocalGate(os.Getenv, realActionLocalPrereqs())
	if err != nil {
		t.Fatal(err)
	}
	if !requested {
		// Fixture path only: PM_TEST_ACTIONS is unset, so never spawn or signal.
		proc := actionFixtureProcess(150, actionFixtureOperatorUID)
		plan := action.BuildPlan(action.PlanInput{OperatorUID: actionFixtureOperatorUID, Process: &proc})
		if len(plan.Items) == 0 {
			t.Fatal("fixture plan unexpectedly empty")
		}
		return
	}

	t.Run("local signal stop disposable child", func(t *testing.T) {
		child := startActionChild(t)
		id := processIDForPID(t, child.pid)
		service := newProductionActionService()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		req := model.ActionRequest{
			Kind:      model.ActionSignalProcess,
			Elevation: model.ActionElevationLocal,
			Process: &model.ProcessTarget{
				Process: id,
				UID:     uint32(os.Geteuid()),
				Signal:  model.SignalTERM,
			},
		}
		result, err := service.Execute(ctx, req)
		if err != nil {
			t.Fatalf("local signal action: %v", err)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("local signal result invalid: %v", err)
		}
		if result.Kind != model.ActionSignalProcess || !result.Accepted || !result.Sent {
			t.Fatalf("local signal result = %+v", result)
		}
		if result.State != model.Measured || result.Presence.State != model.Measured || result.Presence.Present != nil {
			t.Fatalf("local signal did not confirm absent original (no successor): %+v", result)
		}
		if result.Reason != "" {
			t.Fatalf("local signal confirmed absent result reason = %q, want empty", result.Reason)
		}
		if !child.waitExit(5 * time.Second) {
			t.Fatalf("disposable child did not exit after local signal")
		}
		if child.alive() {
			t.Fatal("disposable child still alive after confirmed exit")
		}
	})

	t.Run("unmanaged restart literal argv and cwd without shell", func(t *testing.T) {
		child := startActionChild(t)
		id := processIDForPID(t, child.pid)

		exe, err := os.Executable()
		if err != nil {
			t.Fatalf("resolve test binary path: %v", err)
		}
		if !filepath.IsAbs(exe) {
			if exe, err = filepath.Abs(exe); err != nil {
				t.Fatalf("absolute test binary path: %v", err)
			}
		}
		dir := t.TempDir()
		recordPath := filepath.Join(dir, "record.json")
		markerPath := filepath.Join(dir, "shell-metachar-marker")
		args := []string{
			"literal;touch " + markerPath,
			"$(touch " + markerPath + ")",
			"`touch " + markerPath + "`",
			"glob*?[abc]",
			"two words",
		}
		t.Setenv("PM_ACCEPTANCE_WORKLOAD", "action-record")
		t.Setenv("PM_ACCEPTANCE_ACTION_RECORD", recordPath)

		target := model.UnmanagedTarget{
			Original:   id,
			UID:        uint32(os.Geteuid()),
			Executable: exe,
			Args:       args,
			Dir:        dir,
		}
		service := newProductionActionService()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		req := model.ActionRequest{
			Kind:      model.ActionRestartUnmanaged,
			Elevation: model.ActionElevationLocal,
			Unmanaged: &target,
		}
		result, err := service.Execute(ctx, req)
		if err != nil {
			t.Fatalf("unmanaged restart action: %v", err)
		}
		if result.Replacement != nil {
			replacementPID := result.Replacement.PID
			replacementID := *result.Replacement
			t.Cleanup(func() {
				terminateActionProcess(replacementPID, replacementID)
				_ = waitActionProcessGone(replacementPID, 3*time.Second)
			})
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("unmanaged restart result invalid: %v", err)
		}
		if result.Kind != model.ActionRestartUnmanaged || !result.Accepted || !result.Sent || !result.Started {
			t.Fatalf("unmanaged restart result = %+v", result)
		}
		if result.State != model.Measured || result.Replacement == nil {
			t.Fatalf("unmanaged restart did not observe replacement: %+v", result)
		}
		if result.Presence.State != model.Measured || result.Presence.Present != nil {
			t.Fatalf("unmanaged restart original presence = %+v, want confirmed absent", result.Presence)
		}
		if result.Replacement.PID == child.pid || result.Replacement.PID <= 0 {
			t.Fatalf("unmanaged replacement identity = %+v, original pid %d", result.Replacement, child.pid)
		}
		if !child.waitExit(5 * time.Second) {
			t.Fatal("disposable unmanaged original did not exit")
		}

		var record actionRecordWorkload
		deadline := time.Now().Add(5 * time.Second)
		for {
			data, readErr := os.ReadFile(recordPath)
			if readErr == nil && len(data) > 0 {
				if err := json.Unmarshal(data, &record); err != nil {
					t.Fatalf("parse replacement record: %v", err)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("replacement record not written at %s: %v", recordPath, readErr)
			}
			time.Sleep(25 * time.Millisecond)
		}
		if record.PID != result.Replacement.PID {
			t.Fatalf("replacement record pid = %d, want %d", record.PID, result.Replacement.PID)
		}
		if !sameActionDir(record.Dir, dir) {
			t.Fatalf("replacement cwd = %q, want %q", record.Dir, dir)
		}
		if len(record.Args) != len(args) {
			t.Fatalf("replacement args = %#v, want %#v", record.Args, args)
		}
		for i := range args {
			if record.Args[i] != args[i] {
				t.Fatalf("replacement arg %d = %q, want literal %q", i, record.Args[i], args[i])
			}
		}
		if _, err := os.Stat(markerPath); err == nil {
			t.Fatalf("shell metacharacter created marker %s", markerPath)
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stat marker %s: %v", markerPath, err)
		}

		terminateActionProcess(result.Replacement.PID, *result.Replacement)
		if !waitActionProcessGone(result.Replacement.PID, 5*time.Second) {
			t.Fatalf("replacement process %d did not exit during cleanup", result.Replacement.PID)
		}
	})
}

func TestActionLiveHelperActionScope(t *testing.T) {
	requested, helperPath, err := validateActionHelperGate(os.Getenv, realActionHelperGateInput())
	if err != nil {
		t.Fatal(err)
	}
	if !requested {
		// Fixture path only: never invoke sudo or the real helper by default.
		proc := actionFixtureProcess(152, actionFixtureOperatorUID)
		plan := action.BuildPlan(action.PlanInput{OperatorUID: actionFixtureOperatorUID, Process: &proc})
		if len(plan.Items) == 0 {
			t.Fatal("fixture plan unexpectedly empty")
		}
		return
	}

	assertHelperInstalled(t)
	versionOut, err := runCommandWithTimeout(t, 10*time.Second, nil, helperPath, "--version")
	if err != nil || !strings.Contains(string(versionOut), "process-manager-helper") {
		t.Fatalf("PM_HELPER_PATH --version failed: %v output=%q", err, versionOut)
	}
	if !actionHelperArtifactsMatch(acceptanceHelperPath, helperPath) {
		t.Fatalf("PM_HELPER_PATH does not match installed %s", acceptanceHelperPath)
	}
	// The packaged sudoers rule authorizes only the exact no-argument
	// installed helper path, so invoke that path after verifying the built
	// PM_HELPER_PATH artifact is byte-identical to it.
	runner := &acceptanceRunner{}
	launcher := access.NewSudoLauncherWithOptions(access.SudoLauncherOptions{
		Runner:     runner,
		SudoPath:   acceptanceSudoPath,
		HelperPath: acceptanceHelperPath,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	child := startActionChild(t)
	id := processIDForPID(t, child.pid)

	suspends, resumes := 0, 0
	suspend := func() func() {
		suspends++
		return func() { resumes++ }
	}

	// A read scope through the real helper must reject action.execute and
	// leave the disposable process untouched.
	readClient, err := launcher.Open(ctx, access.ScopeRequest{Kind: access.ScopeProcess, Process: &id}, suspend)
	if err != nil {
		t.Fatalf("real helper read scope open via installed %s (built PM_HELPER_PATH %s verified identical): %v", acceptanceHelperPath, helperPath, err)
	}
	if _, err := readClient.ExecuteAction(ctx); access.ErrorCode(err) != access.CodeOutOfScope {
		_ = readClient.Close()
		t.Fatalf("action.execute on real read scope err = %v, want out_of_scope", err)
	}
	if !child.alive() {
		_ = readClient.Close()
		t.Fatal("rejected action.execute on read scope killed disposable child")
	}
	_ = readClient.Close()

	actionReq := model.ActionRequest{
		Kind:      model.ActionSignalProcess,
		Elevation: model.ActionElevationHelper,
		Process: &model.ProcessTarget{
			Process: id,
			UID:     uint32(os.Geteuid()),
			Signal:  model.SignalTERM,
		},
	}
	actionClient, err := launcher.Open(ctx, access.ScopeRequest{Kind: access.ScopeAction, Action: &actionReq}, suspend)
	if err != nil {
		t.Fatalf("real helper action scope open via installed %s (built PM_HELPER_PATH %s verified identical): %v", acceptanceHelperPath, helperPath, err)
	}
	grant, ok := actionClient.Grant()
	if !ok || grant.Kind != access.ScopeAction {
		_ = actionClient.Close()
		t.Fatalf("real helper action grant = %+v ok=%v", grant, ok)
	}
	wantOps := []access.Operation{access.OperationActionExecute, access.OperationPing, access.OperationClose}
	if len(grant.Operations) != len(wantOps) {
		_ = actionClient.Close()
		t.Fatalf("real helper action grant operations = %v, want %v", grant.Operations, wantOps)
	}
	for i := range wantOps {
		if grant.Operations[i] != wantOps[i] {
			_ = actionClient.Close()
			t.Fatalf("real helper action grant operations = %v, want %v", grant.Operations, wantOps)
		}
	}
	if _, err := actionClient.Detail(ctx); access.ErrorCode(err) != access.CodeOutOfScope {
		_ = actionClient.Close()
		t.Fatalf("detail on real action scope err = %v, want out_of_scope", err)
	}
	result, err := actionClient.ExecuteAction(ctx)
	_ = actionClient.Close()
	if err != nil {
		t.Fatalf("real helper action.execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("real helper action result invalid: %v", err)
	}
	if result.Kind != model.ActionSignalProcess || !result.Accepted || !result.Sent ||
		result.State != model.Measured || result.Presence.State != model.Measured || result.Presence.Present != nil {
		t.Fatalf("real helper action result = %+v", result)
	}
	if !child.waitExit(5 * time.Second) {
		t.Fatal("disposable helper action child did not exit")
	}
	if suspends != 2 || resumes != 2 {
		t.Fatalf("launcher suspend/resume = %d/%d, want 2/2", suspends, resumes)
	}
	assertNoResidualPrivilegedProcesses(t)
}

type actionDockerContainer struct {
	id       string
	name     string
	runID    string
	socket   string
	started  time.Time
	hostPID  int
	cgroupID uint64
}

func startActionDockerContainer(t *testing.T, socketPath string) *actionDockerContainer {
	t.Helper()
	image := os.Getenv("PM_TEST_DOCKER_IMAGE")
	if image == "" {
		image = "python:3.12-slim"
	}
	if out, err := dockerCLI(socketPath, 15*time.Second, "image", "inspect", image); err != nil {
		t.Fatalf("live Docker image %s must be available locally (no implicit pull): %v: %s", image, err, out)
	}
	runID := strings.TrimSpace(os.Getenv("PM_TEST_RUN_ID"))
	if runID == "" {
		runID = fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())
	} else if !validAcceptanceRunID(runID) {
		t.Fatalf("PM_TEST_RUN_ID=%q contains unsupported characters", runID)
	}
	name := fmt.Sprintf("pm-action-%s-%d", runID, time.Now().UnixNano()%1_000_000_000)
	createOut, err := dockerCLI(socketPath, 30*time.Second,
		"create", "--pull=never",
		"--label", acceptanceRunLabel+"="+runID,
		"--name", name,
		image, "python3", "-c", "import time; time.sleep(600)",
	)
	if err != nil {
		t.Fatalf("docker create temporary action container failed: %v: %s", err, createOut)
	}
	id := strings.TrimSpace(string(createOut))
	if !model.ValidContainerID(id) {
		t.Fatalf("docker create returned invalid container ID %q", id)
	}
	registerContainerCleanup(t, socketPath, id, runID)
	if out, err := dockerCLI(socketPath, 30*time.Second, "start", id); err != nil {
		t.Fatalf("docker start temporary action container failed: %v: %s", err, out)
	}
	client := docker.NewClient(model.DockerEngine{SocketPath: socketPath, Mode: model.DockerModeUnknown})
	defer client.Close()
	deadline := time.Now().Add(15 * time.Second)
	var container model.Container
	for {
		container = client.Container(context.Background(), id)
		if container.DataState == model.Measured &&
			strings.EqualFold(strings.TrimSpace(container.State), "running") &&
			!container.StartedAt.IsZero() && container.HostPID > 0 && container.CgroupID != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("temporary action container inspect unavailable: state=%v reason=%q container=%+v", container.DataState, container.Reason, container)
		}
		time.Sleep(150 * time.Millisecond)
	}
	return &actionDockerContainer{
		id: id, name: name, runID: runID, socket: socketPath,
		started: container.StartedAt, hostPID: container.HostPID, cgroupID: container.CgroupID,
	}
}

func actionTryCgroupInodeForPID(pid int) (uint64, bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return 0, false
	}
	cgPath := ""
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) == 3 && parts[0] == "0" && parts[1] == "" {
			cgPath = parts[2]
			break
		}
	}
	if cgPath == "" || !strings.HasPrefix(cgPath, "/") || strings.Contains(cgPath, "..") {
		return 0, false
	}
	info, err := os.Stat(filepath.Join("/sys/fs/cgroup", strings.TrimPrefix(cgPath, "/")))
	if err != nil {
		return 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		return 0, false
	}
	return uint64(st.Ino), true
}

func actionNetNSInodeFromSandbox(socketPath, containerID string) (uint64, error) {
	out, err := dockerCLI(socketPath, 10*time.Second, "inspect", "-f", "{{.NetworkSettings.SandboxKey}}", containerID)
	if err != nil {
		return 0, err
	}
	path := strings.TrimSpace(string(out))
	if path == "" || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\x00\r\n") {
		return 0, errors.New("sandbox key unavailable")
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		return 0, errors.New("sandbox inode unavailable")
	}
	return st.Ino, nil
}

func assertActionContainerRestartResult(t *testing.T, result model.ActionResult, target model.ContainerTarget, mode model.DockerMode, helperUsed bool) {
	t.Helper()
	if err := result.Validate(); err != nil {
		t.Fatalf("container restart result invalid: %v", err)
	}
	if result.Kind != model.ActionRestartContainer {
		t.Fatalf("container restart result kind = %q", result.Kind)
	}
	switch result.State {
	case model.Measured:
		if !result.Accepted || !result.Started || result.ReplacementStartedAt.IsZero() ||
			!result.ReplacementStartedAt.After(target.StartedAt) {
			t.Fatalf("measured container restart missing accepted/new StartedAt: %+v (target started %s)", result, target.StartedAt)
		}
		if result.Replacement == nil {
			t.Fatalf("measured container restart missing replacement identity: %+v", result)
		}
		if target.InitProcess != nil && result.Replacement.Equal(*target.InitProcess) {
			t.Fatalf("measured container restart replacement equals original init process: %+v", result)
		}
	case model.Incomplete:
		if result.Reason == "" {
			t.Fatalf("typed incomplete container restart missing reason: %+v", result)
		}
		if (mode == model.DockerModeRootless || helperUsed) && !result.Accepted {
			t.Fatalf("container restart was not accepted before typed incomplete: %+v", result)
		}
	default:
		t.Fatalf("container restart result state = %v reason=%q, want measured accepted restart or typed incomplete", result.State, result.Reason)
	}
}

func TestActionLiveDockerRestart(t *testing.T) {
	requested, socketPath, mode, err := validateActionDockerGate(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if !requested {
		// Fixture path only: the default suite never invokes Docker or mutates.
		target := actionFixtureContainerTarget()
		container := model.Container{
			ID: actionFixtureContainerID, Name: "web", State: "running", DataState: model.Measured,
			StartedAt: target.StartedAt, HostPID: actionFixturePID, CgroupID: target.CgroupID, NetNSInode: target.NetNSInode,
		}
		plan := action.BuildPlan(action.PlanInput{
			OperatorUID: actionFixtureOperatorUID, Container: &container, ContainerTarget: &target,
			EngineSocket: target.EngineSocket, DockerMode: model.DockerModeRootless,
		})
		if item := actionPlanItem(t, plan, model.ActionRestartContainer); item.Elevation != model.ActionElevationLocal {
			t.Fatalf("fixture container plan elevation = %q, want local", item.Elevation)
		}
		return
	}
	requireCommand(t, "docker")
	assertDockerEngineMode(t, socketPath, mode)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var createdID, createdRunID string
	t.Cleanup(func() {
		if createdID == "" || createdRunID == "" {
			return
		}
		if out, err := dockerCLI(socketPath, 10*time.Second, "inspect", createdID); err == nil && len(strings.TrimSpace(string(out))) > 0 {
			t.Errorf("created action container %s was not removed", createdID)
		}
		if out, err := dockerCLI(socketPath, 10*time.Second, "ps", "-aq", "--filter", "label="+acceptanceRunLabel+"="+createdRunID); err == nil && strings.TrimSpace(string(out)) != "" {
			t.Errorf("leftover action containers for run %s: %s", createdRunID, out)
		}
	})

	created := startActionDockerContainer(t, socketPath)
	createdID, createdRunID = created.id, created.runID

	client := docker.NewClient(model.DockerEngine{SocketPath: socketPath, Mode: mode})
	defer client.Close()
	container := client.Container(ctx, created.id)
	if container.DataState != model.Measured || !strings.EqualFold(container.State, "running") ||
		container.StartedAt.IsZero() || container.HostPID <= 0 {
		t.Fatalf("temporary action container inspect unstable: state=%v reason=%q container=%+v", container.DataState, container.Reason, container)
	}
	helperGateRequested := actionGateRequested(os.Getenv, "PM_TEST_HELPER_ACTIONS")
	allowUnresolvedIdentity := mode == model.DockerModeSystem && helperGateRequested
	scope, _ := containerScopeForLive(ctx, client, created.id, socketPath)
	if scope.Validate() != nil {
		if scope.CgroupID == 0 && created.cgroupID != 0 {
			scope.CgroupID = created.cgroupID
		}
		if scope.NetNSInode == 0 {
			if inode, err := actionNetNSInodeFromSandbox(socketPath, created.id); err == nil {
				scope.NetNSInode = inode
			}
		}
	}
	if scope.EngineSocket == "" {
		scope.EngineSocket = socketPath
	}
	if scope.ContainerID == "" {
		scope.ContainerID = container.ID
	}
	if scope.StartedAt.IsZero() {
		scope.StartedAt = container.StartedAt
	}
	if scope.InitProcess.IsZero() {
		if id, err := procfs.Root("/proc").ReadProcessID(container.HostPID); err == nil {
			scope.InitProcess = id
		}
	}
	if scope.CgroupID == 0 {
		if inode, ok := actionTryCgroupInodeForPID(container.HostPID); ok {
			scope.CgroupID = inode
		}
	}
	if scope.NetNSInode == 0 {
		if inode, err := actionNetNSInodeFromSandbox(socketPath, created.id); err == nil {
			scope.NetNSInode = inode
		}
	}
	initProc := scope.InitProcess
	target := model.ContainerTarget{
		EngineSocket: scope.EngineSocket,
		ContainerID:  scope.ContainerID,
		StartedAt:    scope.StartedAt,
		InitProcess:  &initProc,
		CgroupID:     scope.CgroupID,
		NetNSInode:   scope.NetNSInode,
	}
	if err := target.Validate(); err != nil {
		t.Fatalf("container action target invalid for mode %s: %v", mode, err)
	}
	if !allowUnresolvedIdentity && (target.CgroupID == 0 || target.NetNSInode == 0) {
		t.Fatalf("complete container action target unavailable for mode %s (cgroup=%d netns=%d); set PM_TEST_HELPER_ACTIONS=1 with a working helper for standard Docker so the helper can resolve root-only identity",
			mode, target.CgroupID, target.NetNSInode)
	}
	if mode == model.DockerModeSystem {
		plan := action.BuildPlan(action.PlanInput{
			OperatorUID: uint32(os.Geteuid()), Container: &container, ContainerTarget: &target,
			EngineSocket: socketPath, DockerMode: mode,
		})
		if item := actionPlanItem(t, plan, model.ActionRestartContainer); item.Elevation != model.ActionElevationHelper {
			t.Fatalf("standard Docker action elevation = %q, want helper", item.Elevation)
		}
	}

	var result model.ActionResult
	helperUsed := false
	switch mode {
	case model.DockerModeRootless:
		service := newProductionActionService()
		res, err := service.Execute(ctx, model.ActionRequest{
			Kind:      model.ActionRestartContainer,
			Elevation: model.ActionElevationLocal,
			Container: &target,
		})
		if err != nil {
			t.Fatalf("rootless local container restart action: %v", err)
		}
		result = res
	case model.DockerModeSystem:
		if actionGateRequested(os.Getenv, "PM_TEST_HELPER_ACTIONS") {
			requestedHelper, helperPath, gateErr := validateActionHelperGate(os.Getenv, realActionHelperGateInput())
			if gateErr != nil || !requestedHelper {
				t.Fatalf("standard Docker restart helper gate prerequisites missing: %v", gateErr)
			}
			assertHelperInstalled(t)
			if !actionHelperArtifactsMatch(acceptanceHelperPath, helperPath) {
				t.Fatalf("PM_HELPER_PATH does not match installed %s", acceptanceHelperPath)
			}
			launcher := access.NewSudoLauncherWithOptions(access.SudoLauncherOptions{
				Runner:     &acceptanceRunner{},
				SudoPath:   acceptanceSudoPath,
				HelperPath: acceptanceHelperPath,
			})
			actionReq := model.ActionRequest{
				Kind:      model.ActionRestartContainer,
				Elevation: model.ActionElevationHelper,
				Container: &target,
			}
			helperClient, err := launcher.Open(ctx, access.ScopeRequest{Kind: access.ScopeAction, Action: &actionReq}, nil)
			if err != nil {
				t.Fatalf("standard Docker helper action scope open via installed %s (built PM_HELPER_PATH %s verified identical): %v", acceptanceHelperPath, helperPath, err)
			}
			res, err := helperClient.ExecuteAction(ctx)
			_ = helperClient.Close()
			if err != nil {
				t.Fatalf("standard Docker helper action.execute: %v", err)
			}
			result = res
			helperUsed = true
		} else {
			restarter := docker.NewActionRestarter(model.DockerEngine{SocketPath: socketPath, Mode: mode})
			obs := restarter.RestartContainer(ctx, target)
			result = action.ContainerRestartResult(ctx, target, obs, action.RestartResultOptions{Root: procfs.Root("/proc"), Now: time.Now})
		}
	default:
		t.Fatalf("unsupported Docker mode %q", mode)
	}
	assertActionContainerRestartResult(t, result, target, mode, helperUsed)
}
