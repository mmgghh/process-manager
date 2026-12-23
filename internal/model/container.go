package model

import (
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// DockerMode distinguishes rootless and system Docker engines.
type DockerMode string

const (
	DockerModeUnknown  DockerMode = "unknown"
	DockerModeRootless DockerMode = "rootless"
	DockerModeSystem   DockerMode = "system"
)

// DockerEngine identifies a local Docker Engine Unix socket.
type DockerEngine struct {
	SocketPath string
	Mode       DockerMode
}

// DockerEngineStatus is the discovery result for one candidate engine socket.
type DockerEngineStatus struct {
	Engine     DockerEngine
	State      DataState
	Reason     string
	Version    string
	APIVersion string
}

// ContainerPortBinding is one published host-to-container port mapping.
type ContainerPortBinding struct {
	HostIP        netip.Addr
	HostPort      uint16
	ContainerPort uint16
	Transport     Transport
}

// Container contains the read-only fields of one Docker container.
type Container struct {
	ID           string
	Name         string
	Image        string
	State        string
	StartedAt    time.Time
	HostPID      int
	Labels       map[string]string
	NetworkMode  string
	Ports        []ContainerPortBinding
	CgroupID     uint64
	NetNSInode   uint64
	ContainerPID int
	RestartCount int
	// SandboxKey is the opaque Docker sandbox/netns hint from inspect.
	SandboxKey string
	// DataState and Reason describe this container record's collection state.
	DataState DataState
	Reason    string
}

// ContainerSnapshot is a list of containers from one Docker engine.
type ContainerSnapshot struct {
	State      DataState
	Reason     string
	ObservedAt time.Time
	Age        time.Duration
	Engine     DockerEngine
	Containers []Container
}

// ContainerScope pins a container instance and its trust boundaries.
type ContainerScope struct {
	EngineSocket string    `json:"engine_socket"`
	ContainerID  string    `json:"container_id"`
	StartedAt    time.Time `json:"started_at"`
	InitProcess  ProcessID `json:"init_process"`
	CgroupID     uint64    `json:"cgroup_id"`
	NetNSInode   uint64    `json:"netns_inode"`
}

// ValidContainerID reports whether id is a full 64-character hexadecimal
// Docker container ID.
func ValidContainerID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		case r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

// Validate checks that the container scope has a complete pinned target.
func (s ContainerScope) Validate() error {
	if strings.TrimSpace(s.EngineSocket) == "" || !strings.HasPrefix(s.EngineSocket, "/") ||
		strings.ContainsAny(s.EngineSocket, "\x00\r\n") {
		return fmt.Errorf("container scope: invalid engine socket")
	}
	if !ValidContainerID(s.ContainerID) {
		return fmt.Errorf("container scope: container id must be a full 64-hex id")
	}
	if s.StartedAt.IsZero() {
		return fmt.Errorf("container scope: missing start time")
	}
	if err := s.InitProcess.Validate(); err != nil {
		return fmt.Errorf("container scope: %v", err)
	}
	if s.CgroupID == 0 {
		return fmt.Errorf("container scope: missing cgroup id")
	}
	if s.NetNSInode == 0 {
		return fmt.Errorf("container scope: missing network namespace inode")
	}
	return nil
}
