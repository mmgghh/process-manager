package tui

import (
	"fmt"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
)

func (a *App) renderCapture(dst *Surface) {
	w, h := dst.Size()
	if w <= 0 || h <= 0 {
		return
	}
	theme := a.theme
	dst.Clear(theme.Text)
	switch a.capture.Phase {
	case CaptureConfig:
		a.renderCaptureConfig(dst, w, h)
	case CaptureRunning, CaptureFinished, CaptureUnavailable:
		a.renderCaptureSession(dst, w, h)
	default:
		dst.PutText(0, 0, w, " Capture closed", theme.Muted)
	}
}

func (a *App) renderCaptureConfig(dst *Surface, w, h int) {
	theme := a.theme
	line := 0
	draw := func(text string, style Style, maxLines int) {
		if line >= h-1 {
			return
		}
		remaining := h - 1 - line
		if maxLines > remaining {
			maxLines = remaining
		}
		used := drawWrapped(dst, 0, line, w, maxLines, text, style)
		if used < 1 {
			used = 1
		}
		line += used
	}
	fieldStyle := func(field int) Style {
		if a.capture.Field == field {
			return theme.Accent
		}
		return theme.Text
	}
	marker := func(field int) string {
		if a.capture.Field == field {
			return "> "
		}
		return "  "
	}
	draw(" Capture · metadata only · byte scope socket_app_bytes (application socket bytes)", theme.Accent, 2)
	draw(" Read-only scope confirmation — payload is never captured; scope is pinned by the helper before start.", theme.Muted, 2)

	kindNames := []string{"process", "local port", "container"}
	kind := "process"
	if int(a.capture.TargetKind) < len(kindNames) {
		kind = kindNames[a.capture.TargetKind]
	}
	draw(fmt.Sprintf("%sTarget kind: [%s]  (Left/Right or t cycles process / local port / container)", marker(captureFieldKind), kind), fieldStyle(captureFieldKind), 2)
	draw(" "+marker(captureFieldKind)[0:2]+"Exact target: "+a.captureTargetLabel()+" · "+a.captureScopeLine(), theme.Label, 2)

	if a.capture.TargetKind == CaptureKindContainer {
		draw(marker(captureFieldContainer)+"Container search: "+a.capture.ContainerQuery+"_  (type to filter, arrows move, Enter selects)", fieldStyle(captureFieldContainer), 2)
		// Searchable container list inside the modal.
		visible := a.captureFilteredContainers()
		maxRows := h - 1 - line - 7
		if maxRows < 1 {
			maxRows = 1
		}
		if maxRows > 8 {
			maxRows = 8
		}
		if len(visible) == 0 {
			msg := "  No matching containers"
			if len(a.containers.Containers) == 0 {
				msg = "  No containers available (Docker data restricted or none visible)"
			}
			dst.PutText(0, line, w, msg, theme.Muted)
			line++
		} else {
			start := 0
			if a.capture.ContainerIndex >= maxRows {
				start = a.capture.ContainerIndex - maxRows + 1
			}
			for i := 0; i < maxRows && start+i < len(visible); i++ {
				c := visible[start+i]
				style := theme.Text
				prefix := "   "
				if start+i == a.capture.ContainerIndex {
					prefix = "  >"
					style = theme.Selected
				}
				name := c.Name
				if name == "" {
					name = shortContainerID(c.ID)
				}
				text := fmt.Sprintf("%s %s · %s · %s · %s", prefix, name, shortContainerID(c.ID), c.State, c.Image)
				dst.PutText(0, line, w, text, style)
				line++
			}
		}
	}

	tcpMark, udpMark := "[ ]", "[ ]"
	if a.capture.TCP {
		tcpMark = "[x]"
	}
	if a.capture.UDP {
		udpMark = "[x]"
	}
	protoLine := fmt.Sprintf("%sProtocols: %s TCP  %s UDP  (toggle TCP/UDP)", marker(captureFieldTCP), tcpMark, udpMark)
	draw(protoLine, fieldStyle(captureFieldTCP), 2)
	addr := a.capture.RemoteAddr
	if addr == "" {
		addr = "any"
	}
	port := a.capture.RemotePort
	if port == "" {
		port = "any"
	}
	draw(marker(captureFieldRemoteAddr)+"Remote address filter: "+addr+"  (numeric IPv4/IPv6, optional)", fieldStyle(captureFieldRemoteAddr), 2)
	draw(marker(captureFieldRemotePort)+"Remote port filter: "+port+"  (numeric 1-65535, optional)", fieldStyle(captureFieldRemotePort), 2)
	duration := a.capture.DurationText
	if duration == "" {
		duration = "10"
	}
	draw(marker(captureFieldDuration)+"Duration: "+duration+"s  (default 10s, allowed 1-60s)", fieldStyle(captureFieldDuration), 2)
	draw(" Scope: "+a.captureTargetLabel()+" · "+a.captureProtocolsLabel()+" · remote "+a.captureRemoteFilterLine()+" · "+duration+"s", theme.Label, 2)
	draw(" Byte semantics: socket_app_bytes — application bytes returned by socket send/receive paths; no packet payload.", theme.Muted, 2)
	if a.capture.Error != "" {
		draw(" Error: "+a.capture.Error, theme.Warning, 3)
	}
	if line < h-1 {
		// Keep the start action visible when the container list grows.
		if a.capture.Field == captureFieldStart {
			dst.PutText(0, line, w, "> [ Start capture ]", theme.Selected)
		} else {
			dst.PutText(0, line, w, "  [ Start capture ]", theme.Text)
		}
	}
	footer := " Tab field · arrows/t change · Enter start/select/toggle · Esc cancel · q quit"
	dst.PutText(0, h-1, w, footer, theme.Muted)
}

