// Package scheduler is the Go counterpart of the AppState watcher /
// check-cycle scheduler in src/gui/webapp/state.py: _start_watcher,
// _check_all_cycle, _batch_gate, _reconcile_auto_recordings,
// _reap_stuck_jobs, _ensure_initial_phases and check_all.
//
// The Scheduler owns no account state of its own. All state lives behind
// the Host interface (implemented by the AppState adapter in the main
// agent's code); the scheduler only decides when to check, gate, reap,
// reconcile and save, mirroring the Python thread's per-tick order.
package scheduler

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"
)

const (
	// _AUTO_DETECT_INTERVAL_S in state.py.
	autoDetectIntervalS = 60.0
	// _STUCK_JOB_PROGRESS_S in state.py.
	stuckJobProgressS = 90.0
	// Default job stall timeout (Python getattr(job, "stall_timeout", 30)).
	// The reaper budget is max(_STUCK_JOB_PROGRESS_S, 3*stall); the Host
	// JobProgress surface exposes no per-job stall timeout, so the
	// Python fallback of 30s applies, giving a 90s budget.
	defaultStallTimeoutS = 30.0
	// _STATS_FLUSH_INTERVAL_S in state.py.
	statsFlushIntervalS = 60.0
	// check_all cooldown in state.py (65 seconds).
	manualCheckCooldownS = 65.0
	// TikTokAPI.check_alive_batch default chunk_size.
	gateChunkSize = 50
	// Every this-many-th cycle is a full sweep (gate disabled).
	fullSweepEveryCycles = 10
	// The gate only knows the cached room, and a new LIVE gets a new room ID.
	// Past this age an offline account gets a real check instead.
	roomRecheckS = 300.0
)

// AccountRef is the scheduler's read snapshot of one account. It mirrors
// the fields of the Python account dict the scheduler reads.
type AccountRef struct {
	Key, Username string
	AutoRecord    bool
	Live          bool
	Recording     bool
	RoomID        string
	HasRoom       bool
	// RoomResolvedAt is the epoch of the last real room lookup; 0 means the
	// room ID was entered by hand.
	RoomResolvedAt float64
	LastChecked    float64 // epoch seconds; 0 if never
	Priority       int
}

// GateAPI is the cookie-less batched liveness client used by the batch
// gate (Python: TikTokAPI(proxy=..., cookies=None, device_id=None,
// use_tikrec=False).check_alive_batch). The Host builds one per sweep
// via NewGateAPI; the scheduler always closes it.
type GateAPI interface {
	CheckAliveBatch(ctx context.Context, roomIDs []string, chunkSize int) (map[string]bool, error)
	Close()
}

// Host is the surface the scheduler needs from AppState.
type Host interface {
	Order() []string
	Account(key string) (AccountRef, bool)
	NextCheck(key string) float64 // epoch seconds; 0 if unset
	SetNextCheck(key string, t float64)
	PhaseOffset(key string) float64 // [0,1)
	CheckAccount(name string, respectSchedule bool) (map[string]any, error)
	StartRecording(name string, automatic bool) map[string]any
	IsManualStop(key string) bool
	IsStarting(key string) bool
	LastJobEnd(key string) float64
	JobProgress(key string) (bytes int64, updatedEpoch float64, running bool, status string)
	RequestStopJob(key string)
	MarkOffline(name string)
	CleanupRetention() int
	Save()
	Log(level, msg string)
	SettingsSnapshot() map[string]any
	PollInterval() int64
	PacerAdaptive() float64
	CooldownRemaining() float64 // seconds left on the rate-limit cooldown
	PacerNextGap(context string) float64
	PushDiscordActivity()
	AutoRecordEnabled() bool
	NewGateAPI() GateAPI
}

// jobProgressEntry mirrors a Python _job_progress tuple
// (job id omitted: the Host exposes no job identity, and entries are
// dropped whenever a job is observed not running).
type jobProgressEntry struct {
	bytes int64
	since float64 // epoch when bytes last changed (or first observed)
}

