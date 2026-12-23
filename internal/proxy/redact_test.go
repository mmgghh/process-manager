package proxy

import (
	"strings"
	"testing"
)

func TestRedactURLStripsCredentialsQueryFragment(t *testing.T) {
	validCases := []struct {
		raw         string
		wantDisplay string
		wantScheme  string
		wantHost    string
	}{
		{
			raw:         "http://user:secret@proxy.example:3128/path?token=abc#frag",
			wantDisplay: "http://proxy.example:3128/path",
			wantScheme:  "http",
			wantHost:    "proxy.example:3128",
		},
		{
			raw:         "socks5://alice:pw@127.0.0.1:1080",
			wantDisplay: "socks5://127.0.0.1:1080",
			wantScheme:  "socks5",
			wantHost:    "127.0.0.1:1080",
		},
		{
			raw:         "https://[::1]:8443/",
			wantDisplay: "https://[::1]:8443/",
			wantScheme:  "https",
			wantHost:    "[::1]:8443",
		},
		{
			raw:         "http://does-not-exist.invalid:3128",
			wantDisplay: "http://does-not-exist.invalid:3128",
			wantScheme:  "http",
			wantHost:    "does-not-exist.invalid:3128",
		},
	}
	for _, tc := range validCases {
		got := RedactURL(tc.raw)
		if !got.Valid {
			t.Errorf("RedactURL(%q) invalid: %+v", tc.raw, got)
			continue
		}
		if got.Display != tc.wantDisplay || got.Scheme != tc.wantScheme || got.Host != tc.wantHost {
			t.Errorf("RedactURL(%q) = %+v, want display=%q scheme=%q host=%q",
				tc.raw, got, tc.wantDisplay, tc.wantScheme, tc.wantHost)
		}
		for _, secret := range []string{"user:", "secret", "token", "frag", "alice", "pw@"} {
			if strings.Contains(got.Display+got.Scheme+got.Host, secret) {
				t.Errorf("RedactURL(%q) leaked %q in %+v", tc.raw, secret, got)
			}
		}
	}

	invalidCases := []string{
		"",
		"not a url",
		"://baduser:badpass@proxy",
		"http://baduser:badpass@",
		"http://baduser:badpass@proxy:badport",
		"ftp://baduser:badpass@proxy:21",
		"http://baduser:badpass@proxy:8080/%zz",
		"http://proxy:8080\r\nX-Injected: badpass",
	}
	for _, raw := range invalidCases {
		got := RedactURL(raw)
		if got.Valid {
			t.Errorf("RedactURL(%q) = %+v, want invalid", raw, got)
		}
		if got.Display != InvalidPlaceholder {
			t.Errorf("RedactURL(%q).Display = %q, want %q", raw, got.Display, InvalidPlaceholder)
		}
		if got.Scheme != "" || got.Host != "" {
			t.Errorf("RedactURL(%q) exposed scheme/host = %q/%q", raw, got.Scheme, got.Host)
		}
		for _, secret := range []string{"baduser", "badpass", "not a url"} {
			if strings.Contains(got.Display+got.Scheme+got.Host, secret) {
				t.Errorf("invalid URL leaked %q in %+v", secret, got)
			}
		}
	}
}

func FuzzRedactURL(f *testing.F) {
	for _, seed := range []string{
		"http://user:secret@proxy.example:3128/path?token=abc#frag",
		"socks5://alice:pw@127.0.0.1:1080",
		"https://[::1]:8443/",
		"://baduser:badpass@proxy",
		"",
		"http://proxy:8080\r\n",
		"http://\u202e:pass@proxy.example:3128",
		"http://user:pass@[::1]:1080/?q=1#frag",
		"HTTP_PROXY://bad",
		"ftp://user:pass@host:21",
		"http://user@host:8080",
		"http://host:8080/path with spaces?token=secret#frag",
		"socks5h://user:" + strings.Repeat("x", 300) + "@[fe80::1]:1080",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got := RedactURL(raw)
		if !got.Valid {
			if got.Display != InvalidPlaceholder {
				t.Fatalf("invalid URL display = %q, want placeholder", got.Display)
			}
			return
		}
		if got.Scheme == "" || got.Host == "" {
			t.Fatalf("valid URL missing scheme/host: %+v", got)
		}
		if strings.Contains(got.Scheme, "@") || strings.Contains(got.Host, "@") {
			t.Fatalf("userinfo leaked into scheme/host: %+v", got)
		}
		if strings.Contains(got.Display, "?") || strings.Contains(got.Display, "#") {
			t.Fatalf("query or fragment leaked into display: %q", got.Display)
		}
	})
}
