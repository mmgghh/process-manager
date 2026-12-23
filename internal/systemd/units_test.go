package systemd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func TestParseUnitPath(t *testing.T) {
	cases := []struct {
		path     string
		unit     string
		unitType string
		ok       bool
	}{
		{"/org/freedesktop/systemd1/unit/nginx_2eservice", "nginx.service", "service", true},
		{"/org/freedesktop/systemd1/unit/docker_2dabc_2escope", "docker-abc.scope", "scope", true},
		{"/org/freedesktop/systemd1/unit/app_2eslice", "app.slice", "slice", true},
		{"/org/freedesktop/systemd1/unit/foo_5fbar_2eservice", "foo_bar.service", "service", true},
		{"/org/freedesktop/systemd1/unit/no-suffix", "no-suffix", "", true},
		{"/org/freedesktop/systemd1", "", "", false},
		{"/not/systemd/path", "", "", false},
	}
	for _, tc := range cases {
		unit, unitType, ok := parseUnitPath(tc.path)
		if ok != tc.ok || unit != tc.unit || unitType != tc.unitType {
			t.Errorf("parseUnitPath(%q) = %q, %q, %v; want %q, %q, %v",
				tc.path, unit, unitType, ok, tc.unit, tc.unitType, tc.ok)
		}
	}
}

func TestCgroupFallbackParsesHierarchy(t *testing.T) {
	cases := []struct {
		name      string
		content   string
		wantUnit  string
		wantType  string
		wantState model.DataState
	}{
		{
			name:      "service",
			content:   "0::/system.slice/sshd.service\n",
			wantUnit:  "sshd.service",
			wantType:  "service",
			wantState: model.Measured,
		},
		{
			name:      "nested session scope",
			content:   "0::/user.slice/user-1000.slice/session-1.scope\n",
			wantUnit:  "session-1.scope",
			wantType:  "scope",
			wantState: model.Measured,
		},
		{
			name:      "v1 systemd controller fallback",
			content:   "1:name=systemd:/system.slice/demo.service\n",
			wantUnit:  "demo.service",
			wantType:  "service",
			wantState: model.Measured,
		},
		{
			name:      "root cgroup has no unit",
			content:   "0::/\n",
			wantState: model.Unavailable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "proc")
			dir := filepath.Join(root, "100")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "cgroup"), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			got := NewCgroupFallback(procfs.Root(root)).Resolve(context.Background(), 100)
			if got.State != tc.wantState {
				t.Fatalf("state = %v (%s), want %v", got.State, got.Reason, tc.wantState)
			}
			if got.Unit != tc.wantUnit || got.UnitType != tc.wantType {
				t.Errorf("unit/type = %q/%q, want %q/%q", got.Unit, got.UnitType, tc.wantUnit, tc.wantType)
			}
			if got.Source != model.UnitSourceCgroup {
				t.Errorf("source = %q, want cgroup", got.Source)
			}
			if got.Manager != "" {
				t.Errorf("manager = %q, want empty", got.Manager)
			}
			if tc.wantState == model.Measured && got.Relationship != model.UnitRelationshipMember {
				t.Errorf("relationship = %q, want member", got.Relationship)
			}
		})
	}
}

func TestCgroupFallbackMissingFileIsUnavailableNotOwner(t *testing.T) {
	root := filepath.Join(t.TempDir(), "proc")
	if err := os.MkdirAll(filepath.Join(root, "100"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := NewCgroupFallback(procfs.Root(root)).Resolve(context.Background(), 100)
	if got.State == model.Measured {
		t.Fatalf("missing cgroup reported measured: %+v", got)
	}
	if got.Relationship == model.UnitRelationshipOwner {
		t.Fatalf("missing cgroup claimed ownership: %+v", got)
	}
	if got.Reason == "" {
		t.Error("missing cgroup has no reason")
	}
}
