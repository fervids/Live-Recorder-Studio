package state

import (
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
	"github.com/fervids/Live-Recorder-Studio/internal/paths"
	"github.com/fervids/Live-Recorder-Studio/internal/telemetry"
)

// Telemetry wiring (mirror refresh_telemetry/_telemetry_snapshot/track hooks).

func (s *State) telemetryStatePath() string {
	return filepath.Join(s.dataDir, "telemetry_state.json")
}

func (s *State) makeTelemetryClient() *telemetry.Client {
	client := telemetry.NewClient(
		s.telemetryStatePath(),
		func() bool { return s.SettingBool("telemetry_enabled", true) },
		s.SettingString("telemetry_endpoint"),
		telemetry.WithAppVersion(Version),
	)
	client.SetSnapshotProvider(s.telemetrySnapshot)
	return client
}

func (s *State) telemetryClient() *telemetry.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.telemClient
}

// SetTelemetryDisabledByBuild locks telemetry off for test builds. Called from
// main before State.Start so a testing install never reaches the production
// collector, even with telemetry_enabled on by default.
func (s *State) SetTelemetryDisabledByBuild(on bool) {
	s.mu.Lock()
	s.telemetryDisabledByBuild = on
	client := s.telemClient
	if on {
		s.telemClient = nil
	}
	s.mu.Unlock()
	if on && client != nil {
		go client.Erase()
	}
}

func (s *State) telemetryBlocked() bool {
	s.mu.Lock()
	blocked := s.telemetryDisabledByBuild
	s.mu.Unlock()
	return blocked || telemetry.EnvDisabled()
}

// RefreshTelemetry mirrors refresh_telemetry (called after settings saves).
func (s *State) RefreshTelemetry() {
	enabled := s.SettingBool("telemetry_enabled", true)
	endpoint := s.SettingString("telemetry_endpoint")
	client := s.telemetryClient()
	if s.telemetryBlocked() || !enabled {
		if client != nil {
			client.SetEndpoint(endpoint)
			go client.Erase()
		} else {
			s.requestTelemetryErasure()
		}
		return
	}
	if client == nil {
		client = s.makeTelemetryClient()
		s.mu.Lock()
		s.telemClient = client
		s.mu.Unlock()
		client.Start()
		client.AppStarted()
		return
	}
	client.SetEndpoint(endpoint)
}

// requestTelemetryErasure retries a pending or never-attempted forget for a
// persisted install id while telemetry is disabled. Env kill switches still
// allow erasure, but test builds never contact the collector.
func (s *State) requestTelemetryErasure() {
	s.mu.Lock()
	blockedByBuild := s.telemetryDisabledByBuild
	s.mu.Unlock()
	if blockedByBuild || telemetry.IsTestBuild() {
		return
	}
	endpoint := s.SettingString("telemetry_endpoint")
	go telemetry.ErasePendingIfNeeded(s.telemetryStatePath(), endpoint)
}

func (s *State) startTelemetry() {
	defer func() { _ = recover() }()
	// While telemetry is off or this is a test build, don't even create the
	// client — no install ID is persisted and nothing probes the system or
	// the network. An existing install ID still gets a best-effort forget
	// when disabled by the setting or environment (never in test builds).
	if s.telemetryBlocked() || !s.SettingBool("telemetry_enabled", true) {
		s.requestTelemetryErasure()
		return
	}
	s.mu.Lock()
	if s.telemClient == nil {
		s.telemClient = s.makeTelemetryClientUnlocked()
	}
	client := s.telemClient
	s.mu.Unlock()
	if client != nil {
		client.Start()
		client.AppStarted()
	}
}

func (s *State) makeTelemetryClientUnlocked() *telemetry.Client {
	// Caller holds s.mu: SettingString would deadlock — read settings map
	// directly (we hold the lock) for the endpoint, mirroring
	// _make_telemetry_client's construction-time snapshot.
	endpoint, _ := s.Settings["telemetry_endpoint"].(string)
	client := telemetry.NewClient(
		s.telemetryStatePath(),
		func() bool { return s.SettingBool("telemetry_enabled", true) },
		endpoint,
		telemetry.WithAppVersion(Version),
	)
	client.SetSnapshotProvider(s.telemetrySnapshot)
	return client
}

