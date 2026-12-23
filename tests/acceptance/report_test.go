package acceptance

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAcceptanceMatrixMapsAT01ToAT20(t *testing.T) {
	matrix := AcceptanceMatrix()
	if len(matrix) != 20 {
		t.Fatalf("matrix entries = %d, want 20", len(matrix))
	}
	seen := map[string]bool{}
	for i, entry := range matrix {
		want := "AT" + twoDigits(i+1)
		if entry.AT != want {
			t.Errorf("matrix[%d].AT = %q, want %q", i, entry.AT, want)
		}
		if seen[entry.AT] {
			t.Errorf("duplicate matrix entry %q", entry.AT)
		}
		seen[entry.AT] = true
		if strings.TrimSpace(entry.Scenario) == "" {
			t.Errorf("%s has empty scenario", entry.AT)
		}
		if len(entry.PrimaryTests) == 0 {
			t.Errorf("%s has no primary tests", entry.AT)
		}
		if len(entry.Modes) == 0 {
			t.Errorf("%s has no evidence modes", entry.AT)
		}
		for _, test := range entry.PrimaryTests {
			if strings.TrimSpace(test) == "" {
				t.Errorf("%s has blank test name", entry.AT)
			}
		}
	}
	// Copies returned by AcceptanceMatrix must not alias internal state.
	matrix[0].Modes[0] = "mutated"
	if got := AcceptanceMatrix()[0].Modes[0]; got == "mutated" {
		t.Fatal("AcceptanceMatrix returned aliased slices")
	}
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string([]rune{rune('0' + n/10), rune('0' + n%10)})
}

func TestReportDistinguishesFixtureLiveSkipsAndFailures(t *testing.T) {
	now := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	results := []Result{
		{AT: "AT02", Test: "search fixture", Mode: ModeFixture, Status: StatusPassed, Required: true},
		{AT: "AT01", Test: "host oracle", Mode: ModeLiveHost, Status: StatusPassed, Required: true},
		{AT: "AT11", Test: "docker live", Mode: ModeLiveDocker, Status: StatusSkipped, Required: false, Reason: "opt-in not requested"},
		{AT: "AT14", Test: "helper live", Mode: ModeLiveHelper, Status: StatusFailed, Required: true, Reason: "sudoers missing"},
		{AT: "AT19", Test: "standard docker", Mode: ModeLiveDocker, Status: StatusUnverified, Required: false, Reason: "not run on this host"},
	}
	report := BuildReport(now, results)
	if report.GeneratedAt != now {
		t.Fatalf("GeneratedAt = %v", report.GeneratedAt)
	}
	if len(report.Matrix) != 20 {
		t.Fatalf("report matrix entries = %d", len(report.Matrix))
	}
	if got := report.Results[0].AT; got != "AT01" {
		t.Fatalf("results not sorted deterministically: first %q", got)
	}
	wantCounts := map[string]int{
		"passed": 2, "failed": 1, "skipped": 1, "unverified": 1, "missing": 0,
		"fixture_passed": 1, "live_passed": 1, "live_skipped": 1, "required_skipped": 1,
	}
	for key, want := range wantCounts {
		if got := report.Counts[key]; got != want {
			t.Errorf("counts[%q] = %d, want %d (all=%v)", key, got, want, report.Counts)
		}
	}
	raw, err := report.JSON()
	if err != nil {
		t.Fatalf("JSON: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("JSON decode: %v", err)
	}
	for _, key := range []string{"generated_at", "matrix", "results", "counts"} {
		if _, ok := decoded[key]; !ok {
			t.Errorf("report JSON missing key %q", key)
		}
	}
	if !strings.Contains(string(raw), "AT20") {
		t.Fatalf("report JSON does not map AT20")
	}
}

func TestRequiredSkipFailDiscipline(t *testing.T) {
	t.Run("all required passed", func(t *testing.T) {
		report := BuildReport(time.Now(), []Result{
			{AT: "AT02", Test: "fixture", Mode: ModeFixture, Status: StatusPassed, Required: true},
			{AT: "AT11", Test: "docker", Mode: ModeLiveDocker, Status: StatusSkipped, Required: false, Reason: "optional"},
		})
		if err := ValidateRequired(report); err != nil {
			t.Fatalf("optional skip failed validation: %v", err)
		}
	})

	for _, tc := range []struct {
		name   string
		status TestStatus
	}{
		{"required skipped", StatusSkipped},
		{"required failed", StatusFailed},
		{"required unverified", StatusUnverified},
		{"required missing", StatusMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := BuildReport(time.Now(), []Result{
				{AT: "AT14", Test: "helper live", Mode: ModeLiveHelper, Status: tc.status, Required: true, Reason: "gate not satisfied"},
			})
			err := ValidateRequired(report)
			if err == nil {
				t.Fatalf("required %s was accepted", tc.status)
			}
			if !strings.Contains(err.Error(), "AT14") || !strings.Contains(err.Error(), "required") {
				t.Fatalf("error = %v, want AT14 required detail", err)
			}
		})
	}

	t.Run("unknown AT and mode rejected", func(t *testing.T) {
		report := BuildReport(time.Now(), []Result{
			{AT: "AT99", Test: "x", Mode: ModeFixture, Status: StatusPassed, Required: false},
			{AT: "AT01", Test: "y", Mode: EvidenceMode("made_up"), Status: StatusPassed, Required: false},
		})
		err := ValidateRequired(report)
		if err == nil || !strings.Contains(err.Error(), "AT99") || !strings.Contains(err.Error(), "made_up") {
			t.Fatalf("validation error = %v", err)
		}
	})
}
