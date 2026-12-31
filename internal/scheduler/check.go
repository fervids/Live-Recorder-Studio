package scheduler

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"sync"

	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
)

// checkCycle mirrors _check_all_cycle. It returns false only when a
// cycle is already running (the running guard); every other path —
// including an empty name list and a stop-interrupted cycle — returns
// true, matching Python's `return True` after the finally block
// releases the guard.
//
// cycle <= 0 means "no cycle supplied": the internal counter is
// incremented (Python cycle=None). Otherwise the counter is raised to
// at least cycle.
//
// fullSweep is trusted as supplied by the caller: Tick computes and
// de-duplicates it (Python passes it explicitly into the cycle). A
// plain false therefore means "gate enabled" even on a %10 boundary
// when Tick already used the sweep for that cycle.
func (s *Scheduler) checkCycle(automatic bool, cycle int, fullSweep bool) bool {
	if s == nil || s.Host == nil {
		return false
	}
	s.mu.Lock()
	if s.checkRunning {
		s.mu.Unlock()
		return false
	}
	s.checkRunning = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.checkRunning = false
		s.mu.Unlock()
	}()

	names := append([]string(nil), s.Host.Order()...)

	settings := s.settings()
	concurrency := concurrencyFromSettings(settings)
	minGapS := math.Max(0, settingFloat(settings, "min_request_gap_ms", 500)) / 1000.0
	jitterS := math.Max(0, settingFloat(settings, "gap_jitter_ms", 700)) / 1000.0
	adaptive := s.pacerAdaptive()

	s.mu.Lock()
	if cycle <= 0 {
		s.cycleCount++
		cycle = s.cycleCount
	} else if cycle > s.cycleCount {
		s.cycleCount = cycle
	}
	s.mu.Unlock()

	if automatic {
		// Only accounts whose own deadline has arrived; a full sweep just
		// skips the gate.
		now := s.nowEpoch()
		due := make([]string, 0, len(names))
		for _, name := range names {
			if s.Host.NextCheck(name) <= now {
				due = append(due, name)
			}
		}
		names = due
		s.sortByUrgency(names)
		if len(names) == 0 || s.Host.CooldownRemaining() > 0 {
			return true
		}
		names = s.batchGate(names, cycle, fullSweep)
		if len(names) == 0 {
			return true
		}
	}

	// A slower/adaptive pacer shrinks batches; it never grows them past
	// the configured concurrency.
	batchSize := concurrency
	if adaptive > 1.05 {
		batchSize = int(float64(concurrency) / adaptive)
		if batchSize < 1 {
			batchSize = 1
		}
	}
	step := math.Max(minGapS, (minGapS+jitterS)*adaptive)

	stopCh := s.currentStopCh()
	// Fresh bounded pool per cycle: a semaphore of `concurrency`
	// workers (mirror of ThreadPoolExecutor(max_workers=concurrency)).
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	type slot struct {
		done   chan struct{}
		result map[string]any
		err    error
	}

batches:
	for start := 0; start < len(names); start += batchSize {
		if s.stopped() {
			break
		}
		// Leave the rest due rather than hold the watcher through a cooldown.
		if automatic && s.Host.CooldownRemaining() > 0 {
			break
		}
		end := start + batchSize
		if end > len(names) {
			end = len(names)
		}
		batch := names[start:end]

		slots := make([]*slot, 0, len(batch))
		for index, name := range batch {
			// Task i starts roughly i*step seconds after the batch
			// began instead of all accounts hitting the API together.
			if index > 0 && s.waitStopCh(step, stopCh) {
				break
			}
			sl := &slot{done: make(chan struct{})}
			slots = append(slots, sl)
			wg.Add(1)
			go func(name string, sl *slot) {
				defer wg.Done()
				defer close(sl.done)
				defer func() {
					if r := recover(); r != nil {
						sl.result = nil
						sl.err = fmt.Errorf("%v", r)
					}
				}()
				select {
				case sem <- struct{}{}:
				case <-stopCh:
					return // queued task cancelled, like cancel_futures
				}
				defer func() { <-sem }()
				// Python submits check_account(name, automatic); the
				// second positional is respect_schedule. So an
				// automatic cycle passes True, a manual one False.
				res, err := s.Host.CheckAccount(name, automatic)
				sl.result = res
				sl.err = err
			}(name, sl)
		}

		// Collect in submission order (Python iterates the futures
		// dict in insertion order), starting recordings as results
		// land. A stop during collection skips the rest, but wg.Wait
		// below still waits for already-started checks.
		for i, sl := range slots {
			if s.stopped() {
				break
			}
			<-sl.done
			result := sl.result
			if sl.err != nil {
				result = nil
			}
			name := batch[i]
			if automatic && result != nil && truthy(result["live"]) &&
				!truthy(result["recording"]) && s.autoRecordEnabled() {
				if acc, ok := s.Host.Account(name); ok && acc.AutoRecord &&
					!s.Host.IsStarting(name) {
					s.Host.StartRecording(name, true)
				}
			}
		}

		if start+batchSize >= len(names) {
			break batches
		}
		if s.stopped() {
			break
		}
		gap := s.pacerNextGap()
		if gap == 0 || math.IsNaN(gap) || gap < step {
			gap = (1.5 + rand.Float64()*1.5) * adaptive
		}
		if gap < step {
			gap = step
		}
		if gap > 30.0 {
			gap = 30.0
		}
		if s.waitStopCh(gap, stopCh) {
			break
		}
	}

	// Wait for already-started checks before releasing the guard;
	// otherwise a new pool can overlap with the previous one.
	wg.Wait()
	return true
}

