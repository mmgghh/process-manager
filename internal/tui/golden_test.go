package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func goldenSnapshot() model.ProcessSnapshot {
	p1 := testProc(101, 0, "nginx", "www", 12.5, 184<<20, 4<<20, "nginx", "-g", "daemon off;")
	p1.State = model.ProcessRunning
	p1.Exe = measured("/usr/sbin/nginx")
	p1.Threads = measured(4)
	p1.StartTime = testTime.Add(-(2*24*time.Hour + 4*time.Hour + 11*time.Minute))
	p1.Uptime = 2*24*time.Hour + 4*time.Hour + 11*time.Minute
	p1.Unit = model.UnitMembership{State: model.Measured, Unit: "nginx.service", UnitType: "service", Relationship: model.UnitRelationshipOwner, Source: model.UnitSourceSystemd}

	p2 := testProc(102, 101, "worker", "www", 3, 64<<20, 0, "nginx", "worker process")
	p2.State = model.ProcessSleeping
	p2.Exe = measured("/usr/sbin/nginx")
	p2.Threads = measured(2)
	p2.Unit = p1.Unit

	p3 := testProc(201, 0, "sshd", "root", 0, 12<<20, 0, "sshd", "-D")
	p3.State = model.ProcessSleeping
	p3.Exe = measured("/usr/sbin/sshd")
	p3.Threads = measured(1)
	p3.Unit = model.UnitMembership{State: model.Measured, Unit: "ssh.service", UnitType: "service", Relationship: model.UnitRelationshipOwner, Source: model.UnitSourceSystemd}

	p4 := testProc(301, 0, "café", "root", 0.4, 8<<20, 0, "café", "--flag")
	p4.State = model.ProcessStopped
	p4.Exe = measured("/usr/bin/café")
	p4.Threads = measured(1)
	p4.Unit = model.UnitMembership{State: model.Measured, Unit: "user@1000.service", UnitType: "service", Relationship: model.UnitRelationshipMember, Source: model.UnitSourceSystemd}

	return testSnapshot(p1, p2, p3, p4)
}

func goldenApp(width, height int) *App {
	snap := goldenSnapshot()
	return NewApp(AppOptions{
		Width:           width,
		Height:          height,
		Theme:           DefaultTheme(),
		Now:             testClock,
		Hostname:        "debian13",
		InitialSnapshot: &snap,
	})
}

func TestGoldenLayouts(t *testing.T) {
	cases := []struct {
		name          string
		width, height int
	}{
		{"80x24", 80, 24},
		{"120x40", 120, 40},
		{"200x50", 200, 50},
	}
	update := os.Getenv("UPDATE_GOLDEN") == "1"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := goldenApp(tc.width, tc.height)
			s := NewSurface(tc.width, tc.height)
			app.Render(s)
			got := s.Golden()
			path := filepath.Join("testdata", "layout_"+tc.name+".golden")
			if update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden %s: %v", path, err)
			}
			if string(want) != got {
				t.Fatalf("golden mismatch for %s\ngot:\n%s\nwant:\n%s", tc.name, got, string(want))
			}
			for _, line := range strings.Split(s.Text(), "\n") {
				assertSafeDisplay(t, line)
			}
		})
	}
}

func TestGoldenNoColorFixture(t *testing.T) {
	snap := goldenSnapshot()
	app := NewApp(AppOptions{
		Width: 120, Height: 40, Theme: NoColorTheme(), Now: testClock,
		Hostname: "debian13", InitialSnapshot: &snap,
	})
	s := NewSurface(120, 40)
	app.Render(s)
	update := os.Getenv("UPDATE_GOLDEN") == "1"
	path := filepath.Join("testdata", "layout_120x40_nocolor.golden")
	got := s.Golden()
	if update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	if string(want) != got {
		t.Fatalf("no-color golden mismatch\ngot:\n%s\nwant:\n%s", got, string(want))
	}
	for y := 0; y < 40; y++ {
		for x := 0; x < 120; x++ {
			st := s.Cell(x, y).Style
			if st.Fg != ColorDefault || st.Bg != ColorDefault {
				t.Fatalf("no-color golden has colored cell at %d,%d: %#v", x, y, st)
			}
		}
	}
}
