package acceptance

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"testing"
	"time"
)

const (
	acceptTCPReqBytes  = 1200
	acceptTCPRespBytes = 800
	acceptUDPReqBytes  = 600
	acceptUDPRespBytes = 400
)

// TestMain also serves as the controlled workload process for host, Docker,
// helper, and capture acceptance tests. Live workloads are only entered when
// this test binary is launched with PM_ACCEPTANCE_WORKLOAD set.
func TestMain(m *testing.M) {
	if mode := os.Getenv("PM_ACCEPTANCE_WORKLOAD"); mode != "" {
		runAcceptanceWorkload(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runAcceptanceWorkload(mode string) {
	switch mode {
	case "tcpudp-server":
		runTCPUDPWorkload(mode, false, false)
	case "tcpudp-server-v6":
		runTCPUDPWorkload(mode, true, false)
	case "tcpudp-server-dual":
		runTCPUDPWorkload(mode, false, true)
	case "action-child":
		fmt.Println("READY")
		_ = os.Stdout.Sync()
		select {}
	case "action-record":
		runActionRecordWorkload()
	default:
		fmt.Fprintf(os.Stderr, "unknown acceptance workload mode %q\n", mode)
		os.Exit(2)
	}
}

type actionRecordWorkload struct {
	PID  int      `json:"pid"`
	Args []string `json:"args"`
	Dir  string   `json:"dir"`
}

func runActionRecordWorkload() {
	dir, _ := os.Getwd()
	record := actionRecordWorkload{
		PID:  os.Getpid(),
		Args: append([]string(nil), os.Args[1:]...),
		Dir:  dir,
	}
	if path := os.Getenv("PM_ACCEPTANCE_ACTION_RECORD"); path != "" {
		if data, err := json.Marshal(record); err == nil {
			tmp := path + ".tmp"
			if os.WriteFile(tmp, data, 0o600) == nil {
				_ = os.Rename(tmp, path)
			}
		}
	}
	select {}
}

func bindTCPUDPPair(network, udpNetwork, ipv6Host string) (net.Listener, *net.UDPConn, int, error) {
	for attempt := 0; attempt < 20; attempt++ {
		ln, err := net.Listen(network, ipv6Host)
		if err != nil {
			continue
		}
		port := ln.Addr().(*net.TCPAddr).Port
		var udpAddr *net.UDPAddr
		if ipv6Host == "[::1]:0" {
			udpAddr = &net.UDPAddr{IP: net.ParseIP("::1"), Port: port}
		} else {
			udpAddr = &net.UDPAddr{IP: ln.Addr().(*net.TCPAddr).IP, Port: port}
		}
		uc, err := net.ListenUDP(udpNetwork, udpAddr)
		if err != nil {
			_ = ln.Close()
			continue
		}
		return ln, uc, port, nil
	}
	return nil, nil, 0, fmt.Errorf("could not bind TCP+UDP on same loopback port")
}

func runTCPUDPWorkload(mode string, ipv6Only, dual bool) {
	if ipv6Only {
		ln, uc, port, err := bindTCPUDPPair("tcp6", "udp6", "[::1]:0")
		if err != nil {
			fmt.Fprintf(os.Stderr, "workload: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("READY tcp=%d udp=%d\n", port, port)
		_ = os.Stdout.Sync()
		go serveTCPWorkload(ln, acceptTCPReqBytes, acceptTCPRespBytes)
		go serveUDPWorkload(uc, acceptUDPRespBytes)
		select {}
	}
	ln4, uc4, port4, err := bindTCPUDPPair("tcp4", "udp4", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "workload: %v\n", err)
		os.Exit(1)
	}
	go serveTCPWorkload(ln4, acceptTCPReqBytes, acceptTCPRespBytes)
	go serveUDPWorkload(uc4, acceptUDPRespBytes)
	if !dual {
		fmt.Printf("READY tcp=%d udp=%d\n", port4, port4)
		_ = os.Stdout.Sync()
		select {}
	}
	ln6, uc6, port6, err6 := bindTCPUDPPair("tcp6", "udp6", "[::1]:0")
	if err6 != nil {
		fmt.Fprintf(os.Stderr, "workload: IPv6 loopback bind failed: %v\n", err6)
		os.Exit(1)
	}
	go serveTCPWorkload(ln6, acceptTCPReqBytes, acceptTCPRespBytes)
	go serveUDPWorkload(uc6, acceptUDPRespBytes)
	fmt.Printf("READY tcp=%d udp=%d tcp6=%d udp6=%d\n", port4, port4, port6, port6)
	_ = os.Stdout.Sync()
	select {}
}

func serveTCPWorkload(ln net.Listener, reqBytes, respBytes int) {
	resp := make([]byte, respBytes)
	for i := range resp {
		resp[i] = byte(i % 251)
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			buf := make([]byte, reqBytes)
			if _, err := readFullConn(c, buf); err != nil {
				return
			}
			_, _ = c.Write(resp)
		}(conn)
	}
}

func readFullConn(c net.Conn, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := c.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, fmt.Errorf("short read")
		}
	}
	return total, nil
}

func serveUDPWorkload(conn *net.UDPConn, respBytes int) {
	resp := make([]byte, respBytes)
	for i := range resp {
		resp[i] = byte(i % 241)
	}
	buf := make([]byte, 64<<10)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n > 0 {
			_, _ = conn.WriteToUDP(resp, from)
		}
	}
}
