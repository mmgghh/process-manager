package acceptance

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// EvidenceMode distinguishes deterministic fixture coverage from each live
// opt-in environment and package checks.
type EvidenceMode string

const (
	ModeFixture     EvidenceMode = "fixture"
	ModeLiveHost    EvidenceMode = "live_host"
	ModeLiveDocker  EvidenceMode = "live_docker"
	ModeLiveHelper  EvidenceMode = "live_helper"
	ModeLiveCapture EvidenceMode = "live_capture"
	ModeLiveStress  EvidenceMode = "live_stress"
	ModePackage     EvidenceMode = "package"
)

// MatrixEntry maps one acceptance traceability ID to its primary automated
// coverage and applicable evidence modes.
type MatrixEntry struct {
	AT           string         `json:"at"`
	Scenario     string         `json:"scenario"`
	PrimaryTests []string       `json:"primary_tests"`
	Modes        []EvidenceMode `json:"modes"`
}

// AcceptanceMatrix returns the AT01–AT20 traceability matrix. It is the single
// source for acceptance/report checks so no scenario ID can silently disappear.
func AcceptanceMatrix() []MatrixEntry {
	entries := []MatrixEntry{
		{"AT01", "Known ordinary process fields and argv boundaries", []string{"TestStatParsesCommWithParensAndSpaces", "TestDetailExecutableAndArgsWithDeniedFields", "TestLiveHostProcessAndSocketOracle"}, []EvidenceMode{ModeFixture, ModeLiveHost}},
		{"AT02", "Search substring, Match case, Exact name, truncated name/exe, argv field", []string{"TestSearchInputMatchCaseExactNameAndEsc", "TestSearchMatchFieldRanksAndTieBreak"}, []EvidenceMode{ModeFixture}},
		{"AT03", "PID reuse, exit mid-read, last reading Exited, stale generation", []string{"TestPIDReuseStartsFreshBaseline", "TestExitedSelectedProcessKeepsLastReadingMarkedExited", "TestUpdateGenerationAndTargetStalenessRejected"}, []EvidenceMode{ModeFixture}},
		{"AT04", "Argv reveal/reset and inert control bytes in argv/labels", []string{"TestArgvRevealedOnlyByVAndResetsOnTargetChangeAndClose", "TestAT04InjectedArgvControlBytesNeverAffectSurface", "TestSecuritySentinelSecretsAndControlsNeverLeakInRenderedCells"}, []EvidenceMode{ModeFixture}},
		{"AT05", "Sleeping/stopped states, recent CPU filter, tree, kernel toggle, threads", []string{"TestFilterOwnerUnitStateRecentCPU", "TestTreeToggleWithContextAncestors", "TestKernelThreadToggle", "TestDetailOverviewAndThreadsRender"}, []EvidenceMode{ModeFixture}},
		{"AT06", "CPU window, first sample, RSS/PSS/swap units and missing labels", []string{"TestCPUTicksUseKernelClockTickAndMonotonicWindow", "TestFirstCPUSampleIsWaiting", "TestPSSAndSwapFromSmapsRollup", "TestLiveHostProcessAndSocketOracle"}, []EvidenceMode{ModeFixture, ModeLiveHost}},
		{"AT07", "Slow scan responsive input and typed denied/missing reasons", []string{"TestSlowScanKeepsInputResponsiveAndShowsAge", "TestDetailDeniedAndMissingStatesRenderLabels", "TestMissingRestrictedStaleAndNoColorLabels"}, []EvidenceMode{ModeFixture}},
		{"AT08", "Selection continuity, pause, delayed stale results rejected", []string{"TestSelectionSurvivesReorderByProcessID", "TestPauseStopsAutomaticRefreshButAdvancesAgeLabel", "TestStaleGenerationCannotUpdateCurrentView"}, []EvidenceMode{ModeFixture}},
		{"AT09", "5,000 process rows and 5,000 threads navigation and refresh", []string{"TestNavigation5000RowsWithinBudget", "TestThreadList5000MemoryAndNavigation", "TestSynthetic5000RowsRSSWithinBudget", "TestLiveStress5000ProcessesAndThreads"}, []EvidenceMode{ModeFixture, ModeLiveStress}},
		{"AT10", "TCP/UDP same port, listener ordering, remote detail, shared owners", []string{"TestPortsLensRowsCollisionSortingAndDetail", "TestListenerAndUnconnectedUDPSortFirst", "TestLiveHostProcessAndSocketOracle"}, []EvidenceMode{ModeFixture, ModeLiveHost}},
		{"AT11", "Docker published loopback port mapping, PID translation, attribution", []string{"TestDockerLiveModeAssertionsWorkloadAndCleanup", "TestSnapshotParsesInspectPortsAndRootlessSecurityOptions"}, []EvidenceMode{ModeFixture, ModeLiveDocker}},
		{"AT12", "TCP rate delta, first sample, reset, shared, unavailable, UDP labels", []string{"TestTCPRateDelta", "TestFirstSampleAndResetAreWaiting", "TestPortsSearchFiltersAndRateLabels"}, []EvidenceMode{ModeFixture, ModeLiveHost}},
		{"AT13", "Proxy launch vs observed evidence, redaction, loopback endpoint", []string{"TestProxyTabSeparatesLaunchSettingsAndObservedEvidence", "TestEvidenceSeparatesLaunchSettingsAndObservedPeersWithoutCredentials", "TestLiveHostProcessAndSocketOracle"}, []EvidenceMode{ModeFixture, ModeLiveHost}},
		{"AT14", "Approve/deny, restricted refresh, close/navigation/identity rejection", []string{"TestApprovalShowsTargetScopeOperationsAndTTL", "TestApprovedProcessAutoRefreshesWhileViewActive", "TestLiveHelperApprovalRefreshRejectionAndCleanup"}, []EvidenceMode{ModeFixture, ModeLiveHelper}},
		{"AT15", "Short TCP/UDP capture between refreshes; process/port/container scopes", []string{"TestCaptureShortFlowWithinInterval", "TestDurationAndRemoteFilterBounds", "TestLiveCaptureScopesShortFlowsAndFilters"}, []EvidenceMode{ModeFixture, ModeLiveCapture}},
		{"AT16", "Capture default 10s, early stop, cancel/timeout/view close cleanup", []string{"TestCaptureDefaultsToTenSeconds", "TestCaptureEarlyStopShowsCancelledSummary", "TestLiveCaptureDefaultEarlyStopTimeoutAndTargetExit"}, []EvidenceMode{ModeFixture, ModeLiveCapture}},
		{"AT17", "Missing tool, denied access, drops distinct from successful zero", []string{"TestCapabilitiesDistinguishMissingDeniedUnsupportedAndReady", "TestDropsReportedSeparately", "TestMissingToolIsNotShownAsEmptyCapture", "TestLiveCaptureDeniedAndDropsDistinction"}, []EvidenceMode{ModeFixture, ModeLiveCapture}},
		{"AT18", "Package install/remove and per-user installer", []string{"deb-smoke.sh", "user-install_test.sh"}, []EvidenceMode{ModePackage}},
		{"AT19", "Rootless and standard Docker live mode assertions and cleanup", []string{"TestDockerLiveModeAssertionsWorkloadAndCleanup"}, []EvidenceMode{ModeLiveDocker}},
		{"AT20", "Acceptance report maps AT01–AT20 with skip/fail discipline", []string{"TestAcceptanceMatrixMapsAT01ToAT20", "TestReportDistinguishesFixtureLiveSkipsAndFailures", "TestRequiredSkipFailDiscipline"}, []EvidenceMode{ModeFixture}},
	}
	for i := range entries {
		entries[i].PrimaryTests = append([]string(nil), entries[i].PrimaryTests...)
		entries[i].Modes = append([]EvidenceMode(nil), entries[i].Modes...)
	}
	return entries
}

