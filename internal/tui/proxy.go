package tui

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/proxy"
)

func (a *App) refreshProxyEvidence() {
	settings := []model.ProxySetting(nil)
	if a.helperValid() && a.helperProxy != nil && (a.helperProxyTarget.IsZero() || a.helperProxyTarget == a.selected) {
		settings = a.helperProxy.Settings
	} else if a.haveProxyEnv && a.proxyEnvFor == a.selected {
		settings = a.proxyEnv.Settings
	}
	snap := a.sockets
	if !a.haveSockets {
		snap.State = model.Waiting
		snap.Reason = "sockets not sampled"
	}
	if a.proxyResolveEnabled && a.proxyResolver != nil {
		a.proxyEvidence = proxy.EvidenceWithResolver(context.Background(), settings, snap, a.proxyKnown, a.proxyResolver, proxy.DefaultResolveTimeout)
	} else {
		a.proxyEvidence = proxy.Evidence(settings, snap, a.proxyKnown)
	}
}

// SetKnownProxyEndpoints sets the operator-supplied proxy endpoints and
// recomputes observed endpoint evidence without performing DNS resolution.
func (a *App) SetKnownProxyEndpoints(known []proxy.KnownEndpoint) {
	a.proxyKnown = append([]proxy.KnownEndpoint(nil), known...)
	a.proxyResolveEnabled = false
	a.refreshProxyEvidence()
	a.dirty = true
}

// KnownProxyEndpoints returns a copy of operator-supplied endpoints.
func (a *App) KnownProxyEndpoints() []proxy.KnownEndpoint {
	return append([]proxy.KnownEndpoint(nil), a.proxyKnown...)
}

// ProxyEvidence returns the current proxy evidence, separating launch
// settings from observed endpoint evidence.
func (a *App) ProxyEvidence() model.ProxyEvidence {
	return a.proxyEvidence
}

// ResolveProxyEndpoints performs explicit hostname resolution for known proxy
// endpoints with a bounded timeout and labels resolved observations. It is
// never called implicitly by polling updates.
func (a *App) ResolveProxyEndpoints(ctx context.Context) model.ProxyEvidence {
	if ctx == nil {
		ctx = context.Background()
	}
	resolver := a.proxyResolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	a.proxyResolveEnabled = true
	settings := []model.ProxySetting(nil)
	if a.haveProxyEnv && a.proxyEnvFor == a.selected {
		settings = a.proxyEnv.Settings
	}
	snap := a.sockets
	if !a.haveSockets {
		snap.State = model.Waiting
		snap.Reason = "sockets not sampled"
	}
	a.proxyEvidence = proxy.EvidenceWithResolver(ctx, settings, snap, a.proxyKnown, resolver, proxy.DefaultResolveTimeout)
	a.dirty = true
	return a.proxyEvidence
}

func displayProxyInput(raw string) string {
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "@") || strings.ContainsAny(raw, "\x00\r\n\t") {
		return "<redacted>"
	}
	if len(raw) > 120 {
		return raw[:120]
	}
	return raw
}

func parseProxyEndpointInput(raw string) (proxy.KnownEndpoint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 300 {
		return proxy.KnownEndpoint{}, fmt.Errorf("endpoint host:port required")
	}
	if strings.ContainsAny(raw, "@\x00\r\n\t /\\") {
		return proxy.KnownEndpoint{}, fmt.Errorf("invalid endpoint")
	}
	host, portText, err := net.SplitHostPort(raw)
	if err != nil {
		return proxy.KnownEndpoint{}, fmt.Errorf("use host:port")
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return proxy.KnownEndpoint{}, fmt.Errorf("port must be 1-65535")
	}
	if host != "" {
		if strings.ContainsAny(host, "@\x00\r\n\t /\\") {
			return proxy.KnownEndpoint{}, fmt.Errorf("invalid endpoint host")
		}
	}
	return proxy.KnownEndpoint{Host: host, Port: uint16(port)}, nil
}