// Scheduler runs the watcher loop and check cycles against a Host.
type Scheduler struct {
	Host Host
	// Now returns epoch seconds. Defaults to time.Now().Unix; tests
	// inject a controllable clock.
	Now func() float64

	mu                 sync.Mutex
	stopCh             chan struct{}
	stopSignaled       bool
	watcherRunning     bool
	watcherStarted     float64
	cycleCount         int
	checkRunning       bool
	lastManualCheckAll float64
	lastCleanupCycle   int
	lastSweepCycle     int
	lastStatsFlush     float64
	progress           map[string]jobProgressEntry
}

// New builds a Scheduler for host. The stop channel starts open
// (unsignaled) so Tick/checkCycle can be driven directly in tests
// without Start.
func New(host Host) *Scheduler {
	return &Scheduler{
		Host:     host,
		Now:      func() float64 { return float64(time.Now().Unix()) },
		stopCh:   make(chan struct{}),
		progress: map[string]jobProgressEntry{},
	}
}

func (s *Scheduler) nowEpoch() float64 {
	if s.Now != nil {
		return s.Now()
	}
	return float64(time.Now().Unix())
}

func (s *Scheduler) log(level, msg string) {
	if s == nil || s.Host == nil {
		return
	}
	defer func() { _ = recover() }()
	s.Host.Log(level, msg)
}

// Start spawns the watcher goroutine exactly once (mirrors start() /
// _start_watcher). It returns false if the watcher is already running.
func (s *Scheduler) Start() bool {
	if s == nil || s.Host == nil {
		return false
	}
	started := s.nowEpoch()
	s.mu.Lock()
	if s.watcherRunning {
		s.mu.Unlock()
		return false
	}
	s.stopCh = make(chan struct{})
	s.stopSignaled = false
	s.watcherRunning = true
	s.watcherStarted = started
	ch := s.stopCh
	s.mu.Unlock()
	go s.watchLoop(ch)
	return true
}

// Stop signals the watcher to exit. The watcher saves state on the way
// out (mirrors the Python loop's post-loop save); Stop does not itself
// save or join.
func (s *Scheduler) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopCh == nil {
		s.stopCh = make(chan struct{})
	}
	if !s.stopSignaled {
		close(s.stopCh)
		s.stopSignaled = true
	}
}

func (s *Scheduler) currentStopCh() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopCh == nil {
		s.stopCh = make(chan struct{})
	}
	return s.stopCh
}

