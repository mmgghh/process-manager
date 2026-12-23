package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

// ApprovalTTL is the default helper session absolute lifetime shown in the
// confirmation modal before the helper returns its own grant expiry.
const ApprovalTTL = 30 * time.Minute

// ApprovalPhase tracks the pure approval state machine.
type ApprovalPhase uint8

const (
	ApprovalClosed ApprovalPhase = iota
	ApprovalConfirming
	ApprovalOpening
	ApprovalFailed
	ApprovalActive
)

// ApproveView is the confirmation state for one scoped helper session.
type ApproveView struct {
	Open       bool
	Phase      ApprovalPhase
	Kind       access.ScopeKind
	Scope      access.ScopeRequest
	Target     model.CaptureTarget
	Identity   string
	Namespace  string
	Engine     string
	Operations []access.Operation
	OpLabel    string
	TTL        time.Duration
	ExpiresAt  time.Time
	Error      string
	Hint       string
	ViewGen    uint64
}

func scopeRequestForTarget(target model.CaptureTarget) (access.ScopeRequest, error) {
	if err := target.Validate(); err != nil {
		return access.ScopeRequest{}, err
	}
	switch target.Kind() {
	case model.CaptureTargetProcess:
		id := *target.Process
		return access.ScopeRequest{Kind: access.ScopeProcess, Process: &id}, nil
	case model.CaptureTargetPort:
		scope := *target.Port
		scope.Protocols = append([]model.Transport(nil), target.Port.Protocols...)
		return access.ScopeRequest{Kind: access.ScopePort, Port: &scope}, nil
	case model.CaptureTargetContainer:
		scope := *target.Container
		return access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, nil
	default:
		return access.ScopeRequest{}, fmt.Errorf("no complete target")
	}
}

func operationsLabel(ops []access.Operation) string {
	parts := make([]string, 0, len(ops))
	for _, op := range ops {
		parts = append(parts, string(op))
	}
	return strings.Join(parts, ", ")
}

func processIdentityLabel(p model.Process, id model.ProcessID) string {
	name := displayProcName(p)
	if p.ID != id {
		name = "process"
	}
	return fmt.Sprintf("process PID %d %s · instance %s/%d", id.PID, name, shortBootID(id.BootID), id.StartTicks)
}

func shortBootID(boot string) string {
	boot = SanitizeDisplay(boot, 36)
	if len(boot) > 36 {
		boot = boot[:36]
	}
	if boot == "" {
		return "unknown-boot"
	}
	return boot
}

func (a *App) approvalTargetDetails(target model.CaptureTarget) (identity, namespace, engine string) {
	switch target.Kind() {
	case model.CaptureTargetProcess:
		id := *target.Process
		proc, _ := a.processForID(id)
		identity = processIdentityLabel(proc, id)
		namespace = "host PID namespace · host network namespace"
		engine = "local procfs/socket diagnostics (no Docker engine)"
	case model.CaptureTargetPort:
		scope := target.Port
		protos := make([]string, 0, len(scope.Protocols))
		for _, p := range scope.Protocols {
			protos = append(protos, string(p))
		}
		identity = fmt.Sprintf("local port %s:%d %s", scope.BindAddr, scope.LocalPort, strings.Join(protos, "+"))
		namespace = fmt.Sprintf("host network namespace · inode %d", scope.NetNSInode)
		engine = "host socket diagnostics (no Docker engine)"
	case model.CaptureTargetContainer:
		scope := target.Container
		name := shortContainerID(scope.ContainerID)
		if c, ok := a.containerByID(scope.ContainerID); ok && c.Name != "" {
			name = c.Name + " (" + shortContainerID(c.ID) + ")"
		}
		identity = fmt.Sprintf("container %s · id %s", name, scope.ContainerID)
		namespace = fmt.Sprintf("container network namespace · inode %d · cgroup %d · init PID %d", scope.NetNSInode, scope.CgroupID, scope.InitProcess.PID)
		mode := a.containers.Engine.Mode
		if mode == "" {
			mode = model.DockerModeUnknown
		}
		engine = fmt.Sprintf("Docker engine %s · mode %s", scope.EngineSocket, mode)
	default:
		identity = "no complete target selected"
		namespace = "no namespace pinned"
		engine = "no engine pinned"
	}
	return identity, namespace, engine
}

