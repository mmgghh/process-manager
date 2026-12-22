package buildinfo

import (
	"strings"
	"testing"
)

func TestBuildInfoDefaultsAndRender(t *testing.T) {
	if Version == "" {
		t.Fatal("Version is empty")
	}
	if Version != "dev" {
		t.Fatalf("Version default = %q, want %q", Version, "dev")
	}
	if Commit == "" {
		t.Fatal("Commit is empty")
	}
	if GoVersion == "" {
		t.Fatal("GoVersion is empty")
	}

	rendered := Render()
	for _, want := range []string{Version, Commit, GoVersion} {
		if !strings.Contains(rendered, want) {
			t.Errorf("Render() = %q, missing %q", rendered, want)
		}
	}
}
