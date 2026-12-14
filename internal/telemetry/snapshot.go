package telemetry

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// Snapshot carries every key _telemetry_snapshot() in state.py can emit,
// including the collect_system_info() hardware fields it merges in. JSON
// tags match the Python dict keys exactly.
//
// Zero-value semantics mirror the Python dict: fields the Python snapshot
// always sets (settings, account and session counters) are sent even when
// zero, while conditionally-probed fields (hardware, disk totals, request
// metrics, ffmpeg/cookie probes) are treated as absent when zero/empty.
type Snapshot struct {
	PollIntervalSec            int      `json:"poll_interval_sec"`
	MaxConcurrentSetting       int      `json:"max_concurrent_setting"`
	CheckConcurrencySetting    int      `json:"check_concurrency_setting"`
	GridMaxTilesSetting        int      `json:"grid_max_tiles_setting"`
	RetentionDaysSetting       int      `json:"retention_days_setting"`
	MinFreeGBSetting           float64  `json:"min_free_gb_setting"`
	AutoRecordEnabled          int      `json:"auto_record_enabled"`
	RateSaverEnabled           int      `json:"rate_saver_enabled"`
	UpdateCheckEnabled         int      `json:"update_check_enabled"`
	UseTikRecEnabled           int      `json:"use_tikrec_enabled"`
	FFmpegAvailable            int      `json:"ffmpeg_available"`
	AccountsTracked            int      `json:"accounts_tracked"`
	AccountsLiveNow            int      `json:"accounts_live_now"`
	AccountsRecordingNow       int      `json:"accounts_recording_now"`
	AccountsAutoRecord         int      `json:"accounts_auto_record"`
	CookieProfileCount         int      `json:"cookie_profile_count"`
	RecordingsLocalCount       int      `json:"recordings_local_count"`
	RecordingsLocalSizeMB      float64  `json:"recordings_local_size_mb"`
	OutputFreeGB               float64  `json:"output_free_gb"`
	OutputTotalGB              float64  `json:"output_total_gb"`
	LocalTotalSessions         int      `json:"local_total_sessions"`
	LocalTotalRecordingSeconds float64  `json:"local_total_recording_seconds"`
	SessionRecordingsCompleted int      `json:"session_recordings_completed"`
	SessionRecordingsFailed    int      `json:"session_recordings_failed"`
	SessionErrors              int      `json:"session_errors"`
	ChecksFullTotal            int      `json:"checks_full_total"`
	ChecksSkippedTotal         int      `json:"checks_skipped_total"`
	RateLimitHitsTotal         int      `json:"rate_limit_hits_total"`
	P95LatencyMS               float64  `json:"p95_latency_ms"`
	CPULogicalCores            int      `json:"cpu_logical_cores"`
	CPUPhysicalCores           int      `json:"cpu_physical_cores"`
	RAMTotalGB                 float64  `json:"ram_total_gb"`
	RAMAvailableGB             float64  `json:"ram_available_gb"`
	RAMUsedPct                 float64  `json:"ram_used_pct"`
	GPUCount                   int      `json:"gpu_count"`
	GPUVRAMMB                  float64  `json:"gpu_vram_mb"`
	SystemUptimeSec            float64  `json:"system_uptime_sec"`
	TZOffsetMinutes            int      `json:"tz_offset_minutes"`
	EncoderSetting             string   `json:"encoder_setting"`
	PreviewQuality             string   `json:"preview_quality"`
	Theme                      string   `json:"theme"`
	FingerprintProfile         string   `json:"fingerprint_profile"`
	OSRelease                  string   `json:"os_release"`
	PythonVersion              string   `json:"python_version"`
	LocalePrimary              string   `json:"locale_primary"`
	CPUModel                   string   `json:"cpu_model"`
	GPUModel                   string   `json:"gpu_model"`
	OSVersion                  string   `json:"os_version"`
	TrackedUsernames           []string `json:"tracked_usernames"`
}

type snapshotBound struct {
	name      string
	low, high float64
}