func (a *App) openApprovalModal() []Effect {
	if a.session != nil {
		a.sessionStatus = "Helper session already active for this view — press R to revoke before approving another target"
		a.dirty = true
		return nil
	}
	target := a.CaptureTarget()
	if err := target.Validate(); err != nil {
		a.sessionStatus = "No complete target selected — select a process, port, or container first"
		a.dirty = true
		return nil
	}
	scope, err := scopeRequestForTarget(target)
	if err != nil {
		a.sessionStatus = "No complete target selected — select a process, port, or container first"
		a.dirty = true
		return nil
	}
	identity, namespace, engine := a.approvalTargetDetails(target)
	ops := access.OperationsForKind(scope.Kind)
	a.approval = ApproveView{
		Open:       true,
		Phase:      ApprovalConfirming,
		Kind:       scope.Kind,
		Scope:      scope,
		Target:     target,
		Identity:   identity,
		Namespace:  namespace,
		Engine:     engine,
		Operations: append([]access.Operation(nil), ops...),
		OpLabel:    operationsLabel(ops),
		TTL:        ApprovalTTL,
		ViewGen:    a.viewGen,
	}
	a.sessionStatus = ""
	a.dirty = true
	return nil
}

func approvalErrorDetails(err error) (message, hint string) {
	if err == nil {
		return "", ""
	}
	switch access.ErrorCode(err) {
	case access.CodeHelperUnavailable:
		return "Helper unavailable — install process-manager-helper, then verify /etc/sudoers.d/process-manager", "Ask an administrator to install process-manager-helper and configure the no-argument sudoers rule."
	case access.CodeAccessDenied:
		return "Authorization denied — check sudo access and retry", "Run sudo -v in a terminal or ask an administrator to grant sudo access."
	case access.CodeHelperClosed:
		return "Helper closed before session opened — verify helper installation and sudoers configuration", "Verify /usr/libexec/process-manager/helper exists and /etc/sudoers.d/process-manager permits it."
	case access.CodeProtocolVersion:
		return "Helper protocol mismatch — reinstall matching process-manager and helper packages", "Install matching process-manager and process-manager-helper versions."
	case access.CodeInvalidParams:
		return "Approval rejected — the selected target scope is incomplete", "Refresh the view and select a complete process, port, or container target."
	default:
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "Approval cancelled or timed out", "Press a to try again."
		}
		return "Approval failed — check helper installation and /etc/sudoers.d/process-manager", "Install process-manager-helper and configure the sudoers rule, then retry."
	}
}

func (a *App) handleApprovalKey(ev KeyEvent) []Effect {
	if ev.Key == KeyCtrlC {
		a.closeAll("quit")
		return []Effect{QuitEffect{}}
	}
	switch a.approval.Phase {
	case ApprovalConfirming, ApprovalOpening, ApprovalFailed, ApprovalActive:
		switch ev.Key {
		case KeyEsc:
			if a.approval.Phase != ApprovalOpening {
				a.closeApprovalModal()
			}
			return nil
		case KeyEnter:
			if a.approval.Phase == ApprovalConfirming {
				return a.confirmApproval()
			}
			if a.approval.Phase == ApprovalFailed {
				return a.confirmApproval()
			}
			return nil
		case KeyRune:
			switch ev.Rune {
			case 'y', 'Y':
				if a.approval.Phase == ApprovalConfirming || a.approval.Phase == ApprovalFailed {
					return a.confirmApproval()
				}
			case 'n', 'N':
				if a.approval.Phase != ApprovalOpening {
					a.closeApprovalModal()
				}
			case 'q':
				a.closeAll("quit")
				return []Effect{QuitEffect{}}
			}
		}
	}
	return nil
}

