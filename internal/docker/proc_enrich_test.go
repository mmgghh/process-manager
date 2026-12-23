package docker

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func TestInspectEnrichesProcfsFields(t *testing.T) {
	procRoot := t.TempDir()
	cgroupRoot := t.TempDir()
	pidDir := filepath.Join(procRoot, "4242")
	if err := os.MkdirAll(filepath.Join(pidDir, "ns"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "status"), []byte("Name:\tpython3\nNSpid:\t4242\t17\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "cgroup"), []byte("0::/user.slice/docker-test.scope\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cgDir := filepath.Join(cgroupRoot, "user.slice", "docker-test.scope")
	if err := os.MkdirAll(cgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nsFile := filepath.Join(pidDir, "ns", "net")
	if err := os.WriteFile(nsFile, []byte("netns"), 0o644); err != nil {
		t.Fatal(err)
	}
	cgInfo, err := os.Stat(cgDir)
	if err != nil {
		t.Fatal(err)
	}
	nsInfo, err := os.Stat(nsFile)
	if err != nil {
		t.Fatal(err)
	}
	wantCG := uint64(cgInfo.Sys().(*syscall.Stat_t).Ino)
	wantNS := uint64(nsInfo.Sys().(*syscall.Stat_t).Ino)
	if wantCG == 0 || wantNS == 0 {
		t.Fatal("test inodes unavailable")
	}

	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	socket := filepath.Join(t.TempDir(), "docker.sock")
	server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/version":
			writeFixture(t, w, "version.json")
		case "/v1.47/containers/" + id + "/json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"Id":%q,"Name":"/work","State":{"Status":"running","Running":true,"Pid":4242,"StartedAt":"2026-12-23T01:02:03Z"},"Config":{"Image":"img","Labels":{}},"HostConfig":{"NetworkMode":"bridge"},"NetworkSettings":{"Ports":{}}}`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := newClientWithOptions(engineForSocket(socket), ClientOptions{
		ProcRoot:   procRoot,
		CgroupRoot: cgroupRoot,
		Now:        time.Now,
	})
	got := client.Container(context.Background(), id)
	if got.DataState != model.Measured {
		t.Fatalf("container state = %v reason=%q", got.DataState, got.Reason)
	}
	if got.ContainerPID != 17 {
		t.Fatalf("ContainerPID = %d, want 17", got.ContainerPID)
	}
	if got.CgroupID != wantCG {
		t.Fatalf("CgroupID = %d, want %d", got.CgroupID, wantCG)
	}
	if got.NetNSInode != wantNS {
		t.Fatalf("NetNSInode = %d, want %d", got.NetNSInode, wantNS)
	}
	if got.HostPID != 4242 {
		t.Fatalf("HostPID = %d", got.HostPID)
	}
}

func TestInspectProcfsEnrichmentIsBestEffortAndRejectsTraversal(t *testing.T) {
	procRoot := t.TempDir()
	cgroupRoot := t.TempDir()
	pidDir := filepath.Join(procRoot, "77")
	if err := os.MkdirAll(pidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "status"), []byte("Pid:\t77\nNSpid:\t77\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "cgroup"), []byte("0::/../../escape\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A sibling directory outside cgroupRoot that traversal must not resolve.
	if err := os.MkdirAll(filepath.Join(cgroupRoot, "escape"), 0o755); err != nil {
		t.Fatal(err)
	}
	container := model.Container{HostPID: 77, DataState: model.Measured}
	client := newClientWithOptions(engineForSocket("/nonexistent.sock"), ClientOptions{ProcRoot: procRoot, CgroupRoot: cgroupRoot})
	client.enrichContainerFromProc(&container)
	if container.ContainerPID != 0 || container.CgroupID != 0 || container.NetNSInode != 0 {
		t.Fatalf("unexpected enrichment = %+v", container)
	}

	// A full NSpid list with only the host PID does not set ContainerPID.
	if err := os.WriteFile(filepath.Join(pidDir, "status"), []byte("NSpid:\t77\t77\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	container = model.Container{HostPID: 77, DataState: model.Measured}
	client.enrichContainerFromProc(&container)
	if container.ContainerPID != 0 {
		t.Fatalf("same NSpid set ContainerPID=%d", container.ContainerPID)
	}

	// Root cgroup path is not a container scope.
	if p, ok := parseCgroupV2Path([]byte("0::/\n")); ok || p != "" {
		t.Fatalf("root cgroup accepted: %q", p)
	}
	if p, ok := parseCgroupV2Path([]byte("1:name=systemd:/x\n")); ok || p != "" {
		t.Fatalf("hybrid cgroup accepted: %q", p)
	}
	if p, ok := parseCgroupV2Path([]byte("0::/user.slice/pod.scope\n")); !ok || !strings.HasPrefix(p, "/user.slice/") {
		t.Fatalf("valid cgroup rejected: %q %v", p, ok)
	}
}
