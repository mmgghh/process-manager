package search

import (
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
)

func pid(pid int, ticks uint64) model.ProcessID {
	return model.ProcessID{BootID: "boot-1", PID: pid, StartTicks: ticks}
}

func readingString(s string) model.Reading[string] {
	return model.Reading[string]{Value: s, State: model.Measured}
}

func readingArgs(args ...string) model.Reading[[]string] {
	return model.Reading[[]string]{Value: args, State: model.Measured}
}

func proc(id int, ticks uint64, name, exe string, args ...string) model.Process {
	return model.Process{
		ID:   pid(id, ticks),
		Name: name,
		Exe:  readingString(exe),
		Args: readingArgs(args...),
	}
}

func TestSearchMatchFieldAndRank(t *testing.T) {
	snap := model.ProcessSnapshot{
		State: model.Measured,
		Processes: []model.Process{
			proc(60, 100, "unrelated", "/usr/bin/unrelated", "unrelated"),
			proc(50, 100, "curl", "/usr/bin/curl", "curl", "https://nginx.example"),
			proc(40, 100, "helper", "/usr/bin/nginx-helper", "helper"),
			proc(30, 100, "nginx-worker", "/usr/bin/other", "worker"),
			proc(20, 100, "worker", "/usr/bin/nginx", "worker"),
			proc(10, 100, "nginx", "/usr/sbin/nginx", "nginx", "-g", "daemon off;"),
		},
	}
	results := Apply(Query{Text: "nginx"}, snap)
	if len(results) != 5 {
		t.Fatalf("got %d results, want 5: %#v", len(results), results)
	}
	wantPIDs := []int{10, 20, 30, 40, 50}
	wantFields := []string{MatchFieldName, MatchFieldExe, MatchFieldName, MatchFieldExe, MatchFieldArgv}
	wantRank := []int{RankExactName, RankExactExe, RankNameSubstring, RankExeSubstring, RankArgvSubstring}
	for i := range wantPIDs {
		if results[i].Row.ID.PID != wantPIDs[i] {
			t.Fatalf("result %d pid = %d, want %d (all=%#v)", i, results[i].Row.ID.PID, wantPIDs[i], results)
		}
		if results[i].MatchField != wantFields[i] {
			t.Errorf("result %d field = %q, want %q", i, results[i].MatchField, wantFields[i])
		}
		if results[i].Rank != wantRank[i] {
			t.Errorf("result %d rank = %d, want %d", i, results[i].Rank, wantRank[i])
		}
	}
}

func TestSearchMatchFieldRanksAndTieBreak(t *testing.T) {
	// Build one row for each rank plus equal-rank rows to check ProcessID tie-break.
	snap := model.ProcessSnapshot{
		State: model.Measured,
		Processes: []model.Process{
			proc(60, 100, "myalpha", "/bin/other", "x"),                        // name substring
			proc(50, 100, "beta", "/bin/alpha-helper", "beta"),                 // exe substring
			proc(40, 100, "gamma", "/bin/gamma", "gamma", "--target", "alpha"), // argv substring
			proc(30, 100, "alpha-extra", "/bin/other", "x"),                    // name substring
			proc(20, 100, "notalpha", "/bin/other", "x"),                       // name substring
			proc(10, 100, "xalpha", "/bin/other", "x"),                         // name substring
		},
	}
	results := Apply(Query{Text: "alpha"}, snap)
	if len(results) != 6 {
		t.Fatalf("got %d results, want 6", len(results))
	}
	// Name substring results all rank equal and tie-break by ProcessID.
	gotPIDs := []int{}
	for _, r := range results {
		if r.Rank == RankNameSubstring {
			gotPIDs = append(gotPIDs, r.Row.ID.PID)
		}
	}
	wantPIDs := []int{10, 20, 30, 60}
	if len(gotPIDs) != len(wantPIDs) {
		t.Fatalf("name substring pids = %v, want %v", gotPIDs, wantPIDs)
	}
	for i := range wantPIDs {
		if gotPIDs[i] != wantPIDs[i] {
			t.Fatalf("tie-break pids = %v, want %v", gotPIDs, wantPIDs)
		}
	}
	// Exe substring process 50 and argv substring process 40 rank after name.
	if results[4].MatchField != MatchFieldExe || results[4].Rank != RankExeSubstring {
		t.Errorf("exe substring result = %#v", results[4])
	}
	if results[5].MatchField != MatchFieldArgv || results[5].Rank != RankArgvSubstring {
		t.Errorf("argv substring result = %#v", results[5])
	}
}

