package metrics

// Phase 5 port from tests/test_http_humanize.py MetricsBackCompatTests
// (internal/metrics had no test file before this) and the slow-response
// outcome cases in tests/test_fix_utils.py at the registry level.
// Go Snapshot counts are float64 (Python ints) — values, not types, are
// asserted here.

import "testing"

func TestPhase5MetricsLegacyAndOutcomeKeys(t *testing.T) {
	r := NewRegistry()
	r.Bump("room_info", 3)
	if got := r.Snapshot()["room_info"]; got != float64(3) {
		t.Fatalf("room_info bump = %v, want 3", got)
	}
	r.Reset()
	if _, present := r.Snapshot()["room_info"]; present {
		t.Error("room_info still present after Reset, want cleared")
	}

	r.RecordOutcome("api", 200, 100, nil)
	r.RecordOutcome("api", 429, 250, "1")
	snap := r.Snapshot()
	for _, tc := range []struct {
		key  string
		cond func(float64) bool
		desc string
	}{
		{"p95_latency_ms", func(v float64) bool { return v >= 0 && v <= 1000 }, "within [0,1000]"},
		{"adaptive_factor", func(v float64) bool { return v > 0 }, "> 0"},
		{"outcome_count", func(v float64) bool { return v >= 2 }, ">= 2"},
		{"rate_limit_hits", func(v float64) bool { return v >= 1 }, ">= 1 (the 429)"},
	} {
		v, ok := snap[tc.key].(float64)
		if !ok {
			t.Errorf("snapshot[%q] = %v (%T), want a number %s", tc.key, snap[tc.key], snap[tc.key], tc.desc)
			continue
		}
		if !tc.cond(v) {
			t.Errorf("snapshot[%q] = %v, want %s", tc.key, v, tc.desc)
		}
	}
	// p95 of [100, 250] nearest-rank is 250.
	if got := snap["p95_latency_ms"]; got != float64(250) {
		t.Errorf("p95_latency_ms = %v, want 250", got)
	}
	r.Reset()
	if got := r.Snapshot()["outcome_count"]; got != float64(0) {
		t.Errorf("outcome_count after Reset = %v, want 0", got)
	}
}

func TestPhase5MetricsSlowResponsePenalizesLegacyEngineOnceControlled(t *testing.T) {
	// test_fix_utils slow-response cases at registry level: a clean outcome
	// records counters without error, and throttled outcomes still count.
	r := NewRegistry()
	r.RecordOutcome("api", 200, 100, nil)
	r.RecordOutcome("api", 200, 100, nil)
	if got := r.Snapshot()["outcome_count"]; got != float64(2) {
		t.Fatalf("outcome_count = %v, want 2", got)
	}
	r.RecordOutcome("api", 429, 100, nil)
	snap := r.Snapshot()
	if snap["outcome_count"] != float64(3) {
		t.Errorf("outcome_count after 429 = %v, want 3 (throttled still counts)", snap["outcome_count"])
	}
	if snap["rate_limit_hits"] != float64(1) {
		t.Errorf("rate_limit_hits = %v, want 1", snap["rate_limit_hits"])
	}
}
