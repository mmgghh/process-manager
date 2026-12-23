package acceptance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDockerCLISeparatesDaemonWarningsFromStdout(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "docker")
	body := `#!/usr/bin/env bash
set -euo pipefail
if [[ "${1:-}" == "fail" ]]; then
  echo "stderr diagnostic" >&2
  exit 7
fi
echo 'WARNING: IPv4 forwarding is disabled. Networking will not work.' >&2
printf 'fec019f6c76edb7c30d55000f0c8c671a530c5755f65cfded42e9a3521ad09ae\n'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, err := dockerCLI("/tmp/unused-docker.sock", 2*time.Second, "create")
	if err != nil {
		t.Fatalf("dockerCLI create with stderr warning failed: %v (%s)", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "fec019f6c76edb7c30d55000f0c8c671a530c5755f65cfded42e9a3521ad09ae" {
		t.Fatalf("dockerCLI stdout = %q, want clean container ID without stderr warning", got)
	}

	out, err = dockerCLI("/tmp/unused-docker.sock", 2*time.Second, "fail")
	if err == nil {
		t.Fatal("dockerCLI failure unexpectedly succeeded")
	}
	if !strings.Contains(string(out), "stderr diagnostic") {
		t.Fatalf("dockerCLI failure output omitted stderr diagnostic: %q", out)
	}
}
