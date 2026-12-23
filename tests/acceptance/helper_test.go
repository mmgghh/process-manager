package acceptance

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/tui"
)

func helperSnapshotForProcesses(t *testing.T, pids ...int) model.ProcessSnapshot {
	t.Helper()
	reader := procfs.New(procfs.Options{})
	full := reader.Snapshot(context.Background())
	if full.State == model.Unavailable || full.State == model.Denied {
		t.Fatalf("procfs snapshot unavailable/denied: state=%v reason=%q", full.State, full.Reason)
	}
	want := make(map[int]bool, len(pids))
	for _, pid := range pids {
		want[pid] = true
	}
	var procs []model.Process
	for _, p := range full.Processes {
		if want[p.ID.PID] {
			p.CPU = model.Reading[float64]{Value: 1, State: model.Measured, ObservedAt: time.Now()}
			procs = append(procs, p)
		}
	}
	if len(procs) != len(pids) {
		t.Fatalf("found %d of %d workload processes in procfs snapshot", len(procs), len(pids))
	}
	return model.ProcessSnapshot{
		State:      model.Measured,
		ObservedAt: full.ObservedAt,
		BootID:     full.BootID,
		Processes:  procs,
	}
}

func pressTUIRune(app *tui.App, r rune) []tui.Effect {
	return app.Update(tui.KeyEvent{Key: tui.KeyRune, Rune: r})
}

func renderTUI(app *tui.App, width, height int) string {
	surface := tui.NewSurface(width, height)
	app.Render(surface)
	return surface.Text()
}

func hasTUIEffect[T tui.Effect](effects []tui.Effect) bool {
	for _, eff := range effects {
		if _, ok := eff.(T); ok {
			return true
		}
	}
	return false
}

