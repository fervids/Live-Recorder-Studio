package state

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/scheduler"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Scheduler Host adapter + lifecycle (mirror AppState.start/shutdown
// watcher pieces and mark_offline).

type jobProgressEntry struct {
	job     *recorder.Job
	bytes   int64
	updated float64 // epoch seconds
}

func epochNow() float64 { return float64(time.Now().UnixMilli()) / 1000 }

// --- scheduler.Host -----------------------------------------------------------

func (s *State) Order() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.order...)
}

func (s *State) Account(key string) (scheduler.AccountRef, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acc, ok := s.accounts[key]
	if !ok {
		return scheduler.AccountRef{}, false
	}
	recording := false
	if job, has := s.jobs[key]; has && capturing(job) {
		recording = true
	}
	resolvedAt := acc.RoomResolvedAt
	// A hand-entered room for a named creator goes stale with the next LIVE,
	// so let the batch gate treat it as old.
	if resolvedAt == 0 && acc.RoomID != "" && strings.Trim(acc.Username, "0123456789") != "" {
		resolvedAt = 1
	}
	return scheduler.AccountRef{
		Key:            key,
		Username:       acc.Username,
		AutoRecord:     acc.AutoRecord,
		Live:           acc.Live,
		Recording:      recording,
		RoomID:         acc.RoomID,
		HasRoom:        acc.RoomID != "",
		RoomResolvedAt: resolvedAt,
		LastChecked:    float64(acc.LastChecked),
		Priority:       int(acc.Priority),
	}, true
}

func (s *State) NextCheck(key string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nextCheck[key]
}

func (s *State) SetNextCheck(key string, t float64) {
	s.mu.Lock()
	s.nextCheck[key] = t
	s.mu.Unlock()
}

func (s *State) PhaseOffset(key string) float64 {
	return s.buildPacer().PhaseOffset(key)
}

// CheckAccount is the scheduler.Host entry point (respect-schedule check,
// no wait-for-inflight). The full 3-arg core is checkAccount.
func (s *State) CheckAccount(name string, respectSchedule bool) (map[string]any, error) {
	return s.checkAccount(name, respectSchedule, false)
}

func (s *State) IsManualStop(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.manualStop[key]
}

func (s *State) IsStarting(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.starting[key]
}

func (s *State) LastJobEnd(key string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastJobEnd[key]
}

func (s *State) JobProgress(key string) (int64, float64, bool, string) {
	s.mu.Lock()
	entry, hasEntry := s.jobProgress[key]
	job, hasJob := s.jobs[key]
	s.mu.Unlock()
	if !hasJob || job == nil {
		return 0, 0, false, ""
	}
	running := job.IsRunning()
	status := job.Stats().Status
	var updated float64
	var bytes int64
	if hasEntry {
		bytes = entry.bytes
		updated = entry.updated
	}
	return bytes, updated, running, status
}

func (s *State) RequestStopJob(key string) {
	s.mu.Lock()
	job := s.jobs[key]
	s.mu.Unlock()
	if job != nil {
		job.RequestStop()
	}
}

func (s *State) MarkOffline(name string) {
	metrics.Bump("batch_offline", 1)
	key := strings.ToLower(name)
	settingsSnap := s.SettingsSnapshot()
	pacerSnap := s.buildPacer()
	s.mu.Lock()
	acc, ok := s.accounts[key]
	if !ok || s.checking[key] {
		s.mu.Unlock()
		return
	}
	acc.Live = false
	acc.Viewers = 0
	acc.Streams = []tiktok.Stream{}
	acc.LastChecked = time.Now().Unix()
	acc.Error = ""
	acc.OfflineStreak++
	base := float64(pollIntervalFrom(settingsSnap))
	delay := base
	if settingBool(settingsSnap, "rate_saver", true) {
		streak := acc.OfflineStreak
		mult := 1.0
		if streak >= 20 {
			mult = 8
		} else if streak >= 10 {
			mult = 4
		} else if streak >= 5 {
			mult = 2
		}
		capDelay := toFloatLoose(settingsSnap["offline_backoff_max"], 900)
		if base < 65 {
			capDelay = mathMaxFloat(capDelay, base)
		}
		delay = base * mult
		if delay > capDelay {
			delay = capDelay
		}
	}
	s.nextCheck[key] = epochNow() + pacedDelaySnap(settingsSnap, pacerSnap, delay, acc.AutoRecord)
	pub := s.publicAccountLocked(acc, false)
	s.mu.Unlock()
	s.Broadcast("account", map[string]any{"account": pub})
}

func mathMaxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func (s *State) CleanupRetention() int {
	days := int(toIntLoose(s.Setting("retention_days"), 0))
	if days <= 0 {
		return 0
	}
	lib := s.recordingsLib
	if lib == nil {
		return 0
	}
	n, err := lib.CleanupRetentionActive(days, func(p string) bool {
		return s.ActiveRecordingPaths()[resolveForCompare(p)]
	})
	if err != nil {
		return 0
	}
	if n > 0 {
		s.Log("info", fmt.Sprintf("Retention cleanup removed %d recording(s).", n))
		s.Broadcast("recordings", map[string]any{})
	}
	return n
}

// runningJobPointersLocked returns every running job (account-mapped or
// detached) and prunes finished entries from runningJobs. Caller holds s.mu.
func (s *State) runningJobPointersLocked() []*recorder.Job {
	jobs := make([]*recorder.Job, 0, len(s.jobs)+len(s.runningJobs))
	seen := make(map[*recorder.Job]bool, len(s.jobs)+len(s.runningJobs))
	for _, j := range s.jobs {
		if j != nil && j.IsRunning() && !seen[j] {
			seen[j] = true
			jobs = append(jobs, j)
		}
	}
	for j := range s.runningJobs {
		if j == nil || !j.IsRunning() {
			delete(s.runningJobs, j)
			continue
		}
		if !seen[j] {
			seen[j] = true
			jobs = append(jobs, j)
		}
	}
	return jobs
}

// ActiveRecordingPaths mirrors active_recording_paths (resolved paths of
// jobs actively writing), keyed by canonical absolute path.
func (s *State) ActiveRecordingPaths() map[string]bool {
	s.mu.Lock()
	jobs := s.runningJobPointersLocked()
	s.mu.Unlock()
	out := map[string]bool{}
	for _, j := range jobs {
		if outFile := j.Stats().OutputFile; outFile != "" {
			out[resolveForCompare(outFile)] = true
			// The MP4 being written while the raw capture converts.
			out[resolveForCompare(ffconv.Renamed(outFile, ".mp4"))] = true
		}
	}
	return out
}

// PollInterval satisfies scheduler.Host (snapshot-based; safe unlocked).
func (s *State) PollInterval() int64 { return pollIntervalFrom(s.SettingsSnapshot()) }

func (s *State) PacerAdaptive() float64 { return s.buildPacer().AdaptiveFactor() }

func (s *State) CooldownRemaining() float64 { return s.buildPacer().Guard().Remaining().Seconds() }

func (s *State) PacerNextGap(context string) float64 { return s.buildPacer().NextGap(context) }

// PushDiscordActivity is implemented in state_discord.go.

func (s *State) AutoRecordEnabled() bool { return s.SettingBool("auto_record", false) }

func (s *State) NewGateAPI() scheduler.GateAPI {
	settings := s.SettingsSnapshot()
	return tiktok.NewAPI(tiktok.Options{
		Proxy:           settingStr(settings, "proxy", ""),
		Cookies:         nil,
		DeviceID:        "",
		UseTikrec:       false,
		Profile:         s.buildProfile(),
		Pacer:           s.buildPacer(),
		DefaultTimeoutS: toFloatLoose(settings["request_timeout_s"], 15),
	})
}

// Compile-time check: State satisfies scheduler.Host.
var _ scheduler.Host = (*State)(nil)

// --- lifecycle ---------------------------------------------------------------

// Start mirrors AppState.start(): scheduler watcher, pending-delete reaper.
// Telemetry/Discord start hooks are wired by their integration points.
func (s *State) Start() bool {
	s.mu.Lock()
	if s.scheduler != nil && s.schedulerRunning {
		s.mu.Unlock()
		return false
	}
	s.mu.Unlock()
	if s.scheduler == nil {
		s.scheduler = scheduler.New(s)
	}
	s.scheduler.Start()
	// Pending-delete reaper (mirror _ensure_pending_delete_thread).
	s.pendingOnce.Do(func() {
		s.pendingStop = make(chan struct{})
		go s.pendingDeleteLoop()
		go s.cookieHealthLoop()
		go s.recoverInterruptedRecordings(time.Now())
	})
	s.mu.Lock()
	s.schedulerRunning = true
	s.mu.Unlock()
	// Telemetry + Discord are best-effort at startup (mirror start()).
	s.startTelemetry()
	s.RefreshDiscordPresence()
	return true
}

