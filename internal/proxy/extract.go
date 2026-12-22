package proxy

import (
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

var proxyEnvKeys = map[string]bool{
	"HTTP_PROXY":  true,
	"http_proxy":  true,
	"HTTPS_PROXY": true,
	"https_proxy": true,
	"ALL_PROXY":   true,
	"all_proxy":   true,
	"NO_PROXY":    true,
	"no_proxy":    true,
}

// Extract returns only allowlisted proxy launch-environment keys with
// redacted display strings. Unrelated environment values are discarded.
func Extract(environ []string) []model.ProxySetting {
	settings := make([]model.ProxySetting, 0, 4)
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" || !proxyEnvKeys[key] {
			continue
		}
		setting := model.ProxySetting{Key: key}
		switch key {
		case "NO_PROXY", "no_proxy":
			setting.Display = strings.TrimSpace(value)
			setting.State = model.Measured
		default:
			redacted := RedactURL(value)
			if redacted.Valid {
				setting.Display = redacted.Display
				setting.State = model.Measured
			} else {
				setting.Display = InvalidPlaceholder
				setting.State = model.Incomplete
				setting.Reason = "invalid proxy value"
			}
		}
		settings = append(settings, setting)
	}
	return settings
}
