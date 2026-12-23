package helper

import (
	_ "embed"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

//go:embed bpftrace/capture.bt
var captureScriptTemplate string

//go:embed bpftrace/smoke.bt
var smokeScriptTemplate string

const (
	placeholderPID      = "__PID__"
	placeholderCgroupID = "__CGROUP_ID__"
	placeholderPort     = "__LOCAL_PORT__"
	placeholderNetNS    = "__NETNS_INODE__"
	placeholderProto    = "__PROTO__"
)

var remainingPlaceholder = regexp.MustCompile(`__[A-Z0-9_]+__`)

// captureScriptParams carries only validated numeric values derived from the
// pinned helper session and normalized capture request. No process name,
// container label, path, address text, or command line can enter the script.
type captureScriptParams struct {
	PID      int
	CgroupID uint64
	Port     uint16
	NetNS    uint64
	Protocol int // 0 both, 1 TCP, 2 UDP
}

func (p captureScriptParams) validate() error {
	if p.PID < 0 || p.PID > 1<<31-1 {
		return fmt.Errorf("invalid pid placeholder")
	}
	if p.Port > 65535 {
		return fmt.Errorf("invalid port placeholder")
	}
	if p.Protocol < 0 || p.Protocol > 2 {
		return fmt.Errorf("invalid protocol placeholder")
	}
	return nil
}

// renderCaptureScript substitutes numeric placeholders in the embedded fixed
// script. It rejects any parameter that is not a valid numeric literal and
// any unreplaced placeholder.
func renderCaptureScript(p captureScriptParams) (string, error) {
	if err := p.validate(); err != nil {
		return "", err
	}
	replacements := []struct {
		placeholder string
		value       string
	}{
		{placeholderPID, strconv.Itoa(p.PID)},
		{placeholderCgroupID, strconv.FormatUint(p.CgroupID, 10)},
		{placeholderPort, strconv.FormatUint(uint64(p.Port), 10)},
		{placeholderNetNS, strconv.FormatUint(p.NetNS, 10)},
		{placeholderProto, strconv.Itoa(p.Protocol)},
	}
	script := captureScriptTemplate
	for _, r := range replacements {
		if !strings.Contains(script, r.placeholder) {
			return "", fmt.Errorf("capture script missing placeholder %s", r.placeholder)
		}
		script = strings.ReplaceAll(script, r.placeholder, r.value)
	}
	if match := remainingPlaceholder.FindString(script); match != "" {
		return "", fmt.Errorf("capture script has unreplaced placeholder %s", match)
	}
	return script, nil
}