func (a *App) renderCaptureSession(dst *Surface, w, h int) {
	theme := a.theme
	line := 0
	put := func(text string, style Style) {
		if line >= h-1 {
			return
		}
		dst.PutText(0, line, w, text, style)
		line++
	}
	wrap := func(text string, style Style, maxLines int) {
		if line >= h-1 {
			return
		}
		remaining := h - 1 - line
		if maxLines > remaining {
			maxLines = remaining
		}
		used := drawWrapped(dst, 0, line, w, maxLines, text, style)
		if used < 1 {
			used = 1
		}
		line += used
	}

	header := fmt.Sprintf(" Capture · %s · %s", a.captureTargetLabel(), a.captureProtocolsLabel())
	switch a.capture.Phase {
	case CaptureRunning:
		if a.capture.stopping {
			header += " · stopping"
		} else {
			header += " · running"
		}
	case CaptureFinished:
		header += " · finished"
	case CaptureUnavailable:
		header += " · unavailable"
	}
	put(header, theme.Accent)
	wrap(fmt.Sprintf(" Scope: %s · remote filter: %s · duration %s · byte scope %s", a.captureScopeLine(), a.captureRemoteFilterLine(), formatCaptureDuration(a.capture.Duration), a.capture.Capabilities.ByteScope), theme.Text, 2)
	wrap(" Semantics: metadata only, socket_app_bytes (application socket bytes); no packet payload captured.", theme.Muted, 1)

	if a.capture.Phase == CaptureUnavailable {
		reason := a.capture.UnavailableReason
		if reason == "" {
			reason = a.capture.Error
		}
		if reason == "" {
			reason = "capture provider unavailable"
		}
		wrap(" Capture unavailable — "+reason, theme.Warning, 3)
		dst.PutText(0, h-1, w, " Esc close · Backspace clear · q quit", theme.Muted)
		return
	}

	remaining := time.Duration(0)
	if a.capture.Phase == CaptureRunning {
		remaining = a.capture.EndsAt.Sub(a.now)
		if remaining < 0 {
			remaining = 0
		}
		secs := int(remaining / time.Second)
		if remaining%time.Second != 0 {
			secs++
		}
		status := fmt.Sprintf(" Remaining: %ds · press x to stop early", secs)
		if a.capture.stopPrompt {
			status = " Stop capture? press x to confirm stop · Esc keep running"
		}
		put(status, theme.Label)
	}

	summary := a.capture.Summary
	if a.capture.Phase == CaptureFinished && summary != nil {
		reasonLine := " Summary: " + string(summary.Reason)
		style := theme.Label
		switch summary.Reason {
		case capture.ReasonCompleted:
			reasonLine += " — capture completed"
		case capture.ReasonCancelled:
			reasonLine += " — capture cancelled/stopped early"
			style = theme.Warning
		case capture.ReasonExpired:
			reasonLine += " — capture expired at duration limit"
			style = theme.Warning
		case capture.ReasonTargetExited:
			reasonLine += " — target exited"
			style = theme.Warning
		case capture.ReasonProviderUnavailable:
			reasonLine += " — capture provider unavailable"
			style = theme.Warning
		case capture.ReasonProviderError:
			reasonLine += " — capture provider error"
			style = theme.Warning
		}
		wrap(reasonLine, style, 2)
		if summary.Message != "" {
			wrap(" Message: "+summary.Message, theme.Warning, 2)
		}
	}

	coverage := a.capture.coverage
	if a.capture.Phase == CaptureFinished && summary != nil {
		coverage = summary.Coverage
	}
	observed := coverage.ObservedInScope
	if summary != nil && summary.Observations > observed {
		observed = summary.Observations
	}
	flows := a.captureFlowList()
	flowCount := len(flows)
	if summary != nil && summary.Flows > uint64(flowCount) {
		flowCount = int(summary.Flows)
	}
	covLine := fmt.Sprintf(" Coverage: observed %d · flows %d · dropped %d · unsupported %d · out-of-scope %d",
		observed, flowCount, coverage.Dropped, coverage.Unsupported, coverage.OutOfScope)
	wrap(covLine, theme.Text, 2)
	if coverage.Dropped > 0 {
		wrap(fmt.Sprintf(" Dropped observations reported: %d — coverage is incomplete.", coverage.Dropped), theme.Warning, 2)
	}
	if coverage.Unsupported > 0 {
		wrap(fmt.Sprintf(" Unsupported observations: %d — coverage is incomplete.", coverage.Unsupported), theme.Warning, 2)
	}

	if a.capture.Phase == CaptureFinished && summary != nil {
		cleanZero := summary.Reason == capture.ReasonCompleted &&
			summary.Observations == 0 && a.capture.obsCount == 0 &&
			len(flows) == 0 && summary.Flows == 0 &&
			coverage.Dropped == 0 && coverage.Unsupported == 0 &&
			coverage.OutOfScope == 0 && coverage.ObservedInScope == 0
		if cleanZero {
			wrap(" Zero traffic — capture completed cleanly with no matching observations.", theme.Label, 2)
		} else if summary.Reason == capture.ReasonProviderUnavailable || summary.Reason == capture.ReasonProviderError {
			wrap(" Capture failed — not a successful empty capture.", theme.Warning, 2)
		} else if summary.Observations == 0 && len(flows) == 0 {
			wrap(fmt.Sprintf(" No observations retained before %s.", summary.Reason), theme.Muted, 2)
		}
	}

	if w < 110 && len(flows) > 0 {
		wrap(" Attribution: observed_in_scope · shared · unowned · aggregated", theme.Muted, 1)
	}
	wideTable := w >= 110
	if a.capture.Phase == CaptureRunning {
		if wideTable {
			put(" FIRST          LAST           PROTO LOCAL -> REMOTE SENT RECV ATTRIBUTION", theme.Label)
		} else {
			put(" FIRST    LAST     PROTO LOCAL -> REMOTE SENT RECV ATTRIBUTION", theme.Label)
		}
	} else if len(flows) > 0 {
		if wideTable {
			put(" FIRST          LAST           PROTO LOCAL -> REMOTE SENT RECV ATTRIBUTION", theme.Label)
		} else {
			put(" FIRST    LAST     PROTO LOCAL -> REMOTE SENT RECV ATTRIBUTION", theme.Label)
		}
	}

	// Virtualized flow table: only visible rows are formatted.
	visibleRows := h - 1 - line
	if visibleRows > 0 && (len(flows) > 0 || a.capture.Phase == CaptureRunning) {
		if a.capture.Scroll < 0 {
			a.capture.Scroll = 0
		}
		maxScroll := len(flows) - visibleRows
		if maxScroll < 0 {
			maxScroll = 0
		}
		if a.capture.Scroll > maxScroll {
			a.capture.Scroll = maxScroll
		}
		for i := 0; i < visibleRows && a.capture.Scroll+i < len(flows); i++ {
			f := flows[a.capture.Scroll+i]
			attr := f.Coverage
			if attr == "" {
				attr = capture.CoverageObservedInScope
			}
			var row string
			if wideTable {
				row = fmt.Sprintf(" %-12s %-12s %-5s %s -> %s %-8s %-8s %s",
					f.FirstAt.UTC().Format("15:04:05.000"),
					f.LastAt.UTC().Format("15:04:05.000"),
					f.Protocol,
					f.Local.String(),
					f.Remote.String(),
					FormatBytesCompact(f.Sent),
					FormatBytesCompact(f.Received),
					attr,
				)
			} else {
				shortAttr := "obs_scope"
				switch attr {
				case capture.CoverageShared:
					shortAttr = "shared"
				case capture.CoverageUnowned:
					shortAttr = "unowned"
				case capture.CoverageAggregated:
					shortAttr = "aggregated"
				}
				row = fmt.Sprintf(" %-8s %-8s %-5s %s->%s %s %s %s",
					f.FirstAt.UTC().Format("15:04:05"),
					f.LastAt.UTC().Format("15:04:05"),
					f.Protocol,
					f.Local.String(),
					f.Remote.String(),
					FormatBytesCompact(f.Sent),
					FormatBytesCompact(f.Received),
					shortAttr,
				)
			}
			dst.PutText(0, line+i, w, row, theme.Text)
		}
	}

	footer := " x stop · Esc stop prompt · arrows scroll · q quit"
	if a.capture.Phase == CaptureFinished || a.capture.Phase == CaptureUnavailable {
		footer = " Esc close (results retained in memory) · Backspace clear · arrows scroll · q quit"
	}
	dst.PutText(0, h-1, w, footer, theme.Muted)
}

func formatCaptureDuration(d time.Duration) string {
	if d <= 0 {
		return "10s"
	}
	secs := int(d / time.Second)
	if d%time.Second != 0 {
		secs++
	}
	return fmt.Sprintf("%ds", secs)
}