func (a *App) closeApprovalModal() {
	a.approval.Open = false
	a.approval.Phase = ApprovalClosed
	a.approval.Error = ""
	a.approval.Hint = ""
	if strings.Contains(a.sessionStatus, "Helper") || strings.Contains(a.sessionStatus, "Approval") || strings.Contains(a.sessionStatus, "Authorization") {
		a.sessionStatus = ""
	}
	a.dirty = true
}

func (a *App) confirmApproval() []Effect {
	if a.approval.Phase == ApprovalOpening {
		return nil
	}
	if a.session != nil {
		a.closeApprovalModal()
		return nil
	}
	if a.launcher == nil {
		a.approval.Phase = ApprovalFailed
		a.approval.Error = "Helper unavailable — install process-manager-helper and configure /etc/sudoers.d/process-manager"
		a.approval.Hint = "Install the optional helper package or ask an administrator to configure /etc/sudoers.d/process-manager."
		a.sessionStatus = a.approval.Error
		a.dirty = true
		return nil
	}
	scope := a.approval.Scope
	if err := scope.Validate(); err != nil {
		a.approval.Phase = ApprovalFailed
		a.approval.Error = "Approval rejected — the selected target scope is incomplete"
		a.approval.Hint = "Refresh the view and select a complete target."
		a.dirty = true
		return nil
	}
	a.approval.Phase = ApprovalOpening
	a.dirty = true

	var suspend access.SuspendFunc
	if a.suspend != nil {
		suspend = access.SuspendFunc(a.suspend)
	}
	client, err := a.launcher.Open(context.Background(), scope, suspend)
	if err != nil {
		msg, hint := approvalErrorDetails(err)
		a.approval.Phase = ApprovalFailed
		a.approval.Error = msg
		a.approval.Hint = hint
		a.sessionStatus = msg
		a.dirty = true
		return nil
	}
	if client == nil {
		a.approval.Phase = ApprovalFailed
		a.approval.Error = "Approval failed — helper did not return a session"
		a.approval.Hint = "Verify helper installation and sudoers configuration."
		a.dirty = true
		return nil
	}
	grant, ok := client.Grant()
	if !ok || grant.Session == "" || grant.Kind != scope.Kind || grant.ExpiresAt.IsZero() {
		_ = client.Close()
		a.approval.Phase = ApprovalFailed
		a.approval.Error = "Approval failed — invalid helper grant"
		a.approval.Hint = "Reinstall matching process-manager and helper versions."
		a.dirty = true
		return nil
	}
	now := a.now
	if now.IsZero() {
		now = a.nowTime()
	}
	sess := &helperSession{
		client:        client,
		grant:         grant,
		scope:         scope,
		kind:          scope.Kind,
		gen:           a.viewGen,
		view:          a.lens,
		key:           a.sessionKey(),
		openedAt:      now,
		lastRefresh:   now,
		lastHeartbeat: now,
		expiresAt:     grant.ExpiresAt,
	}
	a.session = sess
	a.sessionReason = ""
	a.sessionStatus = ""
	a.approval.Open = false
	a.approval.Phase = ApprovalActive
	a.approval.ExpiresAt = grant.ExpiresAt
	a.approval.Error = ""
	a.approval.Hint = ""
	a.clearHelperOverlay()
	sess.pendingFetch = true
	a.dirty = true
	return []Effect{SessionRefreshEffect{Generation: sess.gen}}
}

