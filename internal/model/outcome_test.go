package model_test

import (
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func TestReadingStatesAreDistinct(t *testing.T) {
	states := []model.DataState{
		model.Measured,
		model.Waiting,
		model.Stale,
		model.Denied,
		model.Unavailable,
		model.Exited,
		model.Incomplete,
	}
	if len(states) != 7 {
		t.Fatalf("expected 7 data states, got %d", len(states))
	}

	seenStates := make(map[model.DataState]bool, len(states))
	seenNames := make(map[string]bool, len(states))
	for _, state := range states {
		if seenStates[state] {
			t.Errorf("duplicate data state value %d", state)
		}
		seenStates[state] = true
		if !state.Valid() {
			t.Errorf("DataState(%d).Valid() = false, want true", state)
		}
		name := state.String()
		if name == "" || name == "unknown" {
			t.Errorf("DataState(%d).String() = %q, want a stable name", state, name)
		}
		if seenNames[name] {
			t.Errorf("duplicate data state name %q", name)
		}
		seenNames[name] = true
	}
	if model.DataState(200).Valid() {
		t.Error("out-of-range DataState reported Valid")
	}

	at := time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC)
	reading := model.Reading[string]{
		Value:      "measured value",
		State:      model.Measured,
		Reason:     "ok",
		ObservedAt: at,
		Age:        2 * time.Second,
		Window:     time.Second,
	}
	if reading.Value != "measured value" || reading.State != model.Measured ||
		reading.Reason != "ok" || !reading.ObservedAt.Equal(at) ||
		reading.Age != 2*time.Second || reading.Window != time.Second {
		t.Fatalf("Reading fields did not round-trip: %+v", reading)
	}

	var zero model.Reading[int]
	if zero.State != model.Measured {
		t.Fatalf("zero Reading state = %v, want Measured", zero.State)
	}
}

func TestProcessIDEqualityIncludesStartTicks(t *testing.T) {
	id := model.ProcessID{BootID: "boot-a", PID: 1234, StartTicks: 98765}
	same := model.ProcessID{BootID: "boot-a", PID: 1234, StartTicks: 98765}
	if id != same || !id.Equal(same) {
		t.Fatal("identical ProcessIDs are not equal")
	}
	if id.IsZero() {
		t.Fatal("non-zero ProcessID reported IsZero")
	}
	if err := id.Validate(); err != nil {
		t.Fatalf("valid ProcessID failed validation: %v", err)
	}

	reused := id
	reused.StartTicks++
	if id == reused || id.Equal(reused) {
		t.Fatal("ProcessIDs with different StartTicks compared equal")
	}
	otherBoot := id
	otherBoot.BootID = "boot-b"
	if id == otherBoot || id.Equal(otherBoot) {
		t.Fatal("ProcessIDs with different BootID compared equal")
	}
	otherPID := id
	otherPID.PID++
	if id == otherPID || id.Equal(otherPID) {
		t.Fatal("ProcessIDs with different PID compared equal")
	}

	seen := map[model.ProcessID]int{id: 1}
	seen[same]++
	seen[reused] = 3
	if len(seen) != 2 || seen[id] != 2 || seen[reused] != 3 {
		t.Fatalf("ProcessID map keys did not preserve full identity: %v", seen)
	}

	var zero model.ProcessID
	if !zero.IsZero() {
		t.Fatal("zero ProcessID reported non-zero")
	}
	if zero.Validate() == nil {
		t.Fatal("zero ProcessID passed validation")
	}
	missingStart := model.ProcessID{BootID: "boot-a", PID: 1}
	if missingStart.Validate() == nil {
		t.Fatal("ProcessID without StartTicks passed validation")
	}
	missingBoot := model.ProcessID{PID: 1, StartTicks: 1}
	if missingBoot.Validate() == nil {
		t.Fatal("ProcessID without BootID passed validation")
	}
}