// TestStatus is the outcome of one acceptance evidence result.
type TestStatus string

const (
	StatusPassed     TestStatus = "passed"
	StatusFailed     TestStatus = "failed"
	StatusSkipped    TestStatus = "skipped"
	StatusUnverified TestStatus = "unverified"
	StatusMissing    TestStatus = "missing"
)

// Result records one test/evidence item for a traceability ID.
type Result struct {
	AT       string       `json:"at"`
	Test     string       `json:"test"`
	Mode     EvidenceMode `json:"mode"`
	Status   TestStatus   `json:"status"`
	Required bool         `json:"required"`
	Reason   string       `json:"reason,omitempty"`
}

// Report is the machine-readable acceptance summary.
type Report struct {
	GeneratedAt time.Time      `json:"generated_at"`
	Matrix      []MatrixEntry  `json:"matrix"`
	Results     []Result       `json:"results"`
	Counts      map[string]int `json:"counts"`
}

// BuildReport assembles a deterministic report with per-status counts.
func BuildReport(now time.Time, results []Result) Report {
	ordered := append([]Result(nil), results...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].AT != ordered[j].AT {
			return ordered[i].AT < ordered[j].AT
		}
		if ordered[i].Mode != ordered[j].Mode {
			return ordered[i].Mode < ordered[j].Mode
		}
		return ordered[i].Test < ordered[j].Test
	})
	counts := map[string]int{
		string(StatusPassed):     0,
		string(StatusFailed):     0,
		string(StatusSkipped):    0,
		string(StatusUnverified): 0,
		string(StatusMissing):    0,
		"fixture_passed":         0,
		"live_passed":            0,
		"live_skipped":           0,
		"required_skipped":       0,
	}
	for _, r := range ordered {
		switch r.Status {
		case StatusPassed, StatusFailed, StatusSkipped, StatusUnverified, StatusMissing:
			counts[string(r.Status)]++
		default:
			counts[string(StatusFailed)]++
		}
		if r.Status == StatusPassed && r.Mode == ModeFixture {
			counts["fixture_passed"]++
		}
		if r.Status == StatusPassed && r.Mode != ModeFixture && r.Mode != ModePackage {
			counts["live_passed"]++
		}
		if r.Status == StatusSkipped && r.Mode != ModeFixture {
			counts["live_skipped"]++
		}
		if r.Required && r.Status != StatusPassed {
			counts["required_skipped"]++
		}
	}
	return Report{
		GeneratedAt: now,
		Matrix:      AcceptanceMatrix(),
		Results:     ordered,
		Counts:      counts,
	}
}