// shutdownGrace bounds how long Shutdown waits for stopped jobs to finalize
// and convert: long enough to outlast the 12s stop watchdog plus normal ffmpeg
// finalization, short enough that a stuck job cannot hang app exit forever.
const shutdownGrace = 30 * time.Second

// ShutdownCh closes once when Shutdown begins. SSE handlers select on it so
// HTTP shutdown is never blocked by open event streams.
func (s *State) ShutdownCh() <-chan struct{} { return s.shutdownCh }

// Shutdown mirrors AppState.shutdown's Go-relevant parts: stop active capture
// jobs, then wait (bounded) for their goroutines to finalize/convert before the
// process exits. Safe to call repeatedly or concurrently.
func (s *State) Shutdown() {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
		// Discord clears first so the status does not linger after exit.
		s.shutdownDiscord()
		s.shutdownTelemetry()
		if s.scheduler != nil {
			s.scheduler.Stop()
		}
		s.mu.Lock()
		s.schedulerRunning = false
		jobs := s.runningJobPointersLocked()
		s.mu.Unlock()
		if s.pendingStop != nil {
			select {
			case <-s.pendingStop:
			default:
				close(s.pendingStop)
			}
		}
		// Capture pointers before stopping; do not hold s.mu while waiting
		// (job callbacks acquire s.mu and Save while finalizing).
		s.StopAll()
		if len(jobs) == 0 {
			return
		}
		timer := time.NewTimer(shutdownGrace)
		defer timer.Stop()
		for _, job := range jobs {
			select {
			case <-job.Done():
			case <-timer.C:
				return
			}
		}
	})
}

func (s *State) pendingDeleteLoop() {
	func() {
		defer func() { _ = recover() }()
		s.recordingsLib.Tidy()
		s.Broadcast("recordings", map[string]any{})
	}()
	delay := time.Second
	for {
		func() {
			defer func() { _ = recover() }()
			s.recordingsLib.RetryPendingDeletes()
		}()
		select {
		case <-s.pendingStop:
			return
		case <-time.After(delay):
		}
		delay = time.Duration(float64(delay) * 1.5)
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
	}
}

// Scheduler exposes the scheduler (server check-all route).
func (s *State) Scheduler() *scheduler.Scheduler { return s.scheduler }

// DataDir returns the app-data directory (cookie helper runtime root).
func (s *State) DataDir() string { return s.dataDir }

// SetUpdateLastCheck persists the last update-check timestamp (updater hook).
func (s *State) SetUpdateLastCheck(ts string) {
	s.SetUpdateMeta("update_last_check", ts)
}

// SetUpdateMeta persists a string value in settings used by the updater
// (last seen version, release notes, staged version).
func (s *State) SetUpdateMeta(key, value string) {
	s.mu.Lock()
	s.Settings[key] = value
	s.mu.Unlock()
	s.Save()
}

// ActiveRecordingNames returns the usernames of jobs currently recording.
// The updater uses this to warn before restarting or staging an update that
// would end live captures.
func (s *State) ActiveRecordingNames() []string {
	s.mu.Lock()
	jobs := s.runningJobPointersLocked()
	s.mu.Unlock()
	var names []string
	for _, j := range jobs {
		names = append(names, strings.ToLower(j.Username))
	}
	sort.Strings(names)
	return slices.Compact(names)
}

// IsActiveRecordingPath reports whether p (canonicalized) is the output
// of a currently-running job (mirror _is_active checks).
func (s *State) IsActiveRecordingPath(p string) bool {
	if p == "" {
		return false
	}
	return s.ActiveRecordingPaths()[resolveForCompare(p)]
}

// noteJobProgressLocked records capture progress; caller MUST hold s.mu
// (mirror _note_job_progress, always called under STATE.lock in Python).
func (s *State) noteJobProgressLocked(key string, job *recorder.Job, stats recorder.Stats) {
	if s.jobProgress == nil {
		s.jobProgress = map[string]jobProgressEntry{}
	}
	entry, ok := s.jobProgress[key]
	if !ok || entry.job != job || entry.bytes != stats.BytesWritten {
		s.jobProgress[key] = jobProgressEntry{job: job, bytes: stats.BytesWritten, updated: epochNow()}
	}
}
