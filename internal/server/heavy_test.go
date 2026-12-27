package server

import (
	"fmt"
	"testing"
)

// Regression for BUG-2 (Bug Hunter): pruning evicted arbitrary finished
// jobs (map order), so the just-finished job a UI is polling could be
// deleted first. Pruning must evict the OLDEST finished jobs first,
// retaining the newest 150 finished (mirroring Python _heavy_submit)
// regardless of how many unfinished jobs exist.
func TestSubmitHeavyPrunesOldestFinishedFirst(t *testing.T) {
	s := &Server{
		heavy:         map[string]*heavyJob{},
		heavyInflight: map[string]string{},
		heavySem:      make(chan struct{}, 3),
	}
	base := 1700000000.0
	const seededFinished = 180
	const seededUnfinished = 60
	for i := 0; i < seededFinished; i++ {
		tok := fmt.Sprintf("f-%03d", i)
		fin := base + float64(i)
		s.heavy[tok] = &heavyJob{
			Status: "done", Kind: "test", Token: tok,
			Created: fin, Finished: &fin,
		}
	}
	for i := 0; i < seededUnfinished; i++ {
		tok := fmt.Sprintf("u-%03d", i)
		s.heavy[tok] = &heavyJob{
			Status: "queued", Kind: "test", Token: tok, Created: base,
		}
	}

	_, newToken, created := s.submitHeavy("prune-test", func() map[string]any {
		return map[string]any{"status": "done"}
	})
	if !created {
		t.Fatalf("submitHeavy created = false, want true (new key)")
	}
	// 180 finished seeded -> oldest 30 evicted, newest 150 retained.
	for _, tok := range []string{"f-000", "f-029"} {
		if _, ok := s.heavySnapshot(tok); ok {
			t.Errorf("oldest finished job %s retained; want it pruned", tok)
		}
	}
	for _, tok := range []string{"f-030", "f-179", "u-000", "u-059"} {
		if _, ok := s.heavySnapshot(tok); !ok {
			t.Errorf("job %s evicted; want it retained (newest finished / unfinished)", tok)
		}
	}
	retainedFinished := 0
	for i := 0; i < seededFinished; i++ {
		if _, ok := s.heavySnapshot(fmt.Sprintf("f-%03d", i)); ok {
			retainedFinished++
		}
	}
	if retainedFinished != 150 {
		t.Errorf("retained finished = %d, want exactly 150", retainedFinished)
	}
	if _, ok := s.heavySnapshot(newToken); !ok {
		t.Error("just-submitted job missing after prune")
	}
}

// Optimize/repair workers used to return {"ok":false,"status":"done"} on an
// ffmpeg failure; the UI polls for status "done" and checks ok === false, so
// dropping ok from the snapshot made every failure look like a success.
func TestApplyHeavyResultPropagatesFailure(t *testing.T) {
	job := &heavyJob{Status: "queued", Kind: "optimize"}
	applyHeavyResult(job, map[string]any{"ok": false, "status": "done"})
	snap := job.snapshot()
	if snap["status"] != "error" {
		t.Errorf("status = %v, want error", snap["status"])
	}
	if snap["ok"] != false {
		t.Errorf("ok = %v, want false", snap["ok"])
	}
	if _, hasErr := snap["error"].(string); !hasErr {
		t.Errorf("error = %v, want a non-empty message", snap["error"])
	}
}
