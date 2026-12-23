package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

// ProtocolUnknown is the explicit label used when only endpoint/port evidence
// exists and no application protocol has been demonstrated.
const ProtocolUnknown = "protocol unknown"

// DefaultResolveTimeout bounds explicit hostname resolution.
const DefaultResolveTimeout = 2 * time.Second

// KnownEndpoint is an operator-supplied proxy endpoint to associate with
// visible local listeners or observed peer connections.
type KnownEndpoint struct {
	Host      string
	Port      uint16
	Protocol  string // explicit protocol label; empty stays ProtocolUnknown
	Transport model.Transport
}

// ProxyEndpoint is an alias for KnownEndpoint.
type ProxyEndpoint = KnownEndpoint

// Endpoint is an alias for KnownEndpoint.
type Endpoint = KnownEndpoint

// KnownProxyEndpoint is an alias for KnownEndpoint.
type KnownProxyEndpoint = KnownEndpoint

// HostResolver resolves hostnames only when explicitly invoked by the user.
type HostResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// HostResolverFunc adapts a function to HostResolver.
type HostResolverFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

// LookupNetIP implements HostResolver.
func (f HostResolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

// Evidence builds proxy evidence without performing DNS resolution. Hostnames
// remain explicitly unresolved; use EvidenceWithResolver after an explicit
// operator action to resolve them with a bounded timeout.
func Evidence(settings []model.ProxySetting, sockets model.SocketSnapshot, known any) model.ProxyEvidence {
	return EvidenceWithResolver(context.Background(), settings, sockets, known, nil, 0)
}

// EvidenceWithResolver builds proxy evidence and resolves hostname endpoints
// only when resolver is non-nil, with a bounded timeout and explicit resolved
// labels. Launch settings are always sanitized so credentials are never stored
// or displayed.
func EvidenceWithResolver(ctx context.Context, settings []model.ProxySetting, sockets model.SocketSnapshot, knownInput any, resolver HostResolver, timeout time.Duration) model.ProxyEvidence {
	if ctx == nil {
		ctx = context.Background()
	}
	known := normalizeKnownEndpoints(knownInput)
	if timeout <= 0 {
		timeout = DefaultResolveTimeout
	}
	ev := model.ProxyEvidence{State: model.Measured}
	ev.LaunchSettings = sanitizeSettings(settings)

	if sockets.State == model.Denied || sockets.State == model.Unavailable {
		state := sockets.State
		reason := sockets.Reason
		if reason == "" {
			reason = "socket evidence unavailable"
		}
		ev.State = state
		ev.Reason = reason
		for _, knownEp := range known {
			ev.Endpoints = append(ev.Endpoints, model.ProxyEndpointEvidence{
				Endpoint: endpointDisplay(knownEp.Host, knownEp.Port),
				Protocol: protocolLabel(knownEp.Protocol),
				State:    state,
				Reason:   "socket evidence: " + reason,
			})
		}
		return ev
	}

	var issueReasons []string
	addIssue := func(reason string) {
		if reason == "" {
			return
		}
		for _, existing := range issueReasons {
			if existing == reason {
				return
			}
		}
		issueReasons = append(issueReasons, reason)
	}

	seenObs := make(map[string]bool)
	resolveCache := make(map[string]resolveResult)
	nowAt := sockets.ObservedAt

	for _, knownEp := range known {
		protocol := protocolLabel(knownEp.Protocol)
		display := endpointDisplay(knownEp.Host, knownEp.Port)
		epEv := model.ProxyEndpointEvidence{
			Endpoint: display,
			Protocol: protocol,
			State:    model.Measured,
		}
		if knownEp.Port == 0 || !validEndpointHost(knownEp.Host) {
			epEv.State = model.Incomplete
			epEv.Reason = "invalid proxy endpoint"
			addIssue(epEv.Reason)
			ev.Endpoints = append(ev.Endpoints, epEv)
			continue
		}
		target, resolveNote, resolved := resolveEndpointTarget(ctx, knownEp.Host, resolver, timeout, resolveCache)
		if target.state != model.Measured {
			epEv.State = target.state
			epEv.Reason = target.reason
			epEv.Resolved = resolved
			addIssue(target.reason)
			ev.Endpoints = append(ev.Endpoints, epEv)
			continue
		}
		if resolveNote != "" {
			epEv.Resolved = true
		}
		epEv.Resolved = resolved

		if sockets.State == model.Denied || sockets.State == model.Unavailable {
			epEv.State = sockets.State
			epEv.Reason = "socket evidence: " + sockets.Reason
			ev.Endpoints = append(ev.Endpoints, epEv)
			continue
		}

		socketsCopy := append([]model.Socket(nil), sockets.Sockets...)
		sort.SliceStable(socketsCopy, func(i, j int) bool {
			return socketIDOrder(socketsCopy[i].ID, socketsCopy[j].ID) < 0
		})

		var listeners []model.Socket
		var peers []model.Socket
		for _, sock := range socketsCopy {
			if knownEp.Transport.Valid() && sock.ID.Transport != knownEp.Transport {
				continue
			}
			if sock.ID.Local.Port() != knownEp.Port {
				continue
			}
			if sock.ID.Transport == model.TransportUDP && sock.State == model.SocketUnconnected && sock.ID.Remote.Port() == 0 {
				// unconnected UDP bound socket is a visible local endpoint.
			}
			if isLocalListener(sock) && target.matchesLocal(sock.ID.Local.Addr()) {
				listeners = append(listeners, sock)
			}
		}
		// Also consider UDP bound sockets whose Local.Port matches even if state
		// is not exactly Unconnected but has no peer.
		for _, sock := range socketsCopy {
			if knownEp.Transport.Valid() && sock.ID.Transport != knownEp.Transport {
				continue
			}
			if sock.ID.Transport != model.TransportUDP {
				continue
			}
			if sock.ID.Local.Port() == knownEp.Port && sock.ID.Remote.Port() == 0 && sock.State != model.SocketUnconnected && sock.ID.Remote.Addr().IsUnspecified() && target.matchesLocal(sock.ID.Local.Addr()) {
				listeners = append(listeners, sock)
			}
		}
		listeners = dedupSockets(listeners)

		for _, sock := range socketsCopy {
			if knownEp.Transport.Valid() && sock.ID.Transport != knownEp.Transport {
				continue
			}
			if sock.ID.Transport == model.TransportUDP && (sock.ID.Remote.Port() == 0 || sock.State == model.SocketUnconnected) {
				continue
			}
			remote := sock.ID.Remote
			if !remote.IsValid() || remote.Port() == 0 || remote.Addr().IsUnspecified() {
				continue
			}
			if remote.Port() != knownEp.Port {
				continue
			}
			if target.wildcard {
				continue
			}
			if target.matchesTarget(remote.Addr()) {
				peers = append(peers, sock)
			}
		}
		peers = dedupSockets(peers)

		var firstListener *model.SocketID
		if len(listeners) > 0 {
			id := listeners[0].ID
			firstListener = &id
			epEv.Listener = firstListener
			for _, sock := range listeners {
				listenerID := sock.ID
				obs := model.ProxyObservation{
					SocketID: sock.ID,
					Peer:     zeroPortToZero(sock.ID.Remote),
					Matched:  target.matchedAddrPort(knownEp.Port),
					Listener: &listenerID,
					Protocol: protocol,
					At:       nowAt,
					Endpoint: display,
					Resolved: resolved,
				}
				addObservation(&ev, seenObs, obs)
			}
		}
		for _, sock := range peers {
			epEv.ObservedPeers++
			obs := model.ProxyObservation{
				SocketID: sock.ID,
				Peer:     sock.ID.Remote,
				Matched:  target.matchedAddrPort(knownEp.Port),
				Listener: firstListener,
				Protocol: protocol,
				At:       nowAt,
				Endpoint: display,
				Resolved: resolved,
			}
			addObservation(&ev, seenObs, obs)
		}
		if len(listeners) == 0 && len(peers) == 0 {
			epEv.Reason = "no observed listener or peer"
		}
		ev.Endpoints = append(ev.Endpoints, epEv)
	}

	if sockets.State != model.Measured {
		ev.State = sockets.State
		if sockets.Reason != "" {
			ev.Reason = sockets.Reason + "; request routing unknown"
		} else {
			ev.Reason = "socket evidence not measured; request routing unknown"
		}
		return ev
	}
	if len(issueReasons) > 0 {
		ev.State = model.Incomplete
		ev.Reason = strings.Join(issueReasons, "; ") + "; request routing unknown"
		return ev
	}
	ev.State = model.Measured
	switch {
	case len(known) > 0:
		ev.Reason = "observed endpoint evidence only; request routing unknown"
	case len(ev.LaunchSettings) > 0:
		ev.Reason = "launch settings only; request routing unknown"
	default:
		ev.Reason = "no proxy endpoint evidence; request routing unknown"
	}
	return ev
}

func addObservation(ev *model.ProxyEvidence, seen map[string]bool, obs model.ProxyObservation) {
	key := observationKey(obs)
	if seen[key] {
		return
	}
	seen[key] = true
	ev.Observed = append(ev.Observed, obs)
}

func observationKey(obs model.ProxyObservation) string {
	id := obs.SocketID
	listener := ""
	if obs.Listener != nil {
		l := *obs.Listener
		listener = fmt.Sprintf("%d/%d/%s/%s/%d/%d", l.NetNSInode, l.Family, l.Transport, l.Local, l.Inode, l.Cookie)
	}
	return fmt.Sprintf("%d/%d/%s/%s/%s/%d/%d|%s|%s|%v|%v", id.NetNSInode, id.Family, id.Transport, id.Local, id.Remote, id.Inode, id.Cookie, obs.Matched, obs.Endpoint, obs.Listener != nil, listener)
}

func socketIDOrder(a, b model.SocketID) int {
	switch {
	case a.NetNSInode != b.NetNSInode:
		if a.NetNSInode < b.NetNSInode {
			return -1
		}
		return 1
	case a.Family != b.Family:
		if a.Family < b.Family {
			return -1
		}
		return 1
	case a.Transport != b.Transport:
		if a.Transport < b.Transport {
			return -1
		}
		return 1
	}
	if c := strings.Compare(a.Local.String(), b.Local.String()); c != 0 {
		return c
	}
	if c := strings.Compare(a.Remote.String(), b.Remote.String()); c != 0 {
		return c
	}
	switch {
	case a.Inode != b.Inode:
		if a.Inode < b.Inode {
			return -1
		}
		return 1
	case a.Cookie != b.Cookie:
		if a.Cookie < b.Cookie {
			return -1
		}
		return 1
	}
	return 0
}

func dedupSockets(in []model.Socket) []model.Socket {
	if len(in) < 2 {
		return in
	}
	seen := make(map[model.SocketID]bool, len(in))
	out := in[:0]
	for _, sock := range in {
		if seen[sock.ID] {
			continue
		}
		seen[sock.ID] = true
		out = append(out, sock)
	}
	return out
}

func zeroPortToZero(ap netip.AddrPort) netip.AddrPort {
	if ap.IsValid() && ap.Port() == 0 {
		return netip.AddrPort{}
	}
	return ap
}

func isLocalListener(sock model.Socket) bool {
	switch sock.ID.Transport {
	case model.TransportTCP:
		return sock.State == model.SocketListen
	case model.TransportUDP:
		if sock.ID.Remote.Port() != 0 {
			return false
		}
		return sock.State == model.SocketUnconnected || sock.State == model.SocketListen ||
			sock.State == model.SocketEstablished || sock.ID.Remote.Addr().IsUnspecified()
	default:
		return false
	}
}

func protocolLabel(requested string) string {
	p := strings.ToLower(strings.TrimSpace(requested))
	if p == "" {
		return ProtocolUnknown
	}
	if len(p) > 32 {
		return ProtocolUnknown
	}
	for _, r := range p {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return ProtocolUnknown
	}
	return p
}

type endpointTarget struct {
	wildcard bool
	addrs    []netip.Addr
	state    model.DataState
	reason   string
}

func (t endpointTarget) matchesLocal(addr netip.Addr) bool {
	if t.wildcard {
		return true
	}
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() {
		return true
	}
	for _, candidate := range t.addrs {
		if candidate.Unmap() == addr {
			return true
		}
	}
	return false
}

func (t endpointTarget) matchesTarget(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, candidate := range t.addrs {
		if candidate.Unmap() == addr {
			return true
		}
	}
	return false
}

func (t endpointTarget) matchedAddrPort(port uint16) netip.AddrPort {
	if len(t.addrs) > 0 && t.addrs[0].IsValid() && !t.addrs[0].IsUnspecified() {
		return netip.AddrPortFrom(t.addrs[0].Unmap(), port)
	}
	return netip.AddrPort{}
}

type resolveResult struct {
	target   endpointTarget
	resolved bool
	reason   string
	state    model.DataState
}

func resolveEndpointTarget(ctx context.Context, host string, resolver HostResolver, timeout time.Duration, cache map[string]resolveResult) (endpointTarget, string, bool) {
	if ctx.Err() != nil {
		return endpointTarget{state: model.Incomplete, reason: "cancelled"}, "", false
	}
	host = strings.TrimSpace(host)
	if host == "" || host == "*" {
		return endpointTarget{wildcard: true, state: model.Measured}, "", false
	}
	trimmed := strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if addr, err := netip.ParseAddr(trimmed); err == nil {
		if addr.IsUnspecified() {
			return endpointTarget{wildcard: true, addrs: []netip.Addr{addr}, state: model.Measured}, "", false
		}
		return endpointTarget{addrs: []netip.Addr{addr.Unmap()}, state: model.Measured}, "", false
	}
	if strings.EqualFold(host, "localhost") || strings.EqualFold(host, "local") {
		return endpointTarget{addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}, state: model.Measured}, "", false
	}
	if !validHostname(host) {
		return endpointTarget{state: model.Incomplete, reason: "invalid proxy endpoint"}, "", false
	}
	if resolver == nil {
		return endpointTarget{state: model.Incomplete, reason: "hostname requires explicit resolution"}, "", false
	}
	key := strings.ToLower(host)
	if cached, ok := cache[key]; ok {
		return cached.target, "", cached.resolved
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	addrs, err := resolver.LookupNetIP(callCtx, "ip", host)
	res := resolveResult{}
	if err != nil || len(addrs) == 0 {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			res.target = endpointTarget{state: model.Incomplete, reason: "hostname resolution timed out"}
		} else if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			res.target = endpointTarget{state: model.Incomplete, reason: "cancelled"}
		} else {
			res.target = endpointTarget{state: model.Incomplete, reason: "hostname resolution failed"}
		}
		cache[key] = res
		return res.target, "", false
	}
	unique := make(map[netip.Addr]bool, len(addrs))
	var clean []netip.Addr
	for _, addr := range addrs {
		addr = addr.Unmap()
		if !addr.IsValid() || unique[addr] {
			continue
		}
		unique[addr] = true
		clean = append(clean, addr)
	}
	if len(clean) == 0 {
		res.target = endpointTarget{state: model.Incomplete, reason: "hostname resolution failed"}
		cache[key] = res
		return res.target, "", false
	}
	sort.Slice(clean, func(i, j int) bool { return clean[i].String() < clean[j].String() })
	res.resolved = true
	res.target = endpointTarget{addrs: clean, state: model.Measured}
	cache[key] = res
	return res.target, "resolved", true
}