// ValidateRequired fails when a required result is skipped, failed, missing,
// unverified, or references an unknown AT/mode. Optional skips are allowed and
// remain visible in Results/Counts instead of being treated as passes.
func ValidateRequired(r Report) error {
	knownAT := make(map[string]bool)
	for _, entry := range AcceptanceMatrix() {
		knownAT[entry.AT] = true
	}
	knownMode := map[EvidenceMode]bool{
		ModeFixture: true, ModeLiveHost: true, ModeLiveDocker: true,
		ModeLiveHelper: true, ModeLiveCapture: true, ModeLiveStress: true, ModePackage: true,
	}
	var problems []string
	for _, res := range r.Results {
		if !knownAT[res.AT] {
			problems = append(problems, fmt.Sprintf("unknown AT %q", res.AT))
		}
		if !knownMode[res.Mode] {
			problems = append(problems, fmt.Sprintf("%s %s: unknown mode %q", res.AT, res.Test, res.Mode))
		}
		if !res.Required {
			continue
		}
		if res.Status != StatusPassed {
			reason := res.Reason
			if reason == "" {
				reason = "required evidence did not pass"
			}
			problems = append(problems, fmt.Sprintf("%s %s (%s): %s: %s", res.AT, res.Test, res.Mode, res.Status, reason))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("acceptance required evidence failed: %s", strings.Join(problems, "; "))
	}
	return nil
}

// JSON encodes the report deterministically for release tooling.
func (r Report) JSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}