func (a *App) renderProxyTab(dst *Surface, x, y, w, h int, proc model.Process) {
	if h <= 0 {
		return
	}
	line := 0
	theme := a.theme
	draw := func(text string, style Style, maxLines int) {
		if line >= h {
			return
		}
		remaining := h - line
		if maxLines > remaining {
			maxLines = remaining
		}
		used := drawWrapped(dst, x, y+line, w, maxLines, text, style)
		if used < 1 {
			used = 1
		}
		line += used
	}

	// Launch settings from the process environment, always sanitized again
	// before display so credentials never reach the screen.
	launchStyle := theme.Label
	draw("Launch settings (process environment)", launchStyle, 1)
	if env, haveEnv := a.effectiveProxyEnv(proc); haveEnv {
		if env.State == model.Denied || env.State == model.Unavailable || env.State == model.Stale || env.State == model.Incomplete {
			draw("  "+restrictedStateLabel(env.State, env.Reason), theme.Warning, 2)
		}
		settings := proxy.SanitizeSettings(env.Settings)
		if len(settings) == 0 {
			if env.State == model.Measured {
				draw("  none visible", theme.Muted, 1)
			}
		} else {
			for _, s := range settings {
				text := fmt.Sprintf("  %s = %s", s.Key, s.Display)
				if s.State != model.Measured && s.State != model.Incomplete {
					text += " [" + AbsentLabel(s.State, s.Reason) + "]"
				} else if s.State == model.Incomplete && s.Reason != "" {
					text += " [" + s.Reason + "]"
				}
				draw(text, theme.Text, 2)
			}
		}
	} else {
		draw("  loading...", theme.Muted, 1)
	}
	if a.launcher != nil && !a.SessionActive() {
		draw(" Restricted — press a (helper approval needed for proxy environment)", theme.Warning, 2)
	}

	// Observed endpoint connections are distinct from launch configuration.
	if line < h {
		line++
	}
	draw("Observed endpoint evidence", theme.Label, 1)
	ev := a.proxyEvidence
	if ev.State != model.Measured {
		draw("  "+restrictedStateLabel(ev.State, ev.Reason), theme.Warning, 2)
	} else if ev.Reason != "" {
		draw("  "+ev.Reason, theme.Muted, 2)
	}
	if len(a.proxyKnown) == 0 {
		draw("  No known proxy endpoint — press e to enter host:port", theme.Muted, 2)
	}
	for _, ep := range ev.Endpoints {
		text := fmt.Sprintf("  Endpoint %s · protocol %s", ep.Endpoint, strings.TrimPrefix(ep.Protocol, "protocol "))
		if ep.State != model.Measured {
			text += " · " + restrictedStateLabel(ep.State, ep.Reason)
		} else if ep.Reason != "" {
			text += " · " + ep.Reason
		} else {
			text += " · no observed listener or peer"
		}
		if ep.Resolved {
			text += " · resolved by explicit action"
		} else if ep.Reason != "" && strings.Contains(strings.ToLower(ep.Reason), "hostname") {
			text += " · press d to resolve"
		}
		if ep.Listener != nil {
			text += " · local listener " + a.socketSummary(*ep.Listener)
		}
		draw(text, theme.Text, 3)
	}
	for _, ob := range ev.Observed {
		parts := []string{
			"Observed " + ob.Endpoint,
			"protocol " + strings.TrimPrefix(ob.Protocol, "protocol "),
		}
		if ob.Peer.Addr().IsValid() && ob.Peer.Port() != 0 {
			parts = append(parts, "peer "+ob.Peer.String())
		}
		if ob.Listener != nil {
			parts = append(parts, "listener "+a.socketSummary(*ob.Listener))
		} else {
			parts = append(parts, "listener not visible")
		}
		if ob.Resolved {
			parts = append(parts, "resolved")
		}
		draw("  "+strings.Join(parts, " · "), theme.Text, 2)
	}
	draw("Routing: request-level routing unknown (endpoint evidence only)", theme.Muted, 2)
}

func (a *App) socketSummary(id model.SocketID) string {
	for _, sock := range a.sockets.Sockets {
		if sock.ID == id {
			return fmt.Sprintf("%s %s %s", sock.ID.Local.String(), sock.ID.Transport, sock.State.String())
		}
	}
	return fmt.Sprintf("%s %s", id.Local.String(), id.Transport)
}