func (s *State) shutdownTelemetry() {
	defer func() { _ = recover() }()
	client := s.telemetryClient()
	if client == nil {
		return
	}
	client.AppShutdown()
	client.Stop(2)
	s.mu.Lock()
	s.telemClient = nil
	s.mu.Unlock()
}

// TelemetryPublic mirrors telemetry_public.
func (s *State) TelemetryPublic() map[string]any {
	enabledSetting := s.SettingBool("telemetry_enabled", true)
	blocked := s.telemetryBlocked()
	client := s.telemetryClient()
	if client == nil {
		endpoint := s.SettingString("telemetry_endpoint")
		if endpoint == "" {
			endpoint = telemetry.DefaultEndpoint
		}
		return map[string]any{
			"enabled_setting":    enabledSetting,
			"disabled_by_build":  blocked,
			"install_id":         "",
			"queued":             0,
			"endpoint":           endpoint,
		}
	}
	return map[string]any{
		"enabled_setting":   enabledSetting,
		"disabled_by_build": blocked,
		"install_id":        client.InstallID(),
		"queued":            client.Queued(),
		"endpoint":          client.Endpoint(),
	}
}

// telemetrySnapshot mirrors _telemetry_snapshot (+ collect_system_info).
func (s *State) telemetrySnapshot() telemetry.Snapshot {
	settings := s.SettingsSnapshot()
	s.mu.Lock()
	type accSnap struct {
		username              string
		live, recording, auto bool
	}
	accs := make([]accSnap, 0, len(s.order))
	for _, key := range s.order {
		a := s.accounts[key]
		if a == nil {
			continue
		}
		rec := false
		if job, ok := s.jobs[key]; ok && job.IsRunning() {
			rec = true
		}
		accs = append(accs, accSnap{a.Username, a.Live, rec, a.AutoRecord})
	}
	var totalSessions int64
	var totalSeconds float64
	for key, st := range s.stats {
		if _, ok := s.accounts[key]; !ok {
			continue
		}
		totalSessions += safeNonnegativeInt(st["sessions"])
		totalSeconds += safeNonnegativeFloat(st["seconds"])
	}
	completed, failed, errs := s.telemCompleted, s.telemFailed, s.telemErrors
	s.mu.Unlock()

	snap := telemetry.Snapshot{
		PollIntervalSec:            int(toIntLoose(settings["poll_interval"], 90)),
		MaxConcurrentSetting:       int(toIntLoose(settings["max_concurrent"], 9)),
		CheckConcurrencySetting:    int(toIntLoose(settings["check_concurrency"], 3)),
		GridMaxTilesSetting:        int(toIntLoose(settings["grid_max_tiles"], 16)),
		RetentionDaysSetting:       int(toIntLoose(settings["retention_days"], 0)),
		MinFreeGBSetting:           toFloatLoose(settings["min_free_gb"], 5),
		AutoRecordEnabled:          boolToInt(settingBool(settings, "auto_record", false)),
		RateSaverEnabled:           boolToInt(settingBool(settings, "rate_saver", true)),
		UpdateCheckEnabled:         boolToInt(settingBool(settings, "update_check_enabled", true)),
		UseTikRecEnabled:           boolToInt(settingBool(settings, "use_tikrec", true)),
		EncoderSetting:             settingStr(settings, "encoder", "auto"),
		PreviewQuality:             settingStr(settings, "preview_quality", "best"),
		Theme:                      settingStr(settings, "theme", "dark"),
		FingerprintProfile:         settingStr(settings, "fingerprint_profile", "chrome136"),
		LocalePrimary:              localePrimary(settingStr(settings, "locale", "en-US")),
		AccountsTracked:            len(accs),
		SessionRecordingsCompleted: int(completed),
		SessionRecordingsFailed:    int(failed),
		SessionErrors:              int(errs),
		LocalTotalSessions:         int(totalSessions),
		LocalTotalRecordingSeconds: totalSeconds,
		PythonVersion:              runtime.Version(),
	}
	usernames := make([]string, 0, len(accs))
	for _, a := range accs {
		usernames = append(usernames, a.username)
		if a.live {
			snap.AccountsLiveNow++
		}
		if a.recording {
			snap.AccountsRecordingNow++
		}
		if a.auto {
			snap.AccountsAutoRecord++
		}
	}
	snap.TrackedUsernames = usernames

	// Conditional probes (mirror Python try-blocks).
	if ffconv.FFmpegAvailable(settingStr(settings, "ffmpeg_path", "ffmpeg")) {
		snap.FFmpegAvailable = 1
	}
	snap.CookieProfileCount = len(ReadCookieProfiles(s.cookiesPath))
	if free, total := diskUsageOf(s.OutputFolder()); free > 0 || total > 0 {
		snap.OutputFreeGB = round2(float64(free) / float64(1024*1024*1024))
		snap.OutputTotalGB = round2(float64(total) / float64(1024*1024*1024))
	}
	if lib := s.recordingsLib; lib != nil {
		recs := lib.List()
		snap.RecordingsLocalCount = len(recs)
		var totalSize int64
		for _, r := range recs {
			totalSize += r.Size
		}
		if len(recs) > 0 {
			snap.RecordingsLocalSizeMB = math.Round(float64(totalSize)/float64(1024*1024)*10) / 10
		}
	}
	reqSnap := metrics.Snapshot()
	snap.ChecksFullTotal = int(numFromSnap(reqSnap, "checks_full"))
	snap.ChecksSkippedTotal = int(numFromSnap(reqSnap, "batch_skipped") + numFromSnap(reqSnap, "batch_skipped_recording") + numFromSnap(reqSnap, "batch_skipped_scheduled"))
	snap.RateLimitHitsTotal = int(numFromSnap(reqSnap, "rate_limit_hits"))
	snap.P95LatencyMS = numFromSnap(reqSnap, "p95_latency_ms")

	// OS release mirroring _telemetry_snapshot's platform branch.
	switch runtime.GOOS {
	case "windows":
		build, ver := windowsBuildNumber()
		if build >= 22000 {
			snap.OSRelease = "windows11"
		} else {
			snap.OSRelease = "windows10"
		}
		snap.OSVersion = ver
	case "darwin":
		snap.OSRelease = "macos"
	case "linux":
		snap.OSRelease = "linux"
	default:
		snap.OSRelease = runtime.GOOS
	}

	// Hardware (collect_system_info mirror, simplified GPU omission).
	logical := runtime.NumCPU()
	snap.CPULogicalCores = logical
	snap.CPUPhysicalCores = sysPhysicalCores(logical)
	snap.CPUModel = sysCPUModel()
	if total, avail := sysRAMBytes(); total > 0 {
		snap.RAMTotalGB = round2(float64(total) / float64(1024*1024*1024))
		if avail > 0 {
			snap.RAMAvailableGB = round2(float64(avail) / float64(1024*1024*1024))
			used := 100.0 * (1.0 - float64(avail)/float64(total))
			if used < 0 {
				used = 0
			}
			if used > 100 {
				used = 100
			}
			snap.RAMUsedPct = math.Round(used*10) / 10
		}
	}
	if up := sysUptimeSec(); up > 0 {
		snap.SystemUptimeSec = math.Round(up*10) / 10
	}
	_, offset := time.Now().Zone()
	snap.TZOffsetMinutes = offset / 60
	return snap
}

func diskUsageOf(dir string) (uint64, uint64) {
	return paths.DiskUsage(dir)
}

func numFromSnap(m map[string]any, key string) float64 {
	switch t := m[key].(type) {
	case float64:
		return t
	case int64:
		return float64(t)
	case int:
		return float64(t)
	}
	return 0
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func localePrimary(locale string) string {
	parts := strings.Split(strings.ReplaceAll(locale, "_", "-"), "-")
	if len(parts) > 0 && parts[0] != "" {
		return parts[0]
	}
	return "en"
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }
