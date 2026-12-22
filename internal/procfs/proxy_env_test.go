package procfs_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func TestProxyEnvRedactsAndPinsIdentity(t *testing.T) {
	root := mutableFixture(t)
	environ := bytes.Join([][]byte{
		[]byte("PATH=/usr/bin:/bin"),
		[]byte("HTTP_PROXY=http://user:secret@proxy.example:8080/path?token=abc#frag"),
		[]byte("https_proxy=socks5://alice:pw@127.0.0.1:1080"),
		[]byte("NO_PROXY=localhost,127.0.0.1"),
		[]byte("UNRELATED_SECRET=topsecret"),
	}, []byte{0})
	environ = append(environ, 0)
	writeFixtureFile(t, root, "100/environ", environ)

	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: root, Clock: clock})
	reading := reader.ProxyEnv(t.Context(), fixtureID(100, 5000))
	if reading.State != model.Measured {
		t.Fatalf("ProxyEnv state = %v (%s), want Measured", reading.State, reading.Reason)
	}
	if len(reading.Settings) != 3 {
		t.Fatalf("settings = %d, want 3: %+v", len(reading.Settings), reading.Settings)
	}
	wantKeys := []string{"HTTP_PROXY", "https_proxy", "NO_PROXY"}
	for i, key := range wantKeys {
		if reading.Settings[i].Key != key {
			t.Errorf("setting[%d] key = %q, want %q", i, reading.Settings[i].Key, key)
		}
	}
	for _, setting := range reading.Settings {
		combined := setting.Key + "=" + setting.Display + "|" + setting.Reason
		for _, secret := range []string{"secret", "user:", "alice", "pw@", "token", "frag", "topsecret"} {
			if strings.Contains(combined, secret) {
				t.Errorf("ProxyEnv leaked %q in %q", secret, combined)
			}
		}
	}

	wrongIdentity := reader.ProxyEnv(t.Context(), fixtureID(100, 4999))
	if wrongIdentity.State != model.Exited {
		t.Errorf("wrong identity ProxyEnv state = %v, want Exited", wrongIdentity.State)
	}
	missing := reader.ProxyEnv(t.Context(), fixtureID(200, 7000))
	if missing.State == model.Measured {
		t.Errorf("missing environ reported Measured: %+v", missing)
	}

	deniedRoot := mutableFixture(t)
	writeFixtureFile(t, deniedRoot, "100/environ", environ)
	denied := procfs.New(procfs.Options{
		Root:  deniedRoot,
		Clock: clock,
		Hooks: procfs.Hooks{
			ReadFile: func(path string) ([]byte, error) {
				if strings.HasSuffix(filepath.ToSlash(path), "/100/environ") {
					return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
				}
				return os.ReadFile(path)
			},
		},
	})
	deniedReading := denied.ProxyEnv(t.Context(), fixtureID(100, 5000))
	if deniedReading.State != model.Denied {
		t.Errorf("denied ProxyEnv state = %v, want Denied", deniedReading.State)
	}
	if strings.Contains(deniedReading.Reason, "secret") || strings.Contains(deniedReading.Reason, "topsecret") {
		t.Errorf("denied ProxyEnv reason leaked environment: %q", deniedReading.Reason)
	}
	if len(deniedReading.Settings) != 0 {
		t.Errorf("denied ProxyEnv returned settings: %+v", deniedReading.Settings)
	}
}
