package model

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Transport is a supported transport protocol.
type Transport string

const (
	TransportTCP Transport = "tcp"
	TransportUDP Transport = "udp"
)

// Valid reports whether t is a supported transport.
func (t Transport) Valid() bool {
	return t == TransportTCP || t == TransportUDP
}

// String returns the transport label.
func (t Transport) String() string {
	return string(t)
}

// AddressFamily identifies the network address family of a socket.
type AddressFamily uint8

const (
	AddressFamilyUnknown AddressFamily = iota
	AddressFamilyIPv4
	AddressFamilyIPv6
)

// String returns a stable address-family label.
func (f AddressFamily) String() string {
	switch f {
	case AddressFamilyIPv4:
		return "ipv4"
	case AddressFamilyIPv6:
		return "ipv6"
	default:
		return "unknown"
	}
}

// SocketState is a normalized socket state label.
type SocketState string

const (
	SocketListen      SocketState = "LISTEN"
	SocketEstablished SocketState = "ESTABLISHED"
	SocketSynSent     SocketState = "SYN_SENT"
	SocketSynRecv     SocketState = "SYN_RECV"
	SocketFinWait1    SocketState = "FIN_WAIT1"
	SocketFinWait2    SocketState = "FIN_WAIT2"
	SocketTimeWait    SocketState = "TIME_WAIT"
	SocketClose       SocketState = "CLOSE"
	SocketCloseWait   SocketState = "CLOSE_WAIT"
	SocketLastAck     SocketState = "LAST_ACK"
	SocketClosing     SocketState = "CLOSING"
	SocketUnconnected SocketState = "UNCONNECTED"
	SocketUnknown     SocketState = "UNKNOWN"
)

// String returns the stable socket state label.
func (s SocketState) String() string {
	if s == "" {
		return string(SocketUnknown)
	}
	return string(s)
}

// SocketID is the comparable identity of a visible socket.
type SocketID struct {
	NetNSInode uint64
	Family     AddressFamily
	Transport  Transport
	Local      netip.AddrPort
	Remote     netip.AddrPort
	Inode      uint64
	Cookie     uint64
}

// MarshalText encodes the socket identity as a stable map key for JSON wire
// responses (OwnerMap).
func (id SocketID) MarshalText() ([]byte, error) {
	local, remote := "", ""
	if id.Local.IsValid() {
		local = id.Local.String()
	}
	if id.Remote.IsValid() {
		remote = id.Remote.String()
	}
	text := fmt.Sprintf("%d|%d|%s|%s|%s|%d|%d",
		id.NetNSInode, id.Family, id.Transport, local, remote, id.Inode, id.Cookie)
	return []byte(text), nil
}

// UnmarshalText decodes a SocketID encoded by MarshalText.
func (id *SocketID) UnmarshalText(text []byte) error {
	parts := strings.Split(string(text), "|")
	if len(parts) != 7 {
		return fmt.Errorf("invalid socket id")
	}
	netns, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return fmt.Errorf("invalid socket id: %v", err)
	}
	family, err := strconv.ParseUint(parts[1], 10, 8)
	if err != nil {
		return fmt.Errorf("invalid socket id: %v", err)
	}
	transport := Transport(parts[2])
	if !transport.Valid() {
		return fmt.Errorf("invalid socket id")
	}
	var local, remote netip.AddrPort
	if parts[3] != "" {
		local, err = netip.ParseAddrPort(parts[3])
		if err != nil {
			return fmt.Errorf("invalid socket id")
		}
	}
	if parts[4] != "" {
		remote, err = netip.ParseAddrPort(parts[4])
		if err != nil {
			return fmt.Errorf("invalid socket id")
		}
	}
	inode, err := strconv.ParseUint(parts[5], 10, 64)
	if err != nil {
		return fmt.Errorf("invalid socket id")
	}
	cookie, err := strconv.ParseUint(parts[6], 10, 64)
	if err != nil {
		return fmt.Errorf("invalid socket id")
	}
	*id = SocketID{
		NetNSInode: netns,
		Family:     AddressFamily(family),
		Transport:  transport,
		Local:      local,
		Remote:     remote,
		Inode:      inode,
		Cookie:     cookie,
	}
	return nil
}

// Socket is one row in a socket snapshot.
type Socket struct {
	ID            SocketID
	State         SocketState
	UID           uint32
	Owners        []ProcessID
	BytesAcked    Reading[uint64] // cumulative tcpi_bytes_acked (TCP only)
	BytesReceived Reading[uint64] // cumulative tcpi_bytes_received (TCP only)
}

// SocketSnapshot is a point-in-time socket table.
type SocketSnapshot struct {
	State      DataState
	Reason     string
	ObservedAt time.Time
	Age        time.Duration
	NetNSInode uint64
	Sockets    []Socket
}

// OwnerMap maps a socket identity to all visible owning process instances.
// Absence of a key represents an unowned socket, not a zero owner.
type OwnerMap map[SocketID][]ProcessID

// SocketRate is the estimated per-socket traffic rate. Values are bytes per
// second over the Reading.Window.
type SocketRate struct {
	State    DataState
	Reason   string
	Sent     Reading[uint64]
	Received Reading[uint64]
	Shared   bool
	Owners   []ProcessID
}

// RateSnapshot is a set of TCP rate estimates for one observation window.
type RateSnapshot struct {
	State      DataState
	Reason     string
	ObservedAt time.Time
	Age        time.Duration
	Window     time.Duration
	Rates      map[SocketID]SocketRate
}

