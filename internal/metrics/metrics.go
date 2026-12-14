// Package metrics is the Go counterpart of src/utils/request_metrics.py:
// counters plus a bounded latency history; AIMD stays in the pacer (the
// legacy engine here mirrors the Python compatibility pacer).
package metrics

import (
	"sync"

	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
)

const historySize = 200

// Registry holds the counters (one process-wide instance, like the module).
type Registry struct {
	mu             sync.Mutex
	counts         map[string]int64
	latencies      []float64
	statuses       []int
	rateLimitHits  int64
	outcomeCount   int64
	factorProvider func() float64
	engine         *pacing.Pacer
}

func NewRegistry() *Registry {
	policy := pacing.DefaultPolicy()
	policy.PenaltyPerResponse = true
	return &Registry{
		counts: map[string]int64{},
		engine: pacing.NewPacer(policy),
	}
}

// Default is the process-wide registry (mirrors the Python module globals).
var Default = NewRegistry()

func (r *Registry) Bump(key string, amount int64) {
	if amount == 0 {
		amount = 1
	}
	r.mu.Lock()
	r.counts[key] += amount
	r.mu.Unlock()
}

func Bump(key string, amount int64) { Default.Bump(key, amount) }

// BindFactorProvider mirrors bind_factor_provider.
func (r *Registry) BindFactorProvider(provider func() float64) {
	r.mu.Lock()
	r.factorProvider = provider
	r.mu.Unlock()
}

func BindFactorProvider(provider func() float64) { Default.BindFactorProvider(provider) }

// Snapshot mirrors snapshot().
func (r *Registry) Snapshot() map[string]any {
	r.mu.Lock()
	out := make(map[string]any, len(r.counts)+4)
	for k, v := range r.counts {
		out[k] = float64(v)
	}
	out["rate_limit_hits"] = float64(r.rateLimitHits)
	out["p95_latency_ms"] = float64(int64(pacing.Percentile(r.latencies, 0.95)))
	out["outcome_count"] = float64(r.outcomeCount)
	provider := r.factorProvider
	engine := r.engine
	r.mu.Unlock()

	factor := engine.AdaptiveFactor()
	if provider != nil {
		func() {
			defer func() { _ = recover() }()
			v := provider()
			factor = v
		}()
	}
	out["adaptive_factor"] = factor
	return out
}

func Snapshot() map[string]any { return Default.Snapshot() }

// RecordOutcome mirrors record_outcome (counters + legacy engine feed).
func (r *Registry) RecordOutcome(kind string, status int, latencyMs float64, retryAfter any) {
	r.mu.Lock()
	r.latencies = append(r.latencies, latencyMs)
	if len(r.latencies) > historySize {
		r.latencies = append([]float64(nil), r.latencies[len(r.latencies)-historySize:]...)
	}
	r.statuses = append(r.statuses, status)
	if len(r.statuses) > historySize {
		r.statuses = append([]int(nil), r.statuses[len(r.statuses)-historySize:]...)
	}
	r.outcomeCount++
	if status == 429 || status == 403 {
		r.rateLimitHits++
	}
	r.mu.Unlock()
	r.engine.RecordOutcome(kind, status, latencyMs, retryAfter)
}

func RecordOutcome(kind string, status int, latencyMs float64, retryAfter any) {
	Default.RecordOutcome(kind, status, latencyMs, retryAfter)
}

// Reset mirrors reset().
func (r *Registry) Reset() {
	policy := pacing.DefaultPolicy()
	policy.PenaltyPerResponse = true
	r.mu.Lock()
	r.counts = map[string]int64{}
	r.latencies = nil
	r.statuses = nil
	r.rateLimitHits = 0
	r.outcomeCount = 0
	r.factorProvider = nil
	r.engine = pacing.NewPacer(policy)
	r.mu.Unlock()
}

func Reset() { Default.Reset() }