func (s *Scheduler) stopped() bool {
	ch := s.currentStopCh()
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// waitStopCh waits d seconds or until ch is signaled. It reports whether
// the wait ended because of the stop signal (mirrors
// threading.Event.wait returning True when set).
func (s *Scheduler) waitStopCh(d float64, ch chan struct{}) bool {
	if ch == nil {
		ch = s.currentStopCh()
	}
	if d <= 0 {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(time.Duration(d * float64(time.Second)))
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	}
}

func (s *Scheduler) watchLoop(stopCh chan struct{}) {
	defer func() {
		if r := recover(); r != nil {
			s.log("warn", fmt.Sprintf("Watcher error: %v", r))
		}
		// Python loop ends with self.save() unconditionally.
		if s.Host != nil {
			func() {
				defer func() { _ = recover() }()
				s.Host.Save()
			}()
		}
		s.mu.Lock()
		if s.stopCh == stopCh {
			s.watcherRunning = false
		}
		s.mu.Unlock()
	}()
	for {
		// Python ensures phases before the tick wait each iteration;
		// Tick re-ensures (idempotent: only unset deadlines move).
		s.ensureInitialPhases()
		if s.waitStopCh(s.schedulerTickSeconds(), stopCh) {
			break
		}
		s.Tick()
	}
}

// Tick is one watcher iteration body: ensure phases, compute the cycle
// and full-sweep flag, push Discord activity, run retention once per
// cycle, reap stuck jobs, reconcile auto-recordings, run the automatic
// check cycle, and flush stats (save) at most every 60s.
func (s *Scheduler) Tick() {
	if s == nil || s.Host == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.log("warn", fmt.Sprintf("Watcher error: %v", r))
		}
	}()

	s.ensureInitialPhases()

	interval := s.pollIntervalSeconds()
	if interval <= 0 {
		interval = 90
	}
	now := s.nowEpoch()
	s.mu.Lock()
	if s.watcherStarted == 0 {
		s.watcherStarted = now
	}
	started := s.watcherStarted
	lastSweep := s.lastSweepCycle
	s.mu.Unlock()

	cycle := 1 + int(math.Floor((now-started)/interval))
	if cycle < 1 {
		cycle = 1
	}
	fullSweep := cycle%fullSweepEveryCycles == 0 && cycle != lastSweep

	s.Host.PushDiscordActivity()

	s.mu.Lock()
	doCleanup := cycle != s.lastCleanupCycle
	if doCleanup {
		s.lastCleanupCycle = cycle
	}
	s.mu.Unlock()
	if doCleanup {
		s.Host.CleanupRetention()
	}

	// Backstop first, then reconcile, then checks (Python order).
	s.reapStuckJobs()
	s.reconcileAutoRecordings()
	if s.checkCycle(true, cycle, fullSweep) && fullSweep {
		s.mu.Lock()
		s.lastSweepCycle = cycle
		s.mu.Unlock()
	}

	now = s.nowEpoch()
	s.mu.Lock()
	flush := now-s.lastStatsFlush >= statsFlushIntervalS
	if flush {
		s.lastStatsFlush = now
	}
	s.mu.Unlock()
	if flush {
		s.Host.Save()
	}
}

// CheckAll is the manual path (Python check_all): a 65-second cooldown,
// then a non-automatic check cycle on its own goroutine. It returns
// false when cooling down or when a cycle is already running.
func (s *Scheduler) CheckAll() bool {
	if s == nil || s.Host == nil {
		return false
	}
	now := s.nowEpoch()
	s.mu.Lock()
	if s.checkRunning {
		s.mu.Unlock()
		return false
	}
	if manualCheckCooldownS-(now-s.lastManualCheckAll) > 0 {
		s.mu.Unlock()
		return false
	}
	s.lastManualCheckAll = now
	s.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				s.log("warn", fmt.Sprintf("Watcher error: %v", r))
			}
		}()
		s.checkCycle(false, 0, false)
	}()
	return true
}

// ensureInitialPhases gives newly seen accounts a phase offset within
// one poll interval (Python _ensure_initial_phases). Auto-record
// accounts use span = min(poll, 60); others use the full poll interval.
func (s *Scheduler) ensureInitialPhases() {
	if s == nil || s.Host == nil {
		return
	}
	if !settingBool(s.settings(), "phase_spread", true) {
		return
	}
	interval := s.pollIntervalSeconds()
	now := s.nowEpoch()
	for _, key := range s.Host.Order() {
		acc, ok := s.Host.Account(key)
		if !ok {
			continue
		}
		if s.Host.NextCheck(key) > 0 {
			continue
		}
		span := interval
		if acc.AutoRecord && autoDetectIntervalS < span {
			span = autoDetectIntervalS
		}
		offset := normalizePhase(s.Host.PhaseOffset(key))
		s.Host.SetNextCheck(key, now+offset*span)
	}
}

func normalizePhase(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	v = math.Mod(v, 1.0)
	if v < 0 {
		v += 1.0
	}
	return v
}

// stuckBudgetS mirrors budget = max(_STUCK_JOB_PROGRESS_S, 3 * stall)
// with Python's fallback stall of 30s.
func stuckBudgetS() float64 {
	budget := 3 * defaultStallTimeoutS
	if stuckJobProgressS > budget {
		budget = stuckJobProgressS
	}
	return budget
}
