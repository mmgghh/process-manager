package proxy

import (
	"strings"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
)

func TestExtractOnlyProxyEnvironmentKeys(t *testing.T) {
	environ := []string{
		"PATH=/usr/bin:/bin",
		"HTTP_PROXY=http://user:secret@proxy.example:8080/path?token=abc#frag",
		"https_proxy=socks5://alice:pw@[::1]:1080",
		"ALL_PROXY=socks4://bob:pw2@proxy2.example:1080",
		"NO_PROXY=localhost,127.0.0.1,.local",
		"no_proxy=example.internal",
		"HTTPS_PROXY=://baduser:badpass@leak",
		"AWS_SECRET_ACCESS_KEY=supersecret",
		"http_proxy_extra=http://ignored:9999",
		"HTTP_PROXY_EXTRA=http://ignored:8888",
		"LD_PRELOAD=/tmp/evil.so",
	}
	settings := Extract(environ)
	wantKeys := []string{"HTTP_PROXY", "https_proxy", "ALL_PROXY", "NO_PROXY", "no_proxy", "HTTPS_PROXY"}
	if len(settings) != len(wantKeys) {
		t.Fatalf("setting count = %d, want %d: %+v", len(settings), len(wantKeys), settings)
	}
	for i, key := range wantKeys {
		if settings[i].Key != key {
			t.Errorf("settings[%d].Key = %q, want %q", i, settings[i].Key, key)
		}
	}
	wantDisplays := map[string]string{
		"HTTP_PROXY":  "http://proxy.example:8080/path",
		"https_proxy": "socks5://[::1]:1080",
		"ALL_PROXY":   "socks4://proxy2.example:1080",
		"NO_PROXY":    "localhost,127.0.0.1,.local",
		"no_proxy":    "example.internal",
		"HTTPS_PROXY": InvalidPlaceholder,
	}
	for _, setting := range settings {
		want := wantDisplays[setting.Key]
		if setting.Display != want {
			t.Errorf("%s display = %q, want %q", setting.Key, setting.Display, want)
		}
		if setting.Key == "HTTPS_PROXY" {
			if setting.State == model.Measured {
				t.Errorf("invalid HTTPS_PROXY reported Measured: %+v", setting)
			}
			if setting.Reason == "" {
				t.Error("invalid HTTPS_PROXY has no reason")
			}
		} else if setting.State != model.Measured {
			t.Errorf("%s state = %v (%s), want Measured", setting.Key, setting.State, setting.Reason)
		}
		combined := setting.Key + "=" + setting.Display + "|" + setting.Reason
		for _, secret := range []string{"secret", "alice", "pw@", "pw2", "token", "frag", "badpass", "supersecret", "ignored", "evil.so"} {
			if strings.Contains(combined, secret) {
				t.Errorf("%s leaked %q in %q", setting.Key, secret, combined)
			}
		}
	}
}

func TestExtractHandlesMalformedEntries(t *testing.T) {
	settings := Extract([]string{
		"NO_EQUALS",
		"=value",
		"HTTP_PROXY=",
		"HTTPS_PROXY",
		"http_proxy=http://user:p@[::1]:3128",
		"ALL_PROXY=   ",
	})
	if len(settings) != 3 {
		t.Fatalf("setting count = %d, want 3: %+v", len(settings), settings)
	}
	if settings[0].Key != "HTTP_PROXY" || settings[0].Display != InvalidPlaceholder || settings[0].State == model.Measured {
		t.Errorf("empty HTTP_PROXY = %+v, want invalid placeholder", settings[0])
	}
	if settings[1].Key != "http_proxy" || settings[1].Display != "http://[::1]:3128" || settings[1].State != model.Measured {
		t.Errorf("http_proxy = %+v", settings[1])
	}
	if settings[2].Key != "ALL_PROXY" || settings[2].Display != InvalidPlaceholder || settings[2].State == model.Measured {
		t.Errorf("blank ALL_PROXY = %+v, want invalid placeholder", settings[2])
	}
	for _, setting := range settings {
		if strings.Contains(setting.Display+setting.Reason, "user") || strings.Contains(setting.Display+setting.Reason, "p@") {
			t.Errorf("malformed extraction leaked credentials: %+v", setting)
		}
	}
}
