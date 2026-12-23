package docker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

// discoverCandidates returns the ordered, deduplicated Unix engine sockets.
// DOCKER_HOST is accepted only as an absolute unix:// path; TCP and other
// schemes are rejected. Docker config and context files are never consulted.
func discoverCandidates(uid int, dockerHost string) []model.DockerEngine {
	var out []model.DockerEngine
	seen := make(map[string]bool, 3)
	add := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, model.DockerEngine{SocketPath: path, Mode: modeForPath(path, uid)})
	}
	if path, ok := parseUnixDockerHost(dockerHost); ok {
		add(path)
	}
	if uid > 0 {
		add(fmt.Sprintf("/run/user/%d/docker.sock", uid))
	}
	add("/var/run/docker.sock")
	return out
}

func parseUnixDockerHost(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if len(raw) < len("unix://") || !strings.EqualFold(raw[:len("unix://")], "unix://") {
		return "", false
	}
	path := raw[len("unix://"):]
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\x00\r\n\t") {
		return "", false
	}
	path = filepath.Clean(path)
	if path == "/" {
		return "", false
	}
	return path, true
}

func modeForPath(path string, uid int) model.DockerMode {
	if uid > 0 {
		rootless := fmt.Sprintf("/run/user/%d/", uid)
		if path == fmt.Sprintf("/run/user/%d/docker.sock", uid) || strings.HasPrefix(path, rootless) {
			return model.DockerModeRootless
		}
	}
	if path == "/var/run/docker.sock" || path == "/run/docker.sock" {
		return model.DockerModeSystem
	}
	if strings.Contains(strings.ToLower(path), "rootless") {
		return model.DockerModeRootless
	}
	return model.DockerModeUnknown
}

// Discover lists local Docker engine Unix-socket candidates in priority
// order. Each candidate is probed with a GET-only /version handshake; a denied
// or unreachable socket is reported with its typed state rather than omitted.
func Discover(ctx context.Context, uid int, dockerHost string) []model.DockerEngineStatus {
	statuses := make([]model.DockerEngineStatus, 0, 4)
	trimmedHost := strings.TrimSpace(dockerHost)
	if trimmedHost != "" {
		if _, ok := parseUnixDockerHost(trimmedHost); !ok {
			statuses = append(statuses, model.DockerEngineStatus{
				State:  model.Unavailable,
				Reason: "unsupported DOCKER_HOST: unix:// socket path required",
			})
		}
	}
	for _, engine := range discoverCandidates(uid, dockerHost) {
		status := model.DockerEngineStatus{Engine: engine}
		if ctx != nil && ctx.Err() != nil {
			status.State = model.Incomplete
			status.Reason = "cancelled"
			statuses = append(statuses, status)
			continue
		}
		info, err := os.Stat(engine.SocketPath)
		switch {
		case os.IsPermission(err):
			status.State = model.Denied
			status.Reason = "engine socket permission denied"
		case os.IsNotExist(err):
			status.State = model.Unavailable
			status.Reason = "engine socket not found"
		case err != nil:
			status.State = model.Unavailable
			status.Reason = "engine socket unavailable"
		case info.Mode()&os.ModeSocket == 0:
			status.State = model.Unavailable
			status.Reason = "not a unix socket"
		default:
			client := NewClient(engine)
			version, apiVersion, verr := client.negotiate(ctx)
			client.Close()
			if verr != nil {
				status.State = verr.State
				status.Reason = verr.Reason
			} else {
				status.State = model.Measured
				status.Version = version
				status.APIVersion = apiVersion
			}
		}
		statuses = append(statuses, status)
	}
	return statuses
}