// snapshotNumericFields mirrors SNAPSHOT_NUMERIC_FIELDS in Python order.
var snapshotNumericFields = []snapshotBound{
	{name: "poll_interval_sec", low: 0, high: 86400},
	{name: "max_concurrent_setting", low: 0, high: 64},
	{name: "check_concurrency_setting", low: 0, high: 64},
	{name: "grid_max_tiles_setting", low: 0, high: 64},
	{name: "retention_days_setting", low: 0, high: 36500},
	{name: "min_free_gb_setting", low: 0, high: 100000},
	{name: "auto_record_enabled", low: 0, high: 1},
	{name: "rate_saver_enabled", low: 0, high: 1},
	{name: "update_check_enabled", low: 0, high: 1},
	{name: "use_tikrec_enabled", low: 0, high: 1},
	{name: "ffmpeg_available", low: 0, high: 1},
	{name: "accounts_tracked", low: 0, high: 100000},
	{name: "accounts_live_now", low: 0, high: 100000},
	{name: "accounts_recording_now", low: 0, high: 100000},
	{name: "accounts_auto_record", low: 0, high: 100000},
	{name: "cookie_profile_count", low: 0, high: 10000},
	{name: "recordings_local_count", low: 0, high: 1000000},
	{name: "recordings_local_size_mb", low: 0, high: 104857600},
	{name: "output_free_gb", low: 0, high: 1048576},
	{name: "local_total_sessions", low: 0, high: 10000000},
	{name: "local_total_recording_seconds", low: 0, high: 1000000000},
	{name: "session_recordings_completed", low: 0, high: 1000000},
	{name: "session_recordings_failed", low: 0, high: 1000000},
	{name: "session_errors", low: 0, high: 1000000},
	{name: "checks_full_total", low: 0, high: 10000000},
	{name: "checks_skipped_total", low: 0, high: 10000000},
	{name: "rate_limit_hits_total", low: 0, high: 10000000},
	{name: "p95_latency_ms", low: 0, high: 3600000},
	{name: "cpu_logical_cores", low: 0, high: 1024},
	{name: "cpu_physical_cores", low: 0, high: 1024},
	{name: "ram_total_gb", low: 0, high: 1048576},
	{name: "ram_available_gb", low: 0, high: 1048576},
	{name: "ram_used_pct", low: 0, high: 100},
	{name: "gpu_count", low: 0, high: 16},
	{name: "gpu_vram_mb", low: 0, high: 1048576},
	{name: "output_total_gb", low: 0, high: 1048576},
	{name: "system_uptime_sec", low: 0, high: 1000000000},
	{name: "tz_offset_minutes", low: -840, high: 840},
}

// alwaysSnapshotFields are set unconditionally by _telemetry_snapshot, so
// a zero value is meaningful and must be sent. All other numeric snapshot
// fields come from best-effort probes: zero means "unknown", hence absent.
var alwaysSnapshotFields = map[string]bool{
	"poll_interval_sec": true, "max_concurrent_setting": true,
	"check_concurrency_setting": true, "grid_max_tiles_setting": true,
	"retention_days_setting": true, "min_free_gb_setting": true,
	"auto_record_enabled": true, "rate_saver_enabled": true,
	"update_check_enabled": true, "use_tikrec_enabled": true,
	"accounts_tracked": true, "accounts_live_now": true,
	"accounts_recording_now": true, "accounts_auto_record": true,
	"local_total_sessions": true, "local_total_recording_seconds": true,
	"session_recordings_completed": true, "session_recordings_failed": true,
	"session_errors": true,
}

// snapshotEnumFields mirrors SNAPSHOT_ENUM_FIELDS (definition order; the
// Python set order is process-random but the server is order-insensitive).
var snapshotEnumFields = []string{
	"encoder_setting", "preview_quality", "theme", "fingerprint_profile",
	"os_release", "python_version", "locale_primary",
}

// snapshotTextFields mirrors SNAPSHOT_TEXT_FIELDS.
var snapshotTextFields = []string{"cpu_model", "gpu_model"}

var snapshotStringFields = []string{
	"encoder_setting", "preview_quality", "theme", "fingerprint_profile",
	"os_release", "python_version", "locale_primary",
	"cpu_model", "gpu_model", "os_version",
}

