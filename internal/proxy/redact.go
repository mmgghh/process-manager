package proxy

import (
	"net/url"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

// InvalidPlaceholder is shown instead of invalid or sensitive proxy values.
const InvalidPlaceholder = "<invalid proxy value>"

var allowedSchemes = map[string]bool{
	"http":    true,
	"https":   true,
	"socks4":  true,
	"socks4a": true,
	"socks5":  true,
	"socks5h": true,
}

// RedactURL parses a proxy URL without resolving DNS, strips userinfo, query,
// and fragment, and never echoes invalid input. Invalid values are represented
// by InvalidPlaceholder.
func RedactURL(raw string) model.ProxyURL {
	invalid := model.ProxyURL{Display: InvalidPlaceholder}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return invalid
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return invalid
	}
	scheme := strings.ToLower(parsed.Scheme)
	if !allowedSchemes[scheme] || parsed.Opaque != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return invalid
	}
	parsed.Scheme = scheme
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	host := parsed.Host
	display := parsed.String()
	if host == "" || strings.Contains(display, "@") {
		return invalid
	}
	return model.ProxyURL{
		Display: display,
		Scheme:  scheme,
		Host:    host,
		Valid:   true,
	}
}