func validHostname(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		case c == '.' || c == '-':
		default:
			return false
		}
	}
	return true
}

func validEndpointHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || host == "*" || len(host) > 255 {
		return host == "" || host == "*"
	}
	if strings.ContainsAny(host, "@\x00\r\n\t /\\") {
		return false
	}
	trimmed := strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if _, err := netip.ParseAddr(trimmed); err == nil {
		return true
	}
	if strings.EqualFold(host, "localhost") || strings.EqualFold(host, "local") {
		return true
	}
	return validHostname(host)
}

func endpointDisplay(host string, port uint16) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ":" + strconv.Itoa(int(port))
	}
	if !validEndpointHost(host) {
		return "<invalid endpoint>"
	}
	trimmed := strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if addr, err := netip.ParseAddr(trimmed); err == nil && addr.Is6() {
		return "[" + trimmed + "]:" + strconv.Itoa(int(port))
	}
	return host + ":" + strconv.Itoa(int(port))
}

// SanitizeSettings returns a copy of launch proxy settings with credentials,
// query strings, fragments, and unsafe untrusted values removed.
func SanitizeSettings(settings []model.ProxySetting) []model.ProxySetting {
	return sanitizeSettings(settings)
}

func sanitizeSettings(settings []model.ProxySetting) []model.ProxySetting {
	out := make([]model.ProxySetting, 0, len(settings))
	for _, setting := range settings {
		key := strings.TrimSpace(setting.Key)
		if key == "" || len(key) > 64 || !safeKey(key) {
			continue
		}
		clean := model.ProxySetting{Key: key, State: setting.State, Reason: sanitizeReason(setting.Reason)}
		display := strings.TrimSpace(setting.Display)
		switch key {
		case "NO_PROXY", "no_proxy":
			clean.Display = sanitizeNoProxy(display)
			if clean.State == model.Measured && clean.Display == "" {
				clean.Display = ""
			}
		default:
			redacted := RedactURL(display)
			if redacted.Valid {
				clean.Display = redacted.Display
				if clean.State != model.Denied && clean.State != model.Unavailable && clean.State != model.Stale {
					clean.State = model.Measured
				}
				if clean.Reason != "" && !safeReason(clean.Reason) {
					clean.Reason = ""
				}
			} else {
				clean.Display = InvalidPlaceholder
				clean.State = model.Incomplete
				clean.Reason = "invalid proxy value"
			}
		}
		out = append(out, clean)
	}
	return out
}