// sortByUrgency puts auto-record accounts first, then higher priority, then
// whoever has waited longest.
func (s *Scheduler) sortByUrgency(names []string) {
	slices.SortStableFunc(names, func(a, b string) int {
		x, _ := s.Host.Account(a)
		y, _ := s.Host.Account(b)
		if x.AutoRecord != y.AutoRecord {
			if x.AutoRecord {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(y.Priority, x.Priority); c != 0 {
			return c
		}
		return cmp.Compare(s.Host.NextCheck(a), s.Host.NextCheck(b))
	})
}

// batchGate mirrors _batch_gate: one batched cookie-less check-alive
// call skips full checks for offline rooms. Returns the subset of
// names that still need a full check, preserving input order.
//
// fullSweep disables the gate entirely (with the batch_full_sweep
// bump). On gate error it falls back to ALL input names — including
// ones already excluded as recording/scheduled — exactly like Python.
func (s *Scheduler) batchGate(names []string, cycle int, fullSweep bool) []string {
	_ = cycle // cadence/full-sweep is the caller's computation (Tick)
	if s == nil || s.Host == nil || len(names) == 0 {
		return names
	}
	settings := s.settings()
	if !settingBool(settings, "rate_saver", true) {
		return names
	}
	if fullSweep {
		metrics.Bump("batch_full_sweep", 1)
		return names
	}

	type candidate struct {
		name   string
		roomID string
	}
	candidates := make([]candidate, 0, len(names))
	excluded := make(map[string]bool, len(names))
	now := s.nowEpoch()

	for _, name := range names {
		acc, hasAcc := s.Host.Account(name)
		recording := hasAcc && acc.Recording
		if !recording {
			if _, _, running, _ := s.Host.JobProgress(name); running {
				recording = true
			}
		}
		if recording {
			metrics.Bump("batch_skipped_recording", 1)
			excluded[name] = true // the stream itself is the liveness signal
			continue
		}
		if s.Host.NextCheck(name) > now {
			metrics.Bump("batch_skipped_scheduled", 1)
			excluded[name] = true // already backed off; no request needed
			continue
		}
		if hasAcc && acc.AutoRecord {
			// The gate can't see a new LIVE, which has a new room, so
			// these always get a real check on their 60s deadline.
			continue
		}
		if !hasAcc || acc.Live || !acc.HasRoom || acc.RoomID == "" {
			continue // live accounts need a full check to detect stream end
		}
		if acc.RoomResolvedAt > 0 && now-acc.RoomResolvedAt >= roomRecheckS {
			continue // cached room may be from an earlier LIVE
		}
		candidates = append(candidates, candidate{name: name, roomID: acc.RoomID})
	}

	if len(candidates) == 0 {
		return filterExcluded(names, excluded)
	}

	roomIDs := make([]string, len(candidates))
	for i, c := range candidates {
		roomIDs[i] = c.roomID
	}
	alive, err := s.callGate(roomIDs)
	if err != nil {
		s.log("warn", fmt.Sprintf("Batch gate failed — falling back to full checks: %v", err))
		return names
	}

	metrics.Bump("batch_candidates", int64(len(candidates)))
	skipped := make(map[string]bool)
	for _, c := range candidates {
		if !alive[c.roomID] {
			skipped[c.name] = true
			// mark_offline (Host side) bumps batch_offline itself.
			s.Host.MarkOffline(c.name)
		}
	}
	// Go metrics.Bump treats a 0 amount as 1, so only bump when > 0.
	if len(skipped) > 0 {
		metrics.Bump("batch_skipped", int64(len(skipped)))
	}
	for name := range skipped {
		excluded[name] = true
	}
	return filterExcluded(names, excluded)
}

func filterExcluded(names []string, excluded map[string]bool) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		if !excluded[name] {
			out = append(out, name)
		}
	}
	return out
}