// LocalEndpoint is a local transport address binding.
type LocalEndpoint struct {
	Transport Transport
	Addr      netip.Addr
	Port      uint16
}

// AddrPort returns the endpoint as a netip.AddrPort, or the zero value when
// the address is invalid.
func (e LocalEndpoint) AddrPort() netip.AddrPort {
	if !e.Addr.IsValid() {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(e.Addr, e.Port)
}

// BindingAttribution describes how confidently a published port maps to a
// backend process.
type BindingAttribution string

const (
	AttributionUnknown           BindingAttribution = "unknown"
	AttributionObserved          BindingAttribution = "observed"
	AttributionRestricted        BindingAttribution = "restricted"
	AttributionRootlessForwarder BindingAttribution = "rootless_forwarder"
	AttributionHostNetwork       BindingAttribution = "host_network"
)

// PortBinding joins a published host endpoint to a container port.
type PortBinding struct {
	Local         LocalEndpoint
	ContainerPort uint16
	ContainerID   string
	ContainerName string
	Engine        DockerEngine
	State         DataState
	Reason        string
	Backend       *ProcessID
	Attribution   BindingAttribution
}

// ProxySetting is a redacted launch-environment proxy setting.
type ProxySetting struct {
	Key     string
	Display string
	State   DataState
	Reason  string
}

// ProxyURL is a redacted proxy URL without credentials, query, or fragment.
type ProxyURL struct {
	Display string
	Scheme  string
	Host    string
	Valid   bool
}

// ProxyObservation records observed socket evidence for a known proxy address.
type ProxyObservation struct {
	SocketID SocketID
	Peer     netip.AddrPort
	Matched  netip.AddrPort
	Listener *SocketID
	Protocol string
	At       time.Time
	Endpoint string // safe operator-supplied endpoint label
	Resolved bool   // true only after explicit hostname resolution
	Reason   string
}

// ProxyEndpointEvidence summarizes evidence for one operator-known endpoint.
type ProxyEndpointEvidence struct {
	Endpoint      string
	Protocol      string
	State         DataState
	Reason        string
	Resolved      bool
	Listener      *SocketID
	ObservedPeers int
}

// ProxyEvidence separates launch settings from observed endpoint evidence.
type ProxyEvidence struct {
	State          DataState
	Reason         string
	LaunchSettings []ProxySetting
	Observed       []ProxyObservation
	Endpoints      []ProxyEndpointEvidence
}

// ProxyEnvReading is the redacted proxy environment for a pinned process.
type ProxyEnvReading struct {
	State      DataState
	Reason     string
	ObservedAt time.Time
	Age        time.Duration
	Settings   []ProxySetting
}

// PortScope pins a network namespace, local bind endpoint, and transport(s).
type PortScope struct {
	NetNSInode uint64      `json:"netns_inode"`
	Protocols  []Transport `json:"protocols"`
	LocalPort  uint16      `json:"local_port"`
	BindAddr   netip.Addr  `json:"bind_addr"`
}

// Validate checks that the port scope has a complete pinned target.
func (s PortScope) Validate() error {
	if s.NetNSInode == 0 {
		return fmt.Errorf("port scope: missing network namespace inode")
	}
	if s.LocalPort == 0 {
		return fmt.Errorf("port scope: local port must be positive")
	}
	if !s.BindAddr.IsValid() || s.BindAddr.Zone() != "" {
		return fmt.Errorf("port scope: invalid bind address")
	}
	if len(s.Protocols) == 0 {
		return fmt.Errorf("port scope: at least one transport is required")
	}
	seen := make(map[Transport]bool, len(s.Protocols))
	for _, protocol := range s.Protocols {
		if !protocol.Valid() {
			return fmt.Errorf("port scope: unsupported transport")
		}
		if seen[protocol] {
			return fmt.Errorf("port scope: duplicate transport")
		}
		seen[protocol] = true
	}
	return nil
}

// CaptureTargetKind identifies which capture target field is populated.
type CaptureTargetKind string

const (
	CaptureTargetProcess   CaptureTargetKind = "process"
	CaptureTargetPort      CaptureTargetKind = "port"
	CaptureTargetContainer CaptureTargetKind = "container"
)

// CaptureTarget identifies exactly one process, local port, or container.
type CaptureTarget struct {
	Process   *ProcessID
	Port      *PortScope
	Container *ContainerScope
}

// Kind returns the populated target kind, or an empty value when the target
// does not contain exactly one field.
func (t CaptureTarget) Kind() CaptureTargetKind {
	switch {
	case t.Process != nil && t.Port == nil && t.Container == nil:
		return CaptureTargetProcess
	case t.Port != nil && t.Process == nil && t.Container == nil:
		return CaptureTargetPort
	case t.Container != nil && t.Process == nil && t.Port == nil:
		return CaptureTargetContainer
	default:
		return ""
	}
}

// Validate checks that exactly one complete target is present.
func (t CaptureTarget) Validate() error {
	count := 0
	if t.Process != nil {
		count++
	}
	if t.Port != nil {
		count++
	}
	if t.Container != nil {
		count++
	}
	if count != 1 {
		return fmt.Errorf("capture target: exactly one of process, port, or container is required")
	}
	switch t.Kind() {
	case CaptureTargetProcess:
		return t.Process.Validate()
	case CaptureTargetPort:
		return t.Port.Validate()
	case CaptureTargetContainer:
		return t.Container.Validate()
	default:
		return fmt.Errorf("capture target: invalid target")
	}
}