func safeKey(key string) bool {
	for _, r := range key {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			continue
		}
		return false
	}
	return true
}

func sanitizeNoProxy(value string) string {
	if value == "" {
		return ""
	}
	parts := strings.Split(value, ",")
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if strings.Contains(part, "@") || strings.ContainsAny(part, "\x00\r\n\t") || strings.Contains(part, "://") {
			part = "<redacted>"
		}
		parts[i] = part
	}
	return strings.Join(parts, ",")
}

func sanitizeReason(reason string) string {
	if reason == "" {
		return ""
	}
	if !safeReason(reason) {
		return ""
	}
	if len(reason) > 120 {
		reason = reason[:120]
	}
	return reason
}

func safeReason(reason string) bool {
	if strings.ContainsAny(reason, "@\x00\r\n\t") {
		return false
	}
	if strings.Contains(reason, "://") {
		return false
	}
	if strings.Contains(strings.ToLower(reason), "secret") || strings.Contains(strings.ToLower(reason), "pass") {
		return false
	}
	return true
}

func normalizeKnownEndpoints(in any) []KnownEndpoint {
	switch v := in.(type) {
	case nil:
		return nil
	case []KnownEndpoint:
		return append([]KnownEndpoint(nil), v...)
	case KnownEndpoint:
		return []KnownEndpoint{v}
	case []model.LocalEndpoint:
		out := make([]KnownEndpoint, 0, len(v))
		for _, ep := range v {
			out = append(out, KnownEndpoint{
				Host:      ep.Addr.String(),
				Port:      ep.Port,
				Transport: ep.Transport,
			})
		}
		return out
	case []model.ProxyURL:
		out := make([]KnownEndpoint, 0, len(v))
		for _, u := range v {
			host, port, ok := splitHostPortLoose(u.Host)
			if !ok {
				continue
			}
			out = append(out, KnownEndpoint{Host: host, Port: port})
		}
		return out
	case []string:
		out := make([]KnownEndpoint, 0, len(v))
		for _, raw := range v {
			host, port, ok := splitHostPortLoose(raw)
			if !ok {
				continue
			}
			out = append(out, KnownEndpoint{Host: host, Port: port})
		}
		return out
	case []netip.AddrPort:
		out := make([]KnownEndpoint, 0, len(v))
		for _, ap := range v {
			if !ap.IsValid() {
				continue
			}
			out = append(out, KnownEndpoint{Host: ap.Addr().String(), Port: ap.Port()})
		}
		return out
	default:
		return nil
	}
}

func splitHostPortLoose(raw string) (string, uint16, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "@\x00\r\n\t /\\") {
		return "", 0, false
	}
	idx := strings.LastIndex(raw, ":")
	if idx <= 0 || idx == len(raw)-1 {
		return "", 0, false
	}
	host := strings.TrimPrefix(strings.TrimSuffix(raw[:idx], "]"), "[")
	portText := raw[idx+1:]
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return "", 0, false
	}
	return host, uint16(port), true
}
