package sockets

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"sort"
	"syscall"

	"github.com/mmgghh/process-manager/internal/model"
	"golang.org/x/sys/unix"
)

var (
	ErrPermission  = errors.New("sockets: permission denied")
	ErrUnsupported = errors.New("sockets: unsupported")
	ErrProtocol    = errors.New("sockets: protocol error")
	ErrTruncated   = errors.New("sockets: truncated netlink data")
	ErrInterrupted = errors.New("sockets: dump interrupted")
	ErrUnavailable = errors.New("sockets: unavailable")
)

// DiagError is a typed socket diagnostics failure with a safe reason.
type DiagError struct {
	Kind   error
	Reason string
}

func (e *DiagError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	if e.Kind != nil {
		return e.Kind.Error()
	}
	return "sockets: error"
}

func (e *DiagError) Unwrap() error { return e.Kind }

func diagErr(kind error, reason string) error {
	return &DiagError{Kind: kind, Reason: reason}
}

const (
	nlmsgHdrLen                = unix.NLMSG_HDRLEN
	inetDiagMsgLen             = 72
	inetDiagInfoType           = 2
	inetDiagInfoAckOffset      = 120
	inetDiagInfoReceivedOffset = 128
	inetDiagInfoCountersEnd    = 136
)

func buildDiagRequest(seq uint32, family model.AddressFamily, transport model.Transport) []byte {
	req := make([]byte, 16+56)
	binary.NativeEndian.PutUint32(req[0:4], uint32(len(req)))
	binary.NativeEndian.PutUint16(req[4:6], uint16(unix.SOCK_DIAG_BY_FAMILY))
	binary.NativeEndian.PutUint16(req[6:8], uint16(unix.NLM_F_REQUEST|unix.NLM_F_DUMP))
	binary.NativeEndian.PutUint32(req[8:12], seq)
	// bytes 12..16 pid = 0 for kernel
	var familyByte byte = unix.AF_INET
	if family == model.AddressFamilyIPv6 {
		familyByte = unix.AF_INET6
	}
	req[16] = familyByte
	var protocol byte = unix.IPPROTO_TCP
	if transport == model.TransportUDP {
		protocol = unix.IPPROTO_UDP
	}
	req[17] = protocol
	req[18] = 1 << (inetDiagInfoType - 1)
	req[19] = 0
	binary.NativeEndian.PutUint32(req[20:24], 0xffffffff)
	return req
}

type dumpParser struct {
	seq       uint32
	transport model.Transport
	sockets   []model.Socket
	done      bool
}

func parseNetlinkDump(data []byte, seq uint32, transport model.Transport) ([]model.Socket, error) {
	p := &dumpParser{seq: seq, transport: transport}
	if err := p.feed(data); err != nil {
		return nil, err
	}
	if !p.done {
		return nil, diagErr(ErrTruncated, "sockets: missing NLMSG_DONE")
	}
	return p.sockets, nil
}

