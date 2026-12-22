package search

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

// MatchField names identify which process field matched a query.
const (
	MatchFieldName = "name"
	MatchFieldExe  = "exe"
	MatchFieldArgv = "argv"
)

// Match ranks, ordered from best to worst.
const (
	RankExactName     = 1
	RankExactExe      = 2
	RankNameSubstring = 3
	RankExeSubstring  = 4
	RankArgvSubstring = 5
)

// Query describes a process search. Text is matched against the reported
// process name, executable basename, and argv. MatchCase disables case folding.
// ExactName requires the whole reported name or executable basename to match.
type Query struct {
	Text      string
	MatchCase bool
	ExactName bool
}

// Result is one matching process with the field and rank that matched.
type Result struct {
	Row        model.Process
	MatchField string
	Rank       int
}

// Match applies q to one process, returning its best match field and rank.
func Match(q Query, proc model.Process) (Result, bool) {
	if q.Text == "" {
		return Result{Row: proc}, true
	}
	exeBase := filepath.Base(proc.Exe.Value)
	if proc.Exe.Value == "" {
		exeBase = ""
	}
	field := ""
	rank := 0
	set := func(f string, r int) {
		if rank == 0 || r < rank {
			field, rank = f, r
		}
	}

	if equalText(proc.Name, q.Text, q.MatchCase) {
		set(MatchFieldName, RankExactName)
	}
	if exeBase != "" && equalText(exeBase, q.Text, q.MatchCase) {
		set(MatchFieldExe, RankExactExe)
	}
	if !q.ExactName {
		if containsText(proc.Name, q.Text, q.MatchCase) {
			set(MatchFieldName, RankNameSubstring)
		}
		if exeBase != "" && containsText(exeBase, q.Text, q.MatchCase) {
			set(MatchFieldExe, RankExeSubstring)
		}
		if argvContains(proc.Args.Value, q.Text, q.MatchCase) {
			set(MatchFieldArgv, RankArgvSubstring)
		}
	}
	if rank == 0 {
		return Result{}, false
	}
	return Result{Row: proc, MatchField: field, Rank: rank}, true
}

// Apply filters and ranks all processes matching q. Results with equal rank
// are ordered by ProcessID for deterministic output.
func Apply(q Query, snap model.ProcessSnapshot) []Result {
	results := make([]Result, 0, len(snap.Processes))
	for _, proc := range snap.Processes {
		if res, ok := Match(q, proc); ok {
			results = append(results, res)
		}
	}
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Rank != results[j].Rank {
			return results[i].Rank < results[j].Rank
		}
		return compareProcessID(results[i].Row.ID, results[j].Row.ID) < 0
	})
	return results
}

func compareProcessID(a, b model.ProcessID) int {
	if a.PID != b.PID {
		if a.PID < b.PID {
			return -1
		}
		return 1
	}
	if a.StartTicks != b.StartTicks {
		if a.StartTicks < b.StartTicks {
			return -1
		}
		return 1
	}
	return strings.Compare(a.BootID, b.BootID)
}

func equalText(haystack, needle string, matchCase bool) bool {
	if haystack == "" {
		return false
	}
	if matchCase {
		return haystack == needle
	}
	return strings.EqualFold(haystack, needle)
}

func containsText(haystack, needle string, matchCase bool) bool {
	if haystack == "" || needle == "" {
		return false
	}
	if matchCase {
		return strings.Contains(haystack, needle)
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func argvContains(args []string, needle string, matchCase bool) bool {
	if len(args) == 0 || needle == "" {
		return false
	}
	joined := strings.Join(args, " ")
	return containsText(joined, needle, matchCase)
}
