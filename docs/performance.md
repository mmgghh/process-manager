# Performance Report

This is the Phase 3 (Tasks 7–9) first version of the performance record. Task 20
will finalize the full release evidence (first-frame measurements, live host
stress, and all release-gate runs).

## Machine and toolchain

- Host: `mg1`, Debian GNU/Linux 13 (trixie), kernel
  `6.12.121+deb13-amd64` (2026-12-06), x86_64
- CPU: Intel(R) Core(TM) i7-6500U CPU @ 2.50GHz, 4 logical CPUs (2 cores × 2 threads)
- Memory: 15 GiB RAM, no swap
- Go: `go1.26.0 linux/amd64`
- UI library: `github.com/gdamore/tcell/v3 v3.6.0`
- Date measured: 2026-12-23

All results below are from deterministic synthetic fixtures run as an ordinary
unprivileged user; they are not a substitute for the opt-in real-host stress
measurement required by Task 20.

## Input-to-render budget (5,000 synthetic process rows)

Test: `TestNavigation5000RowsWithinBudget` in `internal/tui/perf_test.go`.
It synthesizes 5,000 process rows and drives 200 navigation key events
(up/down, `j`/`k`, PageUp/PageDown, Home/End), timing `App.Update` plus
`App.Render` into a 120×40 `Surface` for each event.

Measured on the machine above:

- p95 event-to-rendered-frame: **0.68 ms** (680.446 µs)
- max over 200 events: **1.02 ms** (1.024454 ms)
- budget: p95 ≤ 100 ms — **PASS** (over 100× headroom)

Verification command:

```sh
GOTOOLCHAIN=go1.26.0 go test -count=1 -run TestNavigation5000RowsWithinBudget -v ./internal/tui
GOTOOLCHAIN=go1.26.0 go test -count=1 -run TestNavigation5000RowsWithinBudget -count=5 ./internal/tui
```

Both passed; the `-count=5` run completed in 1.9 s.

## Benchmarks (5,000 rows / 5,000 threads)

Command:

```sh
GOTOOLCHAIN=go1.26.0 go test -run=^$ -bench 'BenchmarkProcessListRender5000|BenchmarkSearch5000|BenchmarkThreadList5000' -benchmem -benchtime=2s ./internal/tui
```

| Benchmark | Time/op | Memory/op | Allocs/op |
| --- | --- | --- | --- |
| `BenchmarkProcessListRender5000` | 348,616 ns (~0.35 ms) | 15,449 B | 1,171 |
| `BenchmarkSearch5000` | 2,866,590 ns (~2.87 ms) | 4,725,984 B | 5,005 |
| `BenchmarkThreadList5000` | 174,365 ns (~0.17 ms) | 6,936 B | 526 |

Notes:

- `BenchmarkProcessListRender5000` renders a 120×40 frame from a 5,000-row
  snapshot; only visible rows are formatted (virtualized).
- `BenchmarkSearch5000` runs `search.Apply` over 5,000 processes; allocations
  come from the ranked `Result` slice and per-result matching.
- `BenchmarkThreadList5000` renders the details Threads tab for one process
  with 5,000 threads; only the visible thread window is formatted.

## Synthetic memory probe

A temporary probe built a 5,000-process snapshot, a 5,000-thread list, an
`App`, and rendered a 120×40 frame, then read `/proc/self/status`:

- `VmHWM`: 32,204 kB (~31.4 MiB)

The release budget is RSS ≤ 128 MiB with 5,000 synthetic rows. The probe is
evidence for the fixture path only; Task 20 will re-measure with the final
application and live workloads.

## Watch, pause, and stale-generation lifecycle

Deterministic fake-clock/timer tests cover the watch lifecycle:

- `internal/collector/coordinator_test.go`:
  - `TestOneInFlightRefreshPerScope` — one active refresh per scope, coalesced
    capacity-one pending trigger.
  - `TestRefreshDoesNotOverlapAfterSlowTick` — next automatic list refresh is
    scheduled one second after completion, never on a catch-up/overlap ticker.
  - `TestStaleGenerationCannotUpdateCurrentView`,
    `TestCancelDetailOnTargetChange`,
    `TestSlowDetailDoesNotBlockListRefresh`.
  - `TestCoordinatorPauseStopsAutoRefreshAndResumeRefreshesImmediately`.
- `internal/tui/watch_test.go`:
  - `TestSlowScanKeepsInputResponsiveAndShowsAge` — input-to-render remains
    under 100 ms while a slow scan is blocked, and the previous data age is
    displayed.
  - `TestPauseStopsAutomaticRefreshButAdvancesAgeLabel`,
    `TestResumeTriggersImmediateRefresh`,
    `TestSelectionSurvivesReorderByProcessID`.

## Verification summary for this measurement run

```sh
GOTOOLCHAIN=go1.26.0 go test -count=1 ./...
GOTOOLCHAIN=go1.26.0 go test -count=1 -race ./internal/collector ./internal/tui ./internal/search
GOTOOLCHAIN=go1.26.0 go test -run=^$ -fuzz=FuzzSanitizeDisplay -fuzztime=3s ./internal/tui
GOTOOLCHAIN=go1.26.0 go vet ./...
gofmt -l .
make build
```

All passed; see the Phase 3 progress report for live PTY smoke output and
per-task details.