func TestSearchExactNameVsExeBasename(t *testing.T) {
	snap := model.ProcessSnapshot{
		State: model.Measured,
		Processes: []model.Process{
			proc(1, 1, "python", "/usr/bin/python3", "python"),
			proc(2, 1, "python3", "/usr/bin/python", "python3"),
			proc(3, 1, "python3", "/usr/bin/python3", "python3"),
			proc(4, 1, "Python", "/usr/bin/Python", "Python"),
		},
	}
	exact := Apply(Query{Text: "python", ExactName: true}, snap)
	// Exact name matches process 1; exact exe basename matches process 2.
	// Process 3 has python3 in both name and exe basename, so exact must leave it out.
	// Process 4 differs in case and is excluded by default case-insensitive?
	// Default is case-insensitive, so process 4 matches too; place it after
	// exact case ties by ProcessID.
	if len(exact) != 3 {
		t.Fatalf("exact results = %#v, want 3", exact)
	}
	seen := map[int]string{}
	for _, r := range exact {
		seen[r.Row.ID.PID] = r.MatchField
	}
	if seen[1] != MatchFieldName {
		t.Errorf("pid 1 match = %q, want name", seen[1])
	}
	if seen[2] != MatchFieldExe {
		t.Errorf("pid 2 match = %q, want exe", seen[2])
	}
	if _, ok := seen[3]; ok {
		t.Errorf("exact python must not match python3: %#v", exact)
	}
	if exact[0].Rank != RankExactName || exact[0].Row.ID.PID != 1 {
		t.Errorf("exact name should rank ahead of exact exe: %#v", exact)
	}

	// MatchCase excludes differing case for both exact and substring.
	caseExact := Apply(Query{Text: "python", ExactName: true, MatchCase: true}, snap)
	if len(caseExact) != 2 {
		t.Fatalf("match-case exact results = %#v, want 2", caseExact)
	}
	for _, r := range caseExact {
		if r.Row.ID.PID == 4 {
			t.Errorf("MatchCase exact matched wrong case: %#v", r)
		}
	}
	caseSub := Apply(Query{Text: "Python", MatchCase: true}, snap)
	if len(caseSub) != 1 || caseSub[0].Row.ID.PID != 4 {
		t.Fatalf("MatchCase substring = %#v", caseSub)
	}
	insensitive := Apply(Query{Text: "python"}, snap)
	if len(insensitive) != 4 {
		t.Fatalf("case-insensitive results = %d, want 4", len(insensitive))
	}
}

func TestSearchTruncatedCommAndFullExeAndArgv(t *testing.T) {
	snap := model.ProcessSnapshot{
		State: model.Measured,
		Processes: []model.Process{
			{ID: pid(1, 1), Name: "very-long-trunc", Exe: readingString("/usr/local/bin/full-executable-name"), Args: readingArgs("x")},
			{ID: pid(2, 1), Name: "worker", Exe: readingString("/usr/bin/w"), Args: readingArgs("worker", "--flag=unique-argument-token")},
		},
	}
	byComm := Apply(Query{Text: "trunc"}, snap)
	if len(byComm) != 1 || byComm[0].Row.ID.PID != 1 || byComm[0].MatchField != MatchFieldName {
		t.Fatalf("truncated comm search = %#v", byComm)
	}
	byExe := Apply(Query{Text: "full-executable-name"}, snap)
	if len(byExe) != 1 || byExe[0].Row.ID.PID != 1 || byExe[0].MatchField != MatchFieldExe {
		t.Fatalf("full exe search = %#v", byExe)
	}
	byArgv := Apply(Query{Text: "unique-argument-token"}, snap)
	if len(byArgv) != 1 || byArgv[0].Row.ID.PID != 2 || byArgv[0].MatchField != MatchFieldArgv {
		t.Fatalf("argv search = %#v", byArgv)
	}
	byArgvSpace := Apply(Query{Text: "worker --flag"}, snap)
	if len(byArgvSpace) != 1 || byArgvSpace[0].MatchField != MatchFieldArgv {
		t.Fatalf("argv boundary search = %#v", byArgvSpace)
	}
}

func TestSearchInvalidUTF8DoesNotPanic(t *testing.T) {
	snap := model.ProcessSnapshot{
		State: model.Measured,
		Processes: []model.Process{
			{ID: pid(1, 1), Name: "bad\xffworker", Exe: readingString("/bin/bad\xffexe"), Args: readingArgs("\xffarg", "ok")},
			{ID: pid(2, 1), Name: "\xff\xfe", Exe: readingString("/bin/\xc3"), Args: readingArgs()},
		},
	}
	for _, q := range []Query{
		{Text: "worker"},
		{Text: "bad\xff"},
		{Text: "\xff", MatchCase: true},
		{Text: "\xff", ExactName: true},
		{Text: "exe"},
		{Text: ""},
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("Apply(%q) panicked: %v", q.Text, r)
				}
			}()
			_ = Apply(q, snap)
		}()
	}
	res := Apply(Query{Text: "worker"}, snap)
	if len(res) != 1 || res[0].Row.ID.PID != 1 {
		t.Fatalf("invalid UTF-8 valid search = %#v", res)
	}
}

func TestSearchEmptyQueryReturnsAllStable(t *testing.T) {
	snap := model.ProcessSnapshot{
		Processes: []model.Process{
			proc(20, 1, "b", "/bin/b"),
			proc(10, 1, "a", "/bin/a"),
		},
	}
	res := Apply(Query{}, snap)
	if len(res) != 2 || res[0].Row.ID.PID != 10 || res[1].Row.ID.PID != 20 {
		t.Fatalf("empty query results = %#v", res)
	}
	for _, r := range res {
		if r.Rank != 0 || r.MatchField != "" {
			t.Errorf("empty query result metadata = %#v", r)
		}
	}
}