func (p *dumpParser) feed(data []byte) error {
	if len(data) == 0 {
		return diagErr(ErrTruncated, "sockets: empty netlink dump")
	}
	offset := 0
	for offset < len(data) {
		remaining := len(data) - offset
		if remaining < nlmsgHdrLen {
			return diagErr(ErrTruncated, "sockets: truncated netlink header")
		}
		hdr := data[offset : offset+nlmsgHdrLen]
		msgLen := int(binary.NativeEndian.Uint32(hdr[0:4]))
		if msgLen < nlmsgHdrLen || msgLen > remaining {
			return diagErr(ErrTruncated, "sockets: truncated netlink message")
		}
		typ := binary.NativeEndian.Uint16(hdr[4:6])
		flags := binary.NativeEndian.Uint16(hdr[6:8])
		seq := binary.NativeEndian.Uint32(hdr[8:12])
		if seq != p.seq {
			return diagErr(ErrProtocol, "sockets: netlink sequence mismatch")
		}
		if flags&unix.NLM_F_DUMP_INTR != 0 {
			return diagErr(ErrInterrupted, "sockets: netlink dump interrupted")
		}
		payload := data[offset+nlmsgHdrLen : offset+msgLen]
		switch typ {
		case unix.NLMSG_DONE:
			if len(payload) >= 4 {
				code := int32(binary.NativeEndian.Uint32(payload[0:4]))
				if code != 0 {
					return netlinkError(code)
				}
			}
			p.done = true
			return nil
		case unix.NLMSG_ERROR:
			if len(payload) < 4 {
				return diagErr(ErrTruncated, "sockets: truncated netlink error")
			}
			code := int32(binary.NativeEndian.Uint32(payload[0:4]))
			if code == 0 {
				offset += align4(msgLen)
				continue
			}
			return netlinkError(code)
		case unix.NLMSG_NOOP:
			// nothing to do
		case unix.NLMSG_OVERRUN:
			return diagErr(ErrInterrupted, "sockets: netlink overrun")
		case unix.SOCK_DIAG_BY_FAMILY:
			if len(payload) < inetDiagMsgLen {
				return diagErr(ErrTruncated, "sockets: truncated inet_diag message")
			}
			sock, err := parseInetDiag(payload, p.transport)
			if err != nil {
				return err
			}
			p.sockets = append(p.sockets, sock)
		default:
			return diagErr(ErrProtocol, "sockets: unexpected netlink message type")
		}
		next := offset + align4(msgLen)
		if next > len(data) {
			return diagErr(ErrTruncated, "sockets: truncated netlink padding")
		}
		offset = next
	}
	return nil
}

func align4(n int) int { return (n + 3) &^ 3 }

func netlinkError(code int32) error {
	if code == 0 {
		return nil
	}
	errno := code
	if errno > 0 {
		errno = -errno
	}
	number := syscall.Errno(-errno)
	switch number {
	case syscall.EPERM, syscall.EACCES:
		return diagErr(ErrPermission, "sockets: permission denied")
	case syscall.EAFNOSUPPORT, syscall.EPROTONOSUPPORT, syscall.EOPNOTSUPP, syscall.ENOSYS:
		return diagErr(ErrUnsupported, "sockets: address family or protocol unsupported")
	case syscall.EINTR:
		return diagErr(ErrInterrupted, "sockets: netlink dump interrupted")
	case syscall.ENOBUFS:
		return diagErr(ErrInterrupted, "sockets: netlink buffer overrun")
	default:
		return diagErr(ErrUnavailable, "sockets: netlink request failed")
	}
}