// renderApproval renders the approval confirmation/failure modal into dst.
func (a *App) renderApproval(dst *Surface) {
	w, h := dst.Size()
	if w <= 0 || h <= 0 {
		return
	}
	theme := a.theme
	dst.Clear(theme.Text)
	line := 0
	draw := func(text string, style Style, maxLines int) {
		if line >= h-1 {
			return
		}
		remaining := h - 1 - line
		if maxLines > remaining {
			maxLines = remaining
		}
		used := drawWrapped(dst, 0, line, w, maxLines, text, style)
		if used < 1 {
			used = 1
		}
		line += used
	}
	draw(" Helper approval · read-only metadata-only scope", theme.Accent, 2)
	draw(" Target: "+a.approval.Identity, theme.Text, 2)
	scopeLine := fmt.Sprintf(" Scope: %s · namespace: %s", a.approval.Kind, a.approval.Namespace)
	draw(scopeLine, theme.Text, 2)
	draw(" Engine: "+a.approval.Engine, theme.Text, 2)
	draw(" Allowed operations: "+a.approval.OpLabel, theme.Label, 3)
	draw(" Read-only metadata-only scope; no payload capture.", theme.Warning, 1)
	draw(" No signals, no writes, no Docker mutations.", theme.Warning, 1)

	draw(" Session TTL: 30m (30 minutes) · ends on navigation, selection change, revoke R, expiry, or helper disconnect", theme.Muted, 2)
	draw(" This helper session is scoped only to the confirmed target and is never re-authorized automatically.", theme.Muted, 2)
	if a.approval.Phase == ApprovalFailed && a.approval.Error != "" {
		draw(" Approval failed: "+a.approval.Error, theme.Warning, 3)
		if a.approval.Hint != "" {
			draw(" Next step: "+a.approval.Hint, theme.Warning, 3)
		}
	}
	if a.approval.Phase == ApprovalOpening {
		draw(" Opening helper session (TUI suspended for sudo verification)...", theme.Label, 1)
	}
	if line < h-1 {
		dst.Fill(0, h-1, w, 1, " ", theme.Muted)
	}
	footer := " Enter/y approve · Esc/n deny and cancel · q quit"
	if a.approval.Phase == ApprovalFailed {
		footer = " Enter retry · Esc close · q quit"
	}
	dst.PutText(0, h-1, w, footer, theme.Muted)
}

func (a *App) sessionBadge() string {
	if a.session == nil {
		if a.sessionReason != "" {
			return " Restricted — press a (" + a.sessionReason + ")"
		}
		return ""
	}
	remaining := a.session.expiresAt.Sub(a.now)
	if remaining < 0 {
		remaining = 0
	}
	return fmt.Sprintf(" Helper %s session active · expires in %s · R revoke", a.session.kind, FormatUptime(remaining))
}

func (a *App) activeSessionForCurrentView() bool {
	if a.session == nil {
		return false
	}
	if a.session.gen != a.viewGen || a.sessionKey() != a.session.key {
		return false
	}
	return true
}

// SessionActive reports whether a helper session is currently active.
func (a *App) SessionActive() bool { return a.activeSessionForCurrentView() }

// SessionGrant returns the active session grant copy.
func (a *App) SessionGrant() (access.ScopeGrant, bool) {
	if !a.activeSessionForCurrentView() {
		return access.ScopeGrant{}, false
	}
	g := a.session.grant
	g.Operations = append([]access.Operation(nil), g.Operations...)
	return g, true
}

// SessionReason returns the reason the last session ended, if any.
func (a *App) SessionReason() string { return a.sessionReason }

// ViewGeneration returns the monotonic view generation used to reject stale
// helper results after navigation, selection change, revoke, or expiry.
func (a *App) ViewGeneration() uint64 { return a.viewGen }

// Approval returns a copy of the approval modal state.
func (a *App) Approval() ApproveView {
	v := a.approval
	v.Operations = append([]access.Operation(nil), a.approval.Operations...)
	return v
}

// sessionKey identifies the current target/view; helper sessions are bound to
// this key and generation and are revoked when either changes.
func (a *App) sessionKey() string {
	if a.containerOpen {
		return fmt.Sprintf("container:%s", strings.ToLower(a.containerOpenID))
	}
	if a.lens == collector.ViewPorts {
		if a.hasSelectedSocket {
			return fmt.Sprintf("port:%v", a.selectedSocket)
		}
		return "port:none"
	}
	id := a.selected
	if id.IsZero() {
		return "process:none"
	}
	return fmt.Sprintf("process:%s:%d:%d", id.BootID, id.PID, id.StartTicks)
}