var (
	snapshotTextRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ()+.,-]{0,63}$`)
	snapshotOSVersionRe = regexp.MustCompile(`^[0-9][0-9.]{0,19}$`)
	snapshotTokenRe     = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	snapshotVersionRe   = regexp.MustCompile(`^[0-9][0-9.]{0,15}$`)
	snapshotLocaleRe    = regexp.MustCompile(`^[a-z]{2,3}$`)
	usernameRe          = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	hardwareTrademarkRe = regexp.MustCompile(`(?i)\(\s*(?:r|tm|c)\s*\)`)
	hardwareBadCharsRe  = regexp.MustCompile(`[^A-Za-z0-9 ()+.,-]`)
)

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// finiteNumber mirrors Python _finite_number: coerce, reject NaN/Inf,
// clamp to [low, high].
func finiteNumber(value any, low, high float64) (float64, bool) {
	var number float64
	switch t := value.(type) {
	case nil:
		return 0, false
	case bool:
		if t {
			number = 1
		}
	case int:
		number = float64(t)
	case int8:
		number = float64(t)
	case int16:
		number = float64(t)
	case int32:
		number = float64(t)
	case int64:
		number = float64(t)
	case uint:
		number = float64(t)
	case uint8:
		number = float64(t)
	case uint16:
		number = float64(t)
	case uint32:
		number = float64(t)
	case uint64:
		number = float64(t)
	case float32:
		number = float64(t)
	case float64:
		number = t
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return 0, false
		}
		number = f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0, false
		}
		number = f
	default:
		rv := reflect.ValueOf(value)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			number = float64(rv.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			number = float64(rv.Uint())
		case reflect.Float32, reflect.Float64:
			number = rv.Float()
		default:
			return 0, false
		}
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	if number < low {
		return low, true
	}
	if number > high {
		return high, true
	}
	return number, true
}

// pythonString mirrors str(value or "") for the forgiving snapshot inputs.
func pythonString(value any) string {
	switch t := value.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprint(t)
	}
}

func normalizeUsername(raw string) (string, bool) {
	name := strings.ToLower(strings.TrimLeft(strings.TrimSpace(raw), "@"))
	if name == "" || !usernameRe.MatchString(name) || strings.Trim(name, "._-") == "" {
		return "", false
	}
	return name, true
}

// cleanHardwareText mirrors _clean_hardware_text.
func cleanHardwareText(value string) (string, bool) {
	text := value
	if strings.ContainsAny(text, "\\/@:") {
		return "", false
	}
	text = strings.ReplaceAll(text, "®", "")
	text = strings.ReplaceAll(text, "™", "")
	text = strings.ReplaceAll(text, "©", "")
	text = hardwareTrademarkRe.ReplaceAllString(text, "")
	text = hardwareBadCharsRe.ReplaceAllString(text, "")
	text = strings.Join(strings.Fields(text), " ")
	text = strings.Trim(text, " -.,")
	if len(text) > 64 {
		text = text[:64]
	}
	text = strings.Trim(text, " -.,")
	if text != "" && snapshotTextRe.MatchString(text) {
		return text, true
	}
	return "", false
}

func snapshotUsernames(value any) []string {
	if value == nil {
		return nil
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for i := 0; i < rv.Len(); i++ {
		entry := rv.Index(i).Interface()
		name, valid := normalizeUsername(pythonString(entry))
		if !valid || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
		if len(out) >= 200 {
			break
		}
	}
	return out
}

// cleanSnapshotMap mirrors _clean_snapshot for a dict-shaped snapshot.
func cleanSnapshotMap(snapshot map[string]any) []kvPair {
	var clean []kvPair
	if snapshot == nil {
		return nil
	}
	if names := snapshotUsernames(snapshot["tracked_usernames"]); len(names) > 0 {
		clean = append(clean, kvPair{k: "tracked_usernames", v: names})
	}
	for _, f := range snapshotNumericFields {
		raw, present := snapshot[f.name]
		if !present {
			continue
		}
		if v, ok := finiteNumber(raw, f.low, f.high); ok {
			clean = append(clean, kvPair{k: f.name, v: round3(v)})
		}
	}
	for _, key := range snapshotEnumFields {
		raw, present := snapshot[key]
		if !present {
			continue
		}
		value := strings.ToLower(strings.TrimSpace(pythonString(raw)))
		switch key {
		case "python_version":
			if versionRe.MatchString(value) || snapshotVersionRe.MatchString(value) {
				clean = append(clean, kvPair{k: key, v: truncateRunes(value, 16)})
			}
		case "locale_primary":
			if snapshotLocaleRe.MatchString(value) {
				clean = append(clean, kvPair{k: key, v: value})
			}
		default:
			if snapshotTokenRe.MatchString(value) {
				clean = append(clean, kvPair{k: key, v: value})
			}
		}
	}
	for _, key := range snapshotTextFields {
		raw, present := snapshot[key]
		if !present {
			continue
		}
		if cleaned, ok := cleanHardwareText(pythonString(raw)); ok {
			clean = append(clean, kvPair{k: key, v: cleaned})
		}
	}
	if raw, present := snapshot["os_version"]; present {
		v := strings.TrimSpace(pythonString(raw))
		if snapshotOSVersionRe.MatchString(v) {
			clean = append(clean, kvPair{k: "os_version", v: v})
		}
	}
	return clean
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// snapshotToMap converts the typed Snapshot to the dict shape Python's
// _telemetry_snapshot returns, dropping conditionally-probed zero fields.
func snapshotToMap(s Snapshot) map[string]any {
	data, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	for _, f := range snapshotNumericFields {
		if alwaysSnapshotFields[f.name] {
			continue
		}
		if v, ok := m[f.name]; ok {
			if fv, isNum := v.(float64); isNum && fv == 0 {
				delete(m, f.name)
			}
		}
	}
	for _, name := range snapshotStringFields {
		if v, ok := m[name].(string); ok && v == "" {
			delete(m, name)
		}
	}
	if len(s.TrackedUsernames) == 0 {
		delete(m, "tracked_usernames")
	}
	return m
}

func cleanSnapshotValue(v any) []kvPair {
	switch t := v.(type) {
	case nil:
		return nil
	case Snapshot:
		return cleanSnapshotMap(snapshotToMap(t))
	case *Snapshot:
		if t == nil {
			return nil
		}
		return cleanSnapshotMap(snapshotToMap(*t))
	case map[string]any:
		return cleanSnapshotMap(t)
	default:
		return nil
	}
}