func parseInetDiag(payload []byte, transport model.Transport) (model.Socket, error) {
	familyByte := payload[0]
	var family model.AddressFamily
	switch familyByte {
	case unix.AF_INET:
		family = model.AddressFamilyIPv4
	case unix.AF_INET6:
		family = model.AddressFamilyIPv6
	default:
		return model.Socket{}, diagErr(ErrProtocol, "sockets: unsupported address family")
	}
	srcPort := binary.BigEndian.Uint16(payload[4:6])
	dstPort := binary.BigEndian.Uint16(payload[6:8])
	var srcAddr, dstAddr netip.Addr
	if family == model.AddressFamilyIPv4 {
		var src4, dst4 [4]byte
		copy(src4[:], payload[8:12])
		copy(dst4[:], payload[24:28])
		srcAddr = netip.AddrFrom4(src4)
		dstAddr = netip.AddrFrom4(dst4)
	} else {
		var src16, dst16 [16]byte
		copy(src16[:], payload[8:24])
		copy(dst16[:], payload[24:40])
		srcAddr = netip.AddrFrom16(src16)
		dstAddr = netip.AddrFrom16(dst16)
	}
	c0 := binary.NativeEndian.Uint32(payload[44:48])
	c1 := binary.NativeEndian.Uint32(payload[48:52])
	var cookie uint64
	if !(c0 == 0xffffffff && c1 == 0xffffffff) {
		cookie = uint64(c0)<<32 | uint64(c1)
	}
	uid := binary.NativeEndian.Uint32(payload[64:68])
	inode := binary.NativeEndian.Uint32(payload[68:72])

	sock := model.Socket{
		ID: model.SocketID{
			Family:    family,
			Transport: transport,
			Local:     netip.AddrPortFrom(srcAddr, srcPort),
			Remote:    netip.AddrPortFrom(dstAddr, dstPort),
			Inode:     uint64(inode),
			Cookie:    cookie,
		},
		State: parseSocketState(transport, payload[1]),
		UID:   uid,
	}
	if transport != model.TransportTCP {
		unavailable := model.Reading[uint64]{State: model.Unavailable, Reason: "tcp counters unavailable"}
		sock.BytesAcked = unavailable
		sock.BytesReceived = unavailable
		return sock, nil
	}
	sock.BytesAcked = model.Reading[uint64]{State: model.Unavailable, Reason: "inet_diag_info unavailable"}
	sock.BytesReceived = model.Reading[uint64]{State: model.Unavailable, Reason: "inet_diag_info unavailable"}
	attrs := payload[inetDiagMsgLen:]
	for pos := 0; pos < len(attrs); {
		if len(attrs)-pos < 4 {
			return model.Socket{}, diagErr(ErrTruncated, "sockets: truncated netlink attribute")
		}
		attrLen := int(binary.NativeEndian.Uint16(attrs[pos : pos+2]))
		attrType := binary.NativeEndian.Uint16(attrs[pos+2 : pos+4])
		if attrLen < 4 || pos+attrLen > len(attrs) {
			return model.Socket{}, diagErr(ErrTruncated, "sockets: truncated netlink attribute")
		}
		data := attrs[pos+4 : pos+attrLen]
		if attrType == inetDiagInfoType {
			if len(data) >= inetDiagInfoReceivedOffset {
				sock.BytesAcked = model.Reading[uint64]{
					Value: binary.NativeEndian.Uint64(data[inetDiagInfoAckOffset:inetDiagInfoReceivedOffset]),
					State: model.Measured,
				}
			}
			if len(data) >= inetDiagInfoCountersEnd {
				sock.BytesReceived = model.Reading[uint64]{
					Value: binary.NativeEndian.Uint64(data[inetDiagInfoReceivedOffset:inetDiagInfoCountersEnd]),
					State: model.Measured,
				}
			}
		}
		next := pos + align4(attrLen)
		if next > len(attrs) {
			break
		}
		pos = next
	}
	return sock, nil
}

func parseSocketState(transport model.Transport, code byte) model.SocketState {
	if transport == model.TransportUDP {
		switch code {
		case 1:
			return model.SocketEstablished
		case 0, 7:
			return model.SocketUnconnected
		default:
			return model.SocketUnknown
		}
	}
	switch code {
	case 1:
		return model.SocketEstablished
	case 2:
		return model.SocketSynSent
	case 3:
		return model.SocketSynRecv
	case 4:
		return model.SocketFinWait1
	case 5:
		return model.SocketFinWait2
	case 6:
		return model.SocketTimeWait
	case 7:
		return model.SocketClose
	case 8:
		return model.SocketCloseWait
	case 9:
		return model.SocketLastAck
	case 10:
		return model.SocketListen
	case 11:
		return model.SocketClosing
	default:
		return model.SocketUnknown
	}
}

func socketSortRank(s model.Socket) int {
	switch s.State {
	case model.SocketListen:
		return 0
	case model.SocketUnconnected:
		return 1
	default:
		return 2
	}
}

func sortSockets(sockets []model.Socket) {
	sort.SliceStable(sockets, func(i, j int) bool {
		a, b := sockets[i], sockets[j]
		if ra, rb := socketSortRank(a), socketSortRank(b); ra != rb {
			return ra < rb
		}
		if a.ID.Local.Port() != b.ID.Local.Port() {
			return a.ID.Local.Port() < b.ID.Local.Port()
		}
		la, lb := a.ID.Local.Addr().String(), b.ID.Local.Addr().String()
		if la != lb {
			return la < lb
		}
		if a.ID.Transport != b.ID.Transport {
			return a.ID.Transport < b.ID.Transport
		}
		if a.ID.Family != b.ID.Family {
			return a.ID.Family < b.ID.Family
		}
		ra, rb := a.ID.Remote.String(), b.ID.Remote.String()
		if ra != rb {
			return ra < rb
		}
		if a.ID.Inode != b.ID.Inode {
			return a.ID.Inode < b.ID.Inode
		}
		return a.ID.Cookie < b.ID.Cookie
	})
}