func TestLiveHelperPackageSudoersAndDenial(t *testing.T) {
	if !gateRequested("PM_TEST_HELPER") {
		t.Skip("optional live helper gate not requested (set PM_TEST_HELPER=1)")
	}
	info := assertHelperInstalled(t)
	t.Logf("live helper verified: path=%s sudoers=%s (mode 0440 root:root, visudo ok)", info.HelperPath, info.SudoersPath)

	// A forged/untrusted target scope must be rejected live by the root helper.
	raw := startRawHelper(t)
	raw.send(t, access.Envelope{V: access.ProtocolVersion, ID: 1, Method: access.MethodPing})
	if resp, err := raw.read(t, 5*time.Second); err != nil || resp.Error != nil {
		t.Fatalf("live helper ping: resp=%+v err=%v", resp, err)
	}
	workload := startWorkloadServer(t)
	id := processIDForPID(t, workload.PID)
	wrong := id
	wrong.StartTicks++
	raw.send(t, access.Envelope{
		V: access.ProtocolVersion, ID: 2, Method: access.MethodOpen,
		Params: marshalJSON(t, access.ScopeRequest{Kind: access.ScopeProcess, Process: &wrong}),
	})
	resp, err := raw.read(t, 5*time.Second)
	if err != nil {
		t.Fatalf("read forged open response: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != access.CodeOutOfScope {
		t.Fatalf("mismatched process identity open response = %+v, want out_of_scope", resp)
	}
	// Missing scope target also rejected.
	raw.send(t, access.Envelope{
		V: access.ProtocolVersion, ID: 3, Method: access.MethodOpen,
		Params: []byte(`{"kind":"process"}`),
	})
	resp, err = raw.read(t, 5*time.Second)
	if err != nil {
		t.Fatalf("read incomplete scope response: %v", err)
	}
	if resp.Error == nil || resp.Error.Code != access.CodeInvalidParams {
		t.Fatalf("incomplete scope response = %+v, want invalid_params", resp)
	}
	raw.wait(t, 5*time.Second)
	if raw.stderr.Len() != 0 {
		t.Fatalf("helper stderr was not quiet/fixed: %q", raw.stderr.String())
	}
	assertNoResidualPrivilegedProcesses(t)
}

func TestLiveHelperApprovalRefreshRejectionAndCleanup(t *testing.T) {
	if !gateRequested("PM_TEST_HELPER") {
		t.Skip("optional live helper gate not requested (set PM_TEST_HELPER=1)")
	}
	assertHelperInstalled(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	const (
		proxyPassSentinel = "LIVEPROXYPASS_SENTINEL_98af"
		proxyUserSentinel = "LIVEPROXYUSER_SENTINEL_41bc"
		querySentinel     = "LIVEPROXYQUERY_SENTINEL_7d02"
		envSentinel       = "LIVEENV_SENTINEL_c6e3"
	)
	t.Setenv("HTTP_PROXY", "http://"+proxyUserSentinel+":"+proxyPassSentinel+"@proxy.example:3128/?token="+querySentinel)
	t.Setenv("TARGET_SECRET", envSentinel)
	w1 := startWorkloadServer(t, "helper-w1")
	w2 := startWorkloadServer(t, "helper-w2")
	snapOne := helperSnapshotForProcesses(t, w1.PID)
	snapTwo := helperSnapshotForProcesses(t, w1.PID, w2.PID)

	// --- Raw protocol scope enforcement against the real root helper ---
	raw := startRawHelper(t)
	raw.send(t, access.Envelope{V: access.ProtocolVersion, ID: 1, Method: access.MethodOpen,
		Params: marshalJSON(t, access.ScopeRequest{Kind: access.ScopeProcess, Process: &snapOne.Processes[0].ID})})
	openResp, err := raw.read(t, 5*time.Second)
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	var grant access.ScopeGrant
	if err := access.DecodeResult(openResp, &grant); err != nil {
		t.Fatalf("raw open grant: %v (%+v)", err, openResp)
	}
	if grant.Kind != access.ScopeProcess || grant.Session == "" || grant.ExpiresAt.Before(time.Now()) {
		t.Fatalf("raw grant = %+v", grant)
	}
	// Forged target params are rejected before any lookup.
	raw.send(t, access.Envelope{V: access.ProtocolVersion, ID: 2, Method: access.MethodDetail, Session: grant.Session,
		Params: []byte(`{"pid":` + strconv.Itoa(w2.PID) + `,"start_ticks":1}`)})
	resp, err := raw.read(t, 5*time.Second)
	if err != nil || resp.Error == nil || resp.Error.Code != access.CodeInvalidParams {
		t.Fatalf("forged target params response = %+v err=%v, want invalid_params", resp, err)
	}
	raw.send(t, access.Envelope{V: access.ProtocolVersion, ID: 3, Method: "shell", Session: grant.Session})
	resp, err = raw.read(t, 5*time.Second)
	if err != nil || resp.Error == nil || resp.Error.Code != access.CodeUnknownMethod {
		t.Fatalf("unknown method response = %+v err=%v, want unknown_method", resp, err)
	}
	raw.send(t, access.Envelope{V: access.ProtocolVersion, ID: 4, Method: access.MethodClose, Session: grant.Session})
	resp, err = raw.read(t, 5*time.Second)
	if err != nil || resp.Error != nil {
		t.Fatalf("close response = %+v err=%v", resp, err)
	}
	raw.wait(t, 5*time.Second)
	assertNoResidualPrivilegedProcesses(t)

	// Target identity change/exit ends the live session and rejects requests.
	wExit := startWorkloadServer(t)
	exitID := processIDForPID(t, wExit.PID)
	raw2 := startRawHelper(t)
	raw2.send(t, access.Envelope{V: access.ProtocolVersion, ID: 1, Method: access.MethodOpen,
		Params: marshalJSON(t, access.ScopeRequest{Kind: access.ScopeProcess, Process: &exitID})})
	openResp, err = raw2.read(t, 5*time.Second)
	if err != nil {
		t.Fatalf("raw open target exit: %v", err)
	}
	var grant2 access.ScopeGrant
	if err := access.DecodeResult(openResp, &grant2); err != nil {
		t.Fatalf("raw grant target exit: %v", err)
	}
	wExit.stop()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat("/proc/" + strconv.Itoa(wExit.PID)); err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw2.send(t, access.Envelope{V: access.ProtocolVersion, ID: 2, Method: access.MethodDetail, Session: grant2.Session})
	resp, err = raw2.read(t, 5*time.Second)
	if err != nil {
		t.Fatalf("target exit detail read: %v", err)
	}
	if resp.Error == nil || (resp.Error.Code != access.CodeOutOfScope && resp.Error.Code != access.CodeSessionClosed) {
		t.Fatalf("detail after target exit = %+v, want out_of_scope/session_closed", resp)
	}
	raw2.wait(t, 5*time.Second)
	assertNoResidualPrivilegedProcesses(t)

	// --- TUI approval + restricted auto-refresh + proxy redaction ---
	launcher := newRealHelperLauncher()
	suspends, resumes := 0, 0
	app := tui.NewApp(tui.AppOptions{
		Width: 120, Height: 40, Theme: tui.DefaultTheme(), Now: time.Now, Hostname: "debian13",
		InitialSnapshot: &snapOne,
		Launcher:        launcher,
		Suspend: func() func() {
			suspends++
			return func() { resumes++ }
		},
	})
	pressTUIRune(app, 'a')
	if !app.Approval().Open {
		t.Fatal("a did not open approval modal")
	}
	app.Update(tui.KeyEvent{Key: tui.KeyEnter})
	if !app.SessionActive() {
		t.Fatal("live helper approval did not open a session")
	}
	if suspends != 1 || resumes != 1 {
		t.Fatalf("suspend/resume = %d/%d, want 1/1", suspends, resumes)
	}
	launcher.runner.mu.Lock()
	verifySpecs := append([]access.CommandSpec(nil), launcher.runner.verifySpecs...)
	startSpecs := append([]access.CommandSpec(nil), launcher.runner.startSpecs...)
	verifySkipped := launcher.runner.verifySkipped
	launcher.runner.mu.Unlock()
	if len(verifySpecs) != 1 || verifySpecs[0].Path != acceptanceSudoPath || len(verifySpecs[0].Args) != 1 || verifySpecs[0].Args[0] != "-v" {
		t.Fatalf("launcher verify command = %+v, want /usr/bin/sudo -v", verifySpecs)
	}
	if len(startSpecs) != 1 || startSpecs[0].Path != acceptanceSudoPath ||
		strings.Join(startSpecs[0].Args, "\x00") != strings.Join([]string{"-n", "--", acceptanceHelperPath}, "\x00") {
		t.Fatalf("launcher helper command = %+v, want sudo -n -- %s", startSpecs, acceptanceHelperPath)
	}
	for _, spec := range append(verifySpecs, startSpecs...) {
		for _, entry := range spec.Env {
			for _, secret := range []string{proxyPassSentinel, proxyUserSentinel, querySentinel, envSentinel} {
				if strings.Contains(entry, secret) {
					t.Fatalf("launcher env leaked %q: %q", secret, entry)
				}
			}
		}
	}
	t.Logf("elevated coverage: launcher used real /usr/bin/sudo -n -- %s (exact argv/env checked); interactive sudo -v skipped=%v (host NOPASSWD command rule requires password only for -v)", acceptanceHelperPath, verifySkipped)

	if err := app.RefreshSession(ctx); err != nil {
		t.Fatalf("live helper RefreshSession: %v", err)
	}
	rendered := renderTUI(app, 120, 40)
	if !strings.Contains(strings.ToLower(rendered), "helper process session active") {
		t.Fatalf("session badge missing after real helper refresh:\n%s", rendered)
	}
	// Open detail -> Proxy tab and verify live helper proxy env is redacted.
	app.Update(tui.KeyEvent{Key: tui.KeyEnter})
	for i := 0; i < 4; i++ {
		app.Update(tui.KeyEvent{Key: tui.KeyTab})
	}
	proxyText := renderTUI(app, 120, 40)
	for _, secret := range []string{proxyPassSentinel, proxyUserSentinel, querySentinel, envSentinel} {
		if strings.Contains(proxyText, secret) {
			t.Fatalf("rendered helper proxy view leaked %q:\n%s", secret, proxyText)
		}
	}
	if !strings.Contains(proxyText, "proxy.example:3128") && !strings.Contains(proxyText, "proxy.local") {
		t.Fatalf("redacted proxy setting missing in live helper view:\n%s", proxyText)
	}
	if err := app.RefreshSession(ctx); err != nil {
		t.Fatalf("second live helper RefreshSession: %v", err)
	}
	// Auto-refresh effect fires for active view on the 1s cadence.
	effects := app.Update(tui.TickEvent{Now: time.Now().Add(1500 * time.Millisecond)})
	if !hasTUIEffect[tui.SessionRefreshEffect](effects) {
		t.Fatalf("active live helper session did not schedule auto refresh: %#v", effects)
	}
	// Navigation ends the session, closes the client, and stops the helper.
	pressTUIRune(app, '2')
	if app.SessionActive() {
		t.Fatal("session survived navigation")
	}
	if !strings.Contains(strings.ToLower(app.SessionReason()), "navigation") {
		t.Fatalf("session end reason = %q, want navigation", app.SessionReason())
	}
	assertNoResidualPrivilegedProcesses(t)

	// --- Revoke key closes the real session ---
	appRevoke := tui.NewApp(tui.AppOptions{
		Width: 120, Height: 40, Theme: tui.DefaultTheme(), Now: time.Now, Hostname: "debian13",
		InitialSnapshot: &snapOne, Launcher: launcher,
	})
	pressTUIRune(appRevoke, 'a')
	appRevoke.Update(tui.KeyEvent{Key: tui.KeyEnter})
	if !appRevoke.SessionActive() {
		t.Fatal("revoke scenario session did not open")
	}
	pressTUIRune(appRevoke, 'R')
	if appRevoke.SessionActive() || !strings.Contains(appRevoke.SessionReason(), "revoked") {
		t.Fatalf("R revoke failed: active=%v reason=%q", appRevoke.SessionActive(), appRevoke.SessionReason())
	}
	assertNoResidualPrivilegedProcesses(t)

	// --- Expiry tick closes the live session without waiting 30 minutes ---
	appExpiry := tui.NewApp(tui.AppOptions{
		Width: 120, Height: 40, Theme: tui.DefaultTheme(), Now: time.Now, Hostname: "debian13",
		InitialSnapshot: &snapOne, Launcher: launcher,
	})
	pressTUIRune(appExpiry, 'a')
	appExpiry.Update(tui.KeyEvent{Key: tui.KeyEnter})
	if !appExpiry.SessionActive() {
		t.Fatal("expiry scenario session did not open")
	}
	if err := appExpiry.RefreshSession(ctx); err != nil {
		t.Fatalf("expiry scenario refresh: %v", err)
	}
	appExpiry.Update(tui.TickEvent{Now: time.Now().Add(31 * time.Minute)})
	if appExpiry.SessionActive() || !strings.Contains(strings.ToLower(appExpiry.SessionReason()), "expired") {
		t.Fatalf("expiry tick did not end session: active=%v reason=%q", appExpiry.SessionActive(), appExpiry.SessionReason())
	}
	assertNoResidualPrivilegedProcesses(t)

	// --- Selection change ends the real session ---
	appSelection := tui.NewApp(tui.AppOptions{
		Width: 120, Height: 40, Theme: tui.DefaultTheme(), Now: time.Now, Hostname: "debian13",
		InitialSnapshot: &snapTwo, Launcher: launcher,
	})
	pressTUIRune(appSelection, 'a')
	appSelection.Update(tui.KeyEvent{Key: tui.KeyEnter})
	if !appSelection.SessionActive() {
		t.Fatal("selection scenario session did not open")
	}
	appSelection.Update(tui.KeyEvent{Key: tui.KeyDown})
	if appSelection.SessionActive() || !strings.Contains(strings.ToLower(appSelection.SessionReason()), "selection") {
		t.Fatalf("selection change did not end session: active=%v reason=%q", appSelection.SessionActive(), appSelection.SessionReason())
	}
	assertNoResidualPrivilegedProcesses(t)

	// --- Denied approval for a stale/wrong identity leaves the view unchanged ---
	wrongSnap := helperSnapshotForProcesses(t, w1.PID)
	wrongID := wrongSnap.Processes[0].ID
	wrongID.StartTicks++
	wrongSnap.Processes[0].ID = wrongID
	appDenied := tui.NewApp(tui.AppOptions{
		Width: 120, Height: 40, Theme: tui.DefaultTheme(), Now: time.Now, Hostname: "debian13",
		InitialSnapshot: &wrongSnap, Launcher: launcher,
	})
	beforeRows := len(appDenied.VisibleIDs())
	pressTUIRune(appDenied, 'a')
	appDenied.Update(tui.KeyEvent{Key: tui.KeyEnter})
	if appDenied.SessionActive() {
		t.Fatal("denied approval opened a session")
	}
	if len(appDenied.VisibleIDs()) != beforeRows {
		t.Fatalf("denied approval changed rows: %d -> %d", beforeRows, len(appDenied.VisibleIDs()))
	}
	deniedText := renderTUI(appDenied, 120, 40)
	lower := strings.ToLower(deniedText)
	if !strings.Contains(lower, "approval failed") || (!strings.Contains(lower, "install") && !strings.Contains(lower, "sudo") && !strings.Contains(lower, "verify")) {
		t.Fatalf("denied approval missing safe error/next step:\n%s", deniedText)
	}
	appDenied.Update(tui.KeyEvent{Key: tui.KeyEsc})
	assertNoResidualPrivilegedProcesses(t)
}

func marshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
