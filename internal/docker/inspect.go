package docker

import (
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

type listResponse []summaryContainer

type summaryContainer struct {
	ID         string            `json:"Id"`
	Names      []string          `json:"Names"`
	Image      string            `json:"Image"`
	State      string            `json:"State"`
	Status     string            `json:"Status"`
	Labels     map[string]string `json:"Labels"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
}

type infoResponse struct {
	SecurityOptions []string `json:"SecurityOptions"`
	Rootless        *bool    `json:"Rootless"`
}

func modeFromInfo(info infoResponse) model.DockerMode {
	if info.Rootless != nil && *info.Rootless {
		return model.DockerModeRootless
	}
	for _, opt := range info.SecurityOptions {
		if strings.Contains(strings.ToLower(opt), "rootless") {
			return model.DockerModeRootless
		}
	}
	return model.DockerModeSystem
}

type inspectDoc struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	Image        string `json:"Image"`
	RestartCount int    `json:"RestartCount"`
	CgroupID     uint64 `json:"CgroupID"`
	NetNSInode   uint64 `json:"NetNSInode"`
	State        struct {
		Status    string `json:"Status"`
		Running   bool   `json:"Running"`
		Pid       int    `json:"Pid"`
		StartedAt string `json:"StartedAt"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
		CgroupID    uint64 `json:"CgroupID"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		SandboxKey string                          `json:"SandboxKey"`
		Ports      map[string][]rawPortBindingJSON `json:"Ports"`
	} `json:"NetworkSettings"`
}

type rawPortBindingJSON struct {
	HostIP      string `json:"HostIP"`
	HostIPMixed string `json:"HostIp"`
	HostPort    string `json:"HostPort"`
}

func parseContainerList(data []byte) ([]summaryContainer, []string) {
	var raw listResponse
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, []string{"invalid container list"}
	}
	items := make([]summaryContainer, 0, len(raw))
	var warnings []string
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		id := strings.ToLower(item.ID)
		if !model.ValidContainerID(id) {
			warnings = appendReasonWarning(warnings, "malformed container id")
			continue
		}
		if seen[id] {
			warnings = appendReasonWarning(warnings, "duplicate container id")
			continue
		}
		seen[id] = true
		item.ID = id
		items = append(items, item)
	}
	return items, warnings
}

func appendReasonWarning(warnings []string, reason string) []string {
	for _, w := range warnings {
		if w == reason {
			return warnings
		}
	}
	return append(warnings, reason)
}

func containerFromSummary(item summaryContainer) model.Container {
	container := model.Container{
		ID:          item.ID,
		Name:        summaryName(item.Names),
		Image:       item.Image,
		State:       item.State,
		NetworkMode: item.HostConfig.NetworkMode,
		DataState:   model.Measured,
	}
	if len(item.Labels) > 0 {
		container.Labels = make(map[string]string, len(item.Labels))
		for k, v := range item.Labels {
			container.Labels[k] = v
		}
	}
	return container
}

func summaryName(names []string) string {
	for _, name := range names {
		name = strings.TrimPrefix(name, "/")
		if name != "" {
			return name
		}
	}
	return ""
}

func mergeSummary(container *model.Container, item summaryContainer) {
	if container.Name == "" {
		container.Name = summaryName(item.Names)
	}
	if container.Image == "" {
		container.Image = item.Image
	}
	if container.State == "" {
		container.State = item.State
	}
	if container.NetworkMode == "" {
		container.NetworkMode = item.HostConfig.NetworkMode
	}
	if container.Labels == nil && len(item.Labels) > 0 {
		container.Labels = make(map[string]string, len(item.Labels))
		for k, v := range item.Labels {
			container.Labels[k] = v
		}
	}
}

func parseInspect(data []byte, expectedID string) (model.Container, *Error) {
	var doc inspectDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return model.Container{}, &Error{State: model.Incomplete, Reason: "invalid container inspect response"}
	}
	id := strings.ToLower(doc.ID)
	if !model.ValidContainerID(id) || !strings.EqualFold(id, expectedID) {
		return model.Container{}, &Error{State: model.Incomplete, Reason: "container id mismatch"}
	}
	container := model.Container{
		ID:           id,
		Name:         strings.TrimPrefix(doc.Name, "/"),
		Image:        doc.Config.Image,
		State:        doc.State.Status,
		HostPID:      doc.State.Pid,
		RestartCount: doc.RestartCount,
		NetworkMode:  doc.HostConfig.NetworkMode,
		CgroupID:     doc.CgroupID,
		NetNSInode:   doc.NetNSInode,
		SandboxKey:   doc.NetworkSettings.SandboxKey,
		DataState:    model.Measured,
	}
	if container.CgroupID == 0 {
		container.CgroupID = doc.HostConfig.CgroupID
	}
	if container.Image == "" {
		container.Image = doc.Image
	}
	if container.State == "" {
		container.DataState = model.Incomplete
		container.Reason = "container state unknown"
	}
	if doc.Config.Labels != nil {
		container.Labels = make(map[string]string, len(doc.Config.Labels))
		for k, v := range doc.Config.Labels {
			container.Labels[k] = v
		}
	}
	if raw := strings.TrimSpace(doc.State.StartedAt); raw != "" {
		started, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			addContainerIssue(&container, "malformed StartedAt")
		} else {
			container.StartedAt = started
		}
	} else {
		addContainerIssue(&container, "missing StartedAt")
	}

	keys := make([]string, 0, len(doc.NetworkSettings.Ports))
	for key := range doc.NetworkSettings.Ports {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		containerPort, transport, ok := parsePortKey(key)
		if !ok {
			addContainerIssue(&container, "malformed port mapping")
			continue
		}
		for _, entry := range doc.NetworkSettings.Ports[key] {
			hostIPText := entry.HostIPMixed
			if entry.HostIP != "" {
				hostIPText = entry.HostIP
			}
			hostIP, ok := parseHostIP(hostIPText)
			if !ok {
				addContainerIssue(&container, "malformed port mapping")
				continue
			}
			hostPort := uint16(0)
			if hp := strings.TrimSpace(entry.HostPort); hp != "" {
				value, err := strconv.ParseUint(hp, 10, 16)
				if err != nil || value == 0 {
					addContainerIssue(&container, "malformed port mapping")
					continue
				}
				hostPort = uint16(value)
			}
			container.Ports = append(container.Ports, model.ContainerPortBinding{
				HostIP:        hostIP,
				HostPort:      hostPort,
				ContainerPort: containerPort,
				Transport:     transport,
			})
		}
	}
	sort.SliceStable(container.Ports, func(i, j int) bool {
		a, b := container.Ports[i], container.Ports[j]
		if a.Transport != b.Transport {
			return a.Transport < b.Transport
		}
		if a.HostPort != b.HostPort {
			return a.HostPort < b.HostPort
		}
		if as, bs := a.HostIP.String(), b.HostIP.String(); as != bs {
			return as < bs
		}
		return a.ContainerPort < b.ContainerPort
	})
	return container, nil
}

func addContainerIssue(container *model.Container, reason string) {
	container.DataState = model.Incomplete
	if container.Reason == "" {
		container.Reason = reason
		return
	}
	for _, existing := range strings.Split(container.Reason, "; ") {
		if existing == reason {
			return
		}
	}
	container.Reason += "; " + reason
}

func parsePortKey(key string) (uint16, model.Transport, bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 2 || parts[0] == "" {
		return 0, "", false
	}
	port, err := strconv.ParseUint(parts[0], 10, 16)
	if err != nil || port == 0 || port > math.MaxUint16 {
		return 0, "", false
	}
	var transport model.Transport
	switch strings.ToLower(parts[1]) {
	case "tcp":
		transport = model.TransportTCP
	case "udp":
		transport = model.TransportUDP
	default:
		return 0, "", false
	}
	return uint16(port), transport, true
}

func parseHostIP(raw string) (netip.Addr, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return netip.IPv4Unspecified(), true
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// formatBinding is used in diagnostics/tests without trusting raw strings.
func formatBinding(b model.ContainerPortBinding) string {
	hostPort := "-"
	if b.HostPort > 0 {
		hostPort = fmt.Sprintf("%d", b.HostPort)
	}
	return fmt.Sprintf("%s:%s->%d/%s", b.HostIP, hostPort, b.ContainerPort, b.Transport)
}
