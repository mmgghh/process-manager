package docker

import (
	"net/netip"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

// Bindings joins one local host socket endpoint to matching Docker published
// port mappings in snap. It preserves rootless forwarder, host-network,
// stopped-container, stale, and unknown/malformed attribution states instead
// of guessing that a host listener belongs to a container process.
func Bindings(local model.LocalEndpoint, snap model.ContainerSnapshot) []model.PortBinding {
	if snap.State == model.Unavailable || snap.State == model.Denied {
		return nil
	}
	if !local.Transport.Valid() || local.Port == 0 || !local.Addr.IsValid() {
		return nil
	}
	var out []model.PortBinding
	for _, container := range snap.Containers {
		if container.ID == "" {
			continue
		}
		mode := strings.ToLower(strings.TrimSpace(container.NetworkMode))
		running := containerIsRunning(container)
		if mode == "host" {
			pb := model.PortBinding{
				Local:         local,
				ContainerPort: local.Port,
				ContainerID:   container.ID,
				ContainerName: container.Name,
				Engine:        snap.Engine,
			}
			classifyHostNetwork(&pb, container, snap, running)
			out = append(out, pb)
			continue
		}
		for _, mapping := range container.Ports {
			if mapping.Transport != local.Transport || mapping.HostPort == 0 || mapping.HostPort != local.Port {
				continue
			}
			if !hostAddrCompatible(mapping.HostIP, local.Addr) {
				continue
			}
			hostAddr := mapping.HostIP
			if !hostAddr.IsValid() || hostAddr.IsUnspecified() {
				hostAddr = local.Addr
			}
			pb := model.PortBinding{
				Local: model.LocalEndpoint{
					Transport: local.Transport,
					Addr:      hostAddr,
					Port:      mapping.HostPort,
				},
				ContainerPort: mapping.ContainerPort,
				ContainerID:   container.ID,
				ContainerName: container.Name,
				Engine:        snap.Engine,
			}
			classifyBinding(&pb, container, snap, running, mode)
			out = append(out, pb)
		}
	}
	return out
}

func classifyHostNetwork(pb *model.PortBinding, container model.Container, snap model.ContainerSnapshot, running bool) {
	rootless := rootlessEngine(snap.Engine)
	switch {
	case container.DataState == model.Stale || snap.State == model.Stale:
		pb.State = model.Stale
		pb.Reason = staleReason(snap, container)
		pb.Attribution = model.AttributionHostNetwork
	case container.DataState != model.Measured:
		pb.State = container.DataState
		pb.Reason = container.Reason
		pb.Attribution = model.AttributionUnknown
	case !running:
		pb.State = model.Exited
		pb.Reason = "container stopped"
		pb.Attribution = model.AttributionUnknown
	case rootless:
		pb.State = model.Unavailable
		pb.Reason = "rootless host network namespace not visible on host"
		pb.Attribution = model.AttributionHostNetwork
	default:
		pb.State = model.Measured
		pb.Reason = "host network namespace"
		pb.Attribution = model.AttributionHostNetwork
	}
}

func classifyBinding(pb *model.PortBinding, container model.Container, snap model.ContainerSnapshot, running bool, mode string) {
	rootless := rootlessEngine(snap.Engine)
	switch {
	case container.DataState == model.Stale || snap.State == model.Stale:
		pb.State = model.Stale
		pb.Reason = staleReason(snap, container)
		switch {
		case rootless:
			pb.Attribution = model.AttributionRootlessForwarder
		case mode == "":
			pb.Attribution = model.AttributionUnknown
		case mode == "host":
			pb.Attribution = model.AttributionHostNetwork
		default:
			pb.Attribution = model.AttributionObserved
		}
	case container.DataState != model.Measured:
		pb.State = container.DataState
		pb.Reason = container.Reason
		pb.Attribution = model.AttributionUnknown
	case !running:
		pb.State = model.Exited
		pb.Reason = "container stopped"
		pb.Attribution = model.AttributionUnknown
	case mode == "":
		pb.State = model.Incomplete
		pb.Reason = "unknown container network mode"
		pb.Attribution = model.AttributionUnknown
	case mode == "none":
		pb.State = model.Incomplete
		pb.Reason = "container network mode none"
		pb.Attribution = model.AttributionUnknown
	case strings.HasPrefix(mode, "container:"):
		pb.State = model.Incomplete
		pb.Reason = "shared container network namespace"
		pb.Attribution = model.AttributionUnknown
	case rootless:
		pb.State = model.Measured
		pb.Reason = "rootless port forwarder; backend process restricted"
		pb.Attribution = model.AttributionRootlessForwarder
	default:
		pb.State = model.Measured
		pb.Attribution = model.AttributionObserved
	}
}

func staleReason(snap model.ContainerSnapshot, container model.Container) string {
	if strings.Contains(strings.ToLower(snap.Reason), "stale") {
		return snap.Reason
	}
	if container.Reason != "" {
		return container.Reason
	}
	if snap.Reason != "" {
		return "stale container snapshot: " + snap.Reason
	}
	return "stale container snapshot"
}

func containerIsRunning(container model.Container) bool {
	state := strings.ToLower(strings.TrimSpace(container.State))
	switch state {
	case "running", "paused":
		return true
	case "exited", "dead", "created", "removing", "restarting":
		return false
	case "":
		return container.HostPID > 0
	default:
		return false
	}
}

func hostAddrCompatible(bind, local netip.Addr) bool {
	if !local.IsValid() {
		return false
	}
	if local.Zone() != "" {
		local = local.WithZone("")
	}
	if !bind.IsValid() {
		return true
	}
	if bind.Zone() != "" {
		bind = bind.WithZone("")
	}
	bind = bind.Unmap()
	local = local.Unmap()
	if bind.IsUnspecified() || local.IsUnspecified() {
		return bind.Is4() == local.Is4()
	}
	return bind == local
}

func rootlessEngine(engine model.DockerEngine) bool {
	if engine.Mode == model.DockerModeRootless {
		return true
	}
	if engine.Mode == model.DockerModeUnknown {
		lower := strings.ToLower(engine.SocketPath)
		return strings.Contains(lower, "/run/user/") || strings.Contains(lower, "rootless")
	}
	return false
}
