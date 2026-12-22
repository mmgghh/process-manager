package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/clipperhouse/uax29/v2/graphemes"
	"github.com/mmgghh/process-manager/internal/model"
)

func graphemesFromString(s string) *graphemes.Iterator[string] {
	return graphemes.FromString(s)
}

// FormatBytesCompact formats a byte count for list columns using binary
// units and no space (for example 184M).
func FormatBytesCompact(n uint64) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	units := []string{"K", "M", "G", "T", "P"}
	v := float64(n)
	idx := -1
	for v >= 1024 && idx < len(units)-1 {
		v /= 1024
		idx++
	}
	if v >= 10 || idx == 0 {
		return fmt.Sprintf("%.0f%s", v, units[idx])
	}
	return fmt.Sprintf("%.1f%s", v, units[idx])
}

// FormatBytes formats a byte count with explicit binary unit labels.
func FormatBytes(n uint64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	v := float64(n)
	idx := -1
	for v >= 1024 && idx < len(units)-1 {
		v /= 1024
		idx++
	}
	if v >= 10 || idx == 0 {
		return fmt.Sprintf("%.0f %s", v, units[idx])
	}
	return fmt.Sprintf("%.1f %s", v, units[idx])
}

// FormatCPU formats a CPU percentage with one decimal.
func FormatCPU(percent float64) string {
	return fmt.Sprintf("%.1f%%", percent)
}

// FormatAge formats a data age label (for example "0.3s" or "2s").
func FormatAge(seconds float64) string {
	if seconds < 0 {
		seconds = 0
	}
	if seconds < 10 {
		return fmt.Sprintf("%.1fs", seconds)
	}
	return fmt.Sprintf("%.0fs", seconds)
}

// FormatUptime formats a process uptime compactly (for example "2d 04:11").
func FormatUptime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	days := int(d / (24 * time.Hour))
	d -= time.Duration(days) * 24 * time.Hour
	hours := int(d / time.Hour)
	d -= time.Duration(hours) * time.Hour
	mins := int(d / time.Minute)
	if days > 0 {
		return fmt.Sprintf("%dd %02d:%02d", days, hours, mins)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %02dm", hours, mins)
	}
	if mins > 0 {
		return fmt.Sprintf("%dm", mins)
	}
	return fmt.Sprintf("%ds", int(d/time.Second))
}

// AbsentLabel returns an explicit text label for a non-measured reading state.
// It never returns an empty string for a missing/restricted/stale/failed state.
func AbsentLabel(state model.DataState, reason string) string {
	return AbsentLabelText(state.String(), reason)
}

// AbsentLabelText maps a state name and safe reason into a display label.
func AbsentLabelText(state, reason string) string {
	label := ""
	switch state {
	case "measured", "":
		return ""
	case "waiting":
		label = "waiting"
	case "stale":
		label = "stale"
	case "denied":
		label = "restricted (denied)"
	case "unavailable":
		label = "unavailable"
	case "exited":
		label = "exited"
	case "incomplete":
		if strings.Contains(strings.ToLower(reason), "missing") {
			label = "missing"
		} else {
			label = "incomplete"
		}
	default:
		label = state
	}
	if reason == "" {
		return label
	}
	return label + " (" + reason + ")"
}

// CompactAbsentLabel returns a short list-column label for a non-measured
// reading state.
func CompactAbsentLabel(state model.DataState, reason string) string {
	switch state {
	case model.Measured:
		return ""
	case model.Waiting:
		return "waiting"
	case model.Stale:
		return "stale"
	case model.Denied:
		return "denied"
	case model.Unavailable:
		return "unavail"
	case model.Exited:
		return "exited"
	case model.Incomplete:
		if strings.Contains(strings.ToLower(reason), "missing") {
			return "missing"
		}
		return "incomp"
	default:
		return "n/a"
	}
}