// callGate builds the cookie-less gate client via the Host, runs one
// batch call, and always closes the client (Python's finally: the
// gate's client must not leak between sweeps). Panics from either
// construction or the call are converted to errors so the caller
// falls back to full checks, like Python's except branch.
func (s *Scheduler) callGate(roomIDs []string) (alive map[string]bool, err error) {
	var gate GateAPI
	defer func() {
		if r := recover(); r != nil {
			alive = nil
			err = fmt.Errorf("%v", r)
		}
		if gate != nil {
			func() {
				defer func() { _ = recover() }()
				gate.Close()
			}()
		}
	}()
	gate = s.Host.NewGateAPI()
	if gate == nil {
		return nil, fmt.Errorf("gate API unavailable")
	}
	return gate.CheckAliveBatch(context.Background(), roomIDs, gateChunkSize)
}

// reconcileAutoRecordings mirrors _reconcile_auto_recordings: start
// recordings for accounts already marked live without a job. A job
// that ended less than _AUTO_DETECT_INTERVAL_S ago suppresses the
// restart (the still-live flag may be the tail of the same stream).
// Returns how many starts the Host accepted (non-nil result).
func (s *Scheduler) reconcileAutoRecordings() int {
	if s == nil || s.Host == nil {
		return 0
	}
	if !s.autoRecordEnabled() {
		return 0
	}
	started := 0
	now := s.nowEpoch()
	for _, key := range s.Host.Order() {
		acc, ok := s.Host.Account(key)
		if !ok || !acc.Live || !acc.AutoRecord {
			continue
		}
		if s.Host.IsManualStop(key) {
			continue
		}
		if acc.Recording {
			continue
		}
		if _, _, running, status := s.Host.JobProgress(key); running && status != "converting" {
			continue
		}
		if s.Host.IsStarting(key) {
			continue
		}
		lastEnd := s.Host.LastJobEnd(key)
		if now-lastEnd < autoDetectIntervalS {
			continue
		}
		// The live flag predates the end of the last recording: wait for a check.
		if acc.LastChecked > 0 && acc.LastChecked <= lastEnd {
			continue
		}
		if s.Host.StartRecording(key, true) != nil {
			started++
		}
	}
	return started
}

// reapStuckJobs mirrors _reap_stuck_jobs: stop jobs that stopped
// making progress without ending. Converting jobs are exempt
// (ffmpeg legitimately writes no capture bytes). The budget is
// max(90s, 3*stall) with Python's 30s stall fallback (see
// stuckBudgetS). Requesting the stop here only asks the recorder to
// wind down and save; the Host's stop watchdog (already present in
// the Go state) guarantees the UI settles if the thread stays stuck.
func (s *Scheduler) reapStuckJobs() {
	if s == nil || s.Host == nil {
		return
	}
	now := s.nowEpoch()
	budget := stuckBudgetS()

	type observation struct {
		key     string
		bytes   int64
		updated float64
		running bool
		status  string
	}
	keys := s.Host.Order()
	observed := make(map[string]bool, len(keys))
	obs := make([]observation, 0, len(keys))
	for _, key := range keys {
		b, updated, running, status := s.Host.JobProgress(key)
		observed[key] = true
		obs = append(obs, observation{key, b, updated, running, status})
	}

	var stuck []string
	s.mu.Lock()
	if s.progress == nil {
		s.progress = map[string]jobProgressEntry{}
	}
	for _, o := range obs {
		if !o.running {
			delete(s.progress, o.key)
			continue
		}
		if o.status == "converting" {
			s.progress[o.key] = jobProgressEntry{bytes: o.bytes, since: now}
			continue
		}
		if o.status != "starting" && o.status != "recording" {
			continue // mirror Python: no entry update for other states
		}
		entry, seen := s.progress[o.key]
		if !seen {
			since := now
			seeded := false
			// Seed from the Host's last-progress epoch when it
			// carries one (mirrors an entry long tracked via
			// on-stats progress in Python).
			if o.updated > 0 && o.updated <= now {
				since = o.updated
				seeded = true
			}
			if seeded && now-since >= budget {
				stuck = append(stuck, o.key)
				continue
			}
			s.progress[o.key] = jobProgressEntry{bytes: o.bytes, since: since}
			continue
		}
		if entry.bytes != o.bytes {
			s.progress[o.key] = jobProgressEntry{bytes: o.bytes, since: now}
			continue
		}
		if now-entry.since >= budget {
			delete(s.progress, o.key)
			stuck = append(stuck, o.key)
		}
	}
	// Prune entries for accounts no longer observed (Python prunes
	// progress whose job id is gone from the jobs dict).
	for key := range s.progress {
		if !observed[key] {
			delete(s.progress, key)
		}
	}
	s.mu.Unlock()

	for _, key := range stuck {
		username := key
		if acc, ok := s.Host.Account(key); ok && acc.Username != "" {
			username = acc.Username
		}
		s.log("warn", fmt.Sprintf("@%s recording stopped making progress — "+
			"stopping it so the saved footage is kept.", username))
		s.Host.RequestStopJob(key)
	}
}
