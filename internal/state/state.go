// Package state mirrors src/gui/webapp/state.py (Phase 1 scope: settings,
// accounts, stats, logs, storage status — no recorder/scheduler yet).
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/discordrpc"
	"github.com/fervids/Live-Recorder-Studio/internal/eulerchat"
	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/naming"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
	"github.com/fervids/Live-Recorder-Studio/internal/paths"
	"github.com/fervids/Live-Recorder-Studio/internal/platform"
	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
	"github.com/fervids/Live-Recorder-Studio/internal/scheduler"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/telemetry"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Version mirrors Info.VERSION (src/utils/enums.py) and is the single
// source of truth for the Go build; release packaging overrides it via
// -ldflags "-X github.com/fervids/Live-Recorder-Studio/internal/state.Version=X.Y.Z".
var Version = "9.7.0"

// SharedDiscordClientID mirrors discord_rpc.SHARED_CLIENT_ID (a public
// identifier, not a secret).
const SharedDiscordClientID = "1581849652481753111"

const (
	logEventMessageLimit  = 500
	logRingMax            = 600
	avatarCacheMaxAgeS    = 86400
	subscriberQueueSize   = 500
	sharedDiscordClientID = SharedDiscordClientID
)

// ---------------------------------------------------------------------------
// Loose numeric helpers (mirror _integer/_number/_finite_number semantics)
// ---------------------------------------------------------------------------

func toFloatLoose(v any, def float64) float64 {
	switch t := v.(type) {
	case nil:
		return def
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return def
		}
		return f
	case string:
		if t == "" {
			return def
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return def
		}
		return f
	case bool:
		if t {
			return 1
		}
		return 0
	}
	return def
}

func toIntLoose(v any, def int64) int64 {
	switch t := v.(type) {
	case nil:
		return def
	case string:
		if t == "" {
			return def
		}
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			// Python int("1.9") raises → default.
			return def
		}
		return n
	case bool:
		if t {
			return 1
		}
		return 0
	default:
		f := toFloatLoose(v, math.NaN())
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return def
		}
		return int64(f) // truncates toward zero like Python int()
	}
}

func finiteNumber(v any, def float64) float64 {
	f := toFloatLoose(v, def)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return def
	}
	return f
}

func safeNonnegativeFloat(v any) float64 {
	f := finiteNumber(v, 0)
	if f < 0 {
		return 0
	}
	return f
}

func safeNonnegativeInt(v any) int64 {
	n := int64(finiteNumber(v, 0))
	if n < 0 {
		return 0
	}
	return n
}

// safeSessionSamples mirrors _safe_session_samples: last 720 entries,
// only finite non-negative [timestamp, viewers] pairs, as ints.
func safeSessionSamples(value any) [][]int64 {
	arr, ok := value.([]any)
	if !ok {
		if alt, ok2 := value.([][]int64); ok2 {
			arr = make([]any, len(alt))
			for i, s := range alt {
				arr[i] = s
			}
		} else {
			return [][]int64{}
		}
	}
	if len(arr) > 720 {
		arr = arr[len(arr)-720:]
	}
	out := [][]int64{}
	for _, item := range arr {
		pair, ok := item.([]any)
		if !ok || len(pair) < 2 {
			// Tolerate already-normalised [][]int64 rows.
			if row, ok2 := item.([]int64); ok2 && len(row) >= 2 {
				out = append(out, []int64{row[0], row[1]})
			}
			continue
		}
		ts := finiteNumber(pair[0], -1)
		vw := finiteNumber(pair[1], -1)
		if ts < 0 || vw < 0 {
			continue
		}
		out = append(out, []int64{int64(ts), int64(vw)})
	}
	return out
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func strValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		// Python str(5.0) == "5.0"; integral floats keep ".0".
		if t == math.Trunc(t) && !math.IsInf(t, 0) {
			return fmt.Sprintf("%v.0", int64(t))
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

// ---------------------------------------------------------------------------
// Settings defaults (mirror DEFAULT_SETTINGS in state.py)
// ---------------------------------------------------------------------------

func DefaultSettings() map[string]any {
	home, _ := os.UserHomeDir()
	return map[string]any{
		"output_dir":               filepath.Join(home, "Videos", "TikTokRecorder"),
		"filename_template":        naming.DefaultTemplate,
		"poll_interval":            90,
		"auto_record":              false,
		"notify_all_live":          false,
		"max_concurrent":           9,
		"bitrate":                  "",
		"ffmpeg_path":              "ffmpeg",
		"preview_quality":          "best",
		"grid_max_tiles":           16,
		"min_free_gb":              5,
		"retention_days":           0,
		"max_recording_seconds":    0,
		"theme":                    "dark",
		"window_material":          "flat",
		"liquid_glass":             false,
		"use_tikrec":               true,
		"check_concurrency":        3,
		"proxy":                    "",
		"euler_api_key":            "",
		"webhook_url":              "",
		"discord_presence":         false,
		"discord_client_id":        "",
		"notify_on_live":           true,
		"notify_on_start":          false,
		"notify_on_finish":         true,
		"notify_on_error":          true,
		"notify_sound":             true,
		"encoder":                  "auto",
		"rate_saver":               true,
		"cookie_gate_ack":          false,
		"offline_backoff_max":      900,
		"resume_window_seconds":    120,
		"fingerprint_profile":      "chrome136",
		"locale":                   "en-US",
		"http2_enabled":            true,
		"tls_version":              "auto",
		"request_timeout_s":        15,
		"min_request_gap_ms":       500,
		"gap_jitter_ms":            700,
		"jitter_profile":           "lognormal",
		"jitter_cv":                0.35,
		"jitter_min_s":             3,
		"jitter_max_s":             25,
		"phase_spread":             true,
		"scheduler_tick_s":         10,
		"respect_retry_after":      true,
		"adaptive_enabled":         true,
		"max_detect_delay_s":       120,
		"human_window_enabled":     false,
		"update_check_enabled":     true,
		"update_last_check":        "",
		"update_last_seen_version": "",
		"update_notes":             "",
		"update_notes_version":     "",
		"update_staged_version":    "",
		// Telemetry is on by default and can be turned off in Settings.
		"telemetry_enabled":  true,
		"telemetry_endpoint": "",
	}
}

// Themes lists the colour themes; true marks a light one. web/app.js
// (LIGHT_THEMES) and web/styles.css (data-palette) carry the same names.
var Themes = map[string]bool{
	"dark": false, "blackout": false, "tungsten": false, "phosphor": false, "midnight": false,
	"light": true, "paper": true, "fog": true,
	"mocha": false, "latte": true, "nord": false, "dracula": false, "gruvbox": false, "tokyo-night": false, "rose-pine": false,
}

var windowMaterials = map[string]bool{"flat": true, "liquid_glass": true, "mica": true}

// NormaliseWindowMaterial mirrors normalise_window_material.
func NormaliseWindowMaterial(settings map[string]any) {
	material, _ := settings["window_material"].(string)
	if !windowMaterials[material] {
		if lg, _ := settings["liquid_glass"].(bool); lg {
			material = "liquid_glass"
		} else {
			material = "flat"
		}
	}
	settings["window_material"] = material
	settings["liquid_glass"] = material == "liquid_glass"
}

// ---------------------------------------------------------------------------
// Username handling (mirror sanitize_username + LiveInfoFetcher.parse_input)
// ---------------------------------------------------------------------------

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func platformOrDefault(v any) string {
	if s, ok := v.(string); ok {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "tiktok" || s == "x" {
			return s
		}
	}
	return "tiktok"
}

func SanitizeUsername(value any) string {
	s, ok := value.(string)
	if !ok {
		return ""
	}
	name := strings.TrimSpace(strings.TrimSpace(s))
	name = strings.TrimPrefix(name, "@")
	name = strings.TrimSpace(name)
	if strings.Trim(name, "._-") == "" {
		return ""
	}
	if !usernameRe.MatchString(name) {
		return ""
	}
	return name
}

var (
	plainUsernameRe = regexp.MustCompile(`^@?[A-Za-z0-9._]{1,40}$`)
	tiktokAtRe      = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.|vm\.|vt\.)?tiktok\.com/@([^/?#\s]+)`)
	shortLinkRe     = regexp.MustCompile(`(?i)(?:https?://)?(?:vm|vt)\.tiktok\.com/[^\s]+`)
	splitFragmentRe = regexp.MustCompile(`[/?#\s]`)
	httpsPrefixRe   = regexp.MustCompile(`(?i)^https?://`)
)

// ParseInput mirrors LiveInfoFetcher.parse_input (text-only paths).
func ParseInput(value string) (username, url string) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", ""
	}
	if plainUsernameRe.MatchString(v) {
		return strings.TrimPrefix(v, "@"), ""
	}
	if m := tiktokAtRe.FindStringSubmatch(v); m != nil {
		return strings.Trim(m[1], "/"), v
	}
	if shortLinkRe.MatchString(v) {
		u := v
		if !httpsPrefixRe.MatchString(u) {
			u = "https://" + u
		}
		return "", u
	}
	return splitFragmentRe.Split(strings.TrimPrefix(v, "@"), 2)[0], ""
}

// ---------------------------------------------------------------------------
// Cookie profiles (mirror read_cookie_profiles / _cookie_source_files)
// ---------------------------------------------------------------------------

type CookieProfile struct {
	Name     string
	Cookies  map[string]any
	DeviceID string
	Index    int
	Source   string
}

func (p CookieProfile) SessionID() string {
	if v, ok := p.Cookies["sessionid"].(string); ok {
		return v
	}
	return ""
}

func cookieSourceFiles(cookiesPath string) []string {
	dir := filepath.Dir(cookiesPath)
	var extras []string
	if matches, err := filepath.Glob(filepath.Join(dir, "cookies-*.json")); err == nil {
		extras = matches
	}
	sort.Slice(extras, func(i, j int) bool {
		si, ei := os.Stat(extras[i])
		sj, ej := os.Stat(extras[j])
		var mi, mj int64
		if ei == nil {
			mi = si.ModTime().UnixNano()
		}
		if ej == nil {
			mj = sj.ModTime().UnixNano()
		}
		if mi != mj {
			return mi < mj
		}
		return extras[i] < extras[j]
	})
	return append([]string{cookiesPath}, extras...)
}

// ReadCookieProfiles loads profiles exactly like read_cookie_profiles
// (fresh from disk each call; the Python version caches by mtime/size).
func ReadCookieProfiles(cookiesPath string) []CookieProfile {
	var profiles []CookieProfile
	for idx, path := range cookieSourceFiles(cookiesPath) {
		data := map[string]any{}
		if raw, err := os.ReadFile(path); err == nil {
			var v any
			if json.Unmarshal(raw, &v) == nil {
				switch t := v.(type) {
				case map[string]any:
					data = t
				case []any:
					data = map[string]any{"__list__": t}
				default:
					data = map[string]any{}
				}
			}
		}
		// Expand this source into entries.
		var entries []map[string]any
		if list, ok := data["__list__"].([]any); ok {
			for _, e := range list {
				if m, ok := e.(map[string]any); ok {
					entries = append(entries, m)
				}
			}
		} else if c, ok := data["cookies"].(map[string]any); ok {
			_ = c
			entries = []map[string]any{data}
		} else {
			entries = []map[string]any{{"name": fmt.Sprintf("cookie-%d", idx+1), "cookies": data}}
		}
		for _, entry := range entries {
			cookiesRaw, hasKey := entry["cookies"]
			var cookies map[string]any
			if hasKey {
				cookies, _ = cookiesRaw.(map[string]any)
			} else {
				cookies = entry
			}
			if len(cookies) == 0 {
				continue
			}
			name, _ := entry["name"].(string)
			if name == "" {
				name = fmt.Sprintf("cookie-%d", len(profiles)+1)
			}
			deviceID, _ := entry["device_id"].(string)
			if deviceID == "" {
				fingerprint := ""
				if sid, ok := cookies["sessionid"].(string); ok && sid != "" {
					fingerprint = sid
				} else {
					raw, _ := json.Marshal(cookies)
					fingerprint = string(raw)
				}
				sum := sha256.Sum256([]byte(fingerprint))
				// Python: str(int(sha256(...)[:16], 16)) — decimal of first 16 hex digits.
				n, err := strconv.ParseUint(hex.EncodeToString(sum[:])[:16], 16, 64)
				if err == nil {
					deviceID = strconv.FormatUint(n, 10)
				}
			}
			profiles = append(profiles, CookieProfile{
				Name:     name,
				Cookies:  cookies,
				DeviceID: deviceID,
				Index:    len(profiles),
				Source:   path,
			})
		}
	}
	return profiles
}

// ---------------------------------------------------------------------------
// Accounts
// ---------------------------------------------------------------------------

type Account struct {
	Username      string
	Platform      string
	AutoRecord    bool
	SaveChat      bool
	Added         float64
	Live          bool
	Viewers       int64
	Title         string
	Nickname      string
	Avatar        string
	Cover         string
	RoomID        string
	Streams       []tiktok.Stream
	LastChecked   int64
	Error         string
	CookieProfile *int64
	Tags          []string
	Notes         string
	Priority      int64

	avatarCached string

	// Runtime-only fields (mirror the "_" keys in Python account dicts;
	// never persisted by _payload).
	RoomResolvedAt     float64
	OfflineStreak      int64
	AvatarCacheSource  string
	AvatarCacheAt      float64
	AvatarCacheRetryAt float64

	// Cookie health (Phase 1a). "ok", "expired", or "blocked".
	CookieStatus    string
	CookieCheckedAt float64
	LastFailureKind string
}

func normalizeTags(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		if alt, ok2 := v.([]string); ok2 {
			out := []string{}
			for _, t := range alt {
				if s := strings.TrimSpace(t); s != "" {
					out = append(out, truncateRunes(s, 40))
					if len(out) >= 20 {
						break
					}
				}
			}
			return out
		}
		return []string{}
	}
	out := []string{}
	for _, t := range arr {
		s := strings.TrimSpace(strValue(t))
		if s != "" {
			out = append(out, truncateRunes(s, 40))
			if len(out) >= 20 {
				break
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// State
// ---------------------------------------------------------------------------

type LogEntry struct {
	TS      float64 `json:"ts"`
	Level   string  `json:"level"`
	Message string  `json:"message"`
}

type State struct {
	mu     sync.Mutex
	saveMu sync.Mutex // serializes snapshot+persist in Save without holding mu during I/O

	store       *store.Store
	dataDir     string
	cookiesPath string

	Settings    map[string]any
	accounts    map[string]*Account
	order       []string
	stats       map[string]map[string]any
	sessionsLog []map[string]any
	logs        []LogEntry

	subscribers map[chan map[string]any]struct{}

	loadFailed     bool
	lastLoadError  string
	lastPersistErr time.Time

	// Recorder / checker runtime state (Phase 2).
	jobs            map[string]*recorder.Job
	checking        map[string]bool
	nextCheck       map[string]float64
	checkBackoff    map[string]int
	manualStop      map[string]bool
	resumePending   map[string]bool
	cookieHealth    map[string]cookieVerdict // by login session
	offlineSince    map[string]float64
	// Consecutive dead-stream failures, and when auto-record may try again.
	deadStreak      map[string]int
	deadRetryAt     map[string]float64
	lastJobEnd      map[string]float64
	starting        map[string]bool
	profileCacheSig string
	profileCache    *fingerprint.Profile
	pacerCacheSig   string
	pacerCache      *pacing.Pacer

	apiPoolMu  sync.Mutex
	apiPool    map[string][]*pooledAPI
	avatarClMu sync.Mutex
	avatarCl   map[string]*httpclient.Client

	// fetchOverride replaces the network fetcher in checkAccountClaimed
	// (unit tests only; nil in production).
	fetchOverride       func(username, liveURL, roomID string) liveinfo.Info
	recorderAPIOverride func() recorder.API // tests only: keeps StartRecording offline
	// cookieProbeOverride replaces the network probe (unit tests only).
	cookieProbeOverride func(cookies []httpclient.CookiePair) string

	recordingsLib *recordings.Library

	// Telemetry client + session counters (Phase 4).
	telemetryDisabledByBuild bool
	telemClient              *telemetry.Client
	telemCompleted           int64
	telemFailed              int64
	telemErrors              int64

	discordClient   *discordrpc.Client
	previewActivity *previewActivity

	// cookieMu guards cookie-profile file CRUD (mirror _COOKIE_PROFILE_LOCK).
	cookieMu sync.Mutex

	// Scheduler + job progress (Phase 4).
	scheduler        *scheduler.Scheduler
	schedulerRunning bool
	jobProgress      map[string]jobProgressEntry
	discordHook      func()
	pendingStop      chan struct{}
	pendingOnce      sync.Once

	// persist is the disk writer (store.Save in production; test seam for
	// deterministic Save-order tests).
	persist func(store.Payload) error

	// runningJobs retains pointers to live capture jobs even if their account
	// entry was removed (or the watchdog dropped s.jobs[key]), so their output
	// stays protected until the job goroutine exits.
	runningJobs map[*recorder.Job]struct{}
	chats       map[*recorder.Job]*eulerchat.Capture // nil once tried but not running

	chatPausedUntil time.Time
	watch           *chatWatch // chat of the creator on screen
	shutdownCh      chan struct{}
	shutdownOnce    sync.Once
}

// New loads state from the store, mirroring AppState._load's merge rules
// (minus legacy migrations and .bak recovery, both Python-side concerns
// that only matter when the live DB is empty — see Phase 2 notes).
func New(st *store.Store, dataDir, cookiesPath string) *State {
	s := &State{
		store:         st,
		dataDir:       dataDir,
		cookiesPath:   cookiesPath,
		Settings:      DefaultSettings(),
		accounts:      map[string]*Account{},
		stats:         map[string]map[string]any{},
		subscribers:   map[chan map[string]any]struct{}{},
		jobs:          map[string]*recorder.Job{},
		checking:      map[string]bool{},
		nextCheck:     map[string]float64{},
		checkBackoff:  map[string]int{},
		manualStop:    map[string]bool{},
		resumePending: map[string]bool{},
		cookieHealth:  map[string]cookieVerdict{},
		offlineSince:  map[string]float64{},
		deadStreak:    map[string]int{},
		deadRetryAt:   map[string]float64{},
		lastJobEnd:    map[string]float64{},
		starting:      map[string]bool{},
		apiPool:       map[string][]*pooledAPI{},
		avatarCl:      map[string]*httpclient.Client{},
		runningJobs:   map[*recorder.Job]struct{}{},
		chats:         map[*recorder.Job]*eulerchat.Capture{},
		shutdownCh:    make(chan struct{}),
	}
	s.persist = s.store.Save
	payload, err := st.Load()
	if err != nil {
		s.loadFailed = true
		s.lastLoadError = err.Error()
		payload = store.DefaultPayload()
	}
	s.mergeLoad(payload)
	s.recordingsLib = recordings.New(func() string { return s.OutputFolder() }, s.SettingString("ffmpeg_path"))
	s.jobProgress = map[string]jobProgressEntry{}
	s.scheduler = scheduler.New(s)
	return s
}

// RecordingsLibrary exposes the recordings library (Phase 3 routes).
func (s *State) RecordingsLibrary() *recordings.Library { return s.recordingsLib }

func (s *State) mergeLoad(p store.Payload) {
	if p.Settings != nil {
		for k, v := range p.Settings {
			if _, known := s.Settings[k]; known {
				s.Settings[k] = v
			}
		}
		// 4 was the old factory default for Multiview autoplay. Lift installs
		// that still carry that default to the new 16-tile default; any other
		// saved value (including explicit lower/higher choices) is kept.
		if rawGrid, ok := p.Settings["grid_max_tiles"]; ok && toIntLoose(rawGrid, 4) == 4 {
			s.Settings["grid_max_tiles"] = 16
		}
		if _, explicit := p.Settings["window_material"]; !explicit {
			delete(s.Settings, "window_material")
		}
	}
	NormaliseWindowMaterial(s.Settings)

	droppedX := 0
	for _, raw := range p.Accounts {
		name := SanitizeUsername(raw["username"])
		if name == "" {
			continue
		}
		plat := platformOrDefault(raw["platform"])
		// Accounts created by the removed X broadcast feature cannot be
		// resolved any more; drop them on load and persist the cleaned state.
		if plat == "x" {
			droppedX++
			continue
		}
		key := strings.ToLower(name)
		var profile *int64
		if raw["cookie_profile"] != nil {
			v := toIntLoose(raw["cookie_profile"], 0)
			if v < 0 {
				v = 0
			}
			profile = &v
		}
		acc := &Account{
			Username:       name,
			Platform:       plat,
			AutoRecord:     truthy(raw["auto_record"]),
			SaveChat:       truthy(raw["save_chat"]),
			Added:          toFloatLoose(raw["added"], float64(time.Now().Unix())),
			RoomID:         strValue(raw["room_id"]),
			RoomResolvedAt: toFloatLoose(raw["room_resolved_at"], 0),
			Streams:        []tiktok.Stream{},
			CookieProfile:  profile,
			Tags:           normalizeTags(raw["tags"]),
			Notes:          truncateRunes(strValue(raw["notes"]), 2000),
			Priority:       clampInt(toIntLoose(raw["priority"], 0), 0, 100),
		}
		s.accounts[key] = acc
	}
	// Order: stored order filtered to known accounts, then any missing.
	order := []string{}
	seen := map[string]bool{}
	for _, n := range p.Order {
		key := strings.ToLower(n)
		if _, ok := s.accounts[key]; ok && !seen[key] {
			order = append(order, key)
			seen[key] = true
		}
	}
	if len(order) == 0 {
		for _, raw := range p.Accounts {
			name := SanitizeUsername(raw["username"])
			key := strings.ToLower(name)
			if _, ok := s.accounts[key]; ok && !seen[key] {
				order = append(order, key)
				seen[key] = true
			}
		}
	} else {
		for key := range s.accounts {
			if !seen[key] {
				order = append(order, key)
				seen[key] = true
			}
		}
	}
	s.order = order

	profileCount := len(ReadCookieProfiles(s.cookiesPath))
	for i, key := range order {
		if s.accounts[key].CookieProfile == nil {
			v := int64(i % maxInt(1, profileCount))
			s.accounts[key].CookieProfile = &v
		}
	}

	// Stats (normalised like _load) + sessions log.
	s.stats = map[string]map[string]any{}
	for rawKey, rawValue := range p.Stats {
		key := strings.ToLower(rawKey)
		st := map[string]any{
			"samples":  safeSessionSamples(rawValue["samples"]),
			"sessions": safeNonnegativeInt(rawValue["sessions"]),
			"seconds":  safeNonnegativeFloat(rawValue["seconds"]),
		}
		for k, v := range rawValue {
			if k != "samples" && k != "sessions" && k != "seconds" {
				st[k] = v
			}
		}
		s.stats[key] = st
	}
	s.sessionsLog = []map[string]any{}
	for _, e := range p.SessionsLog {
		s.sessionsLog = append(s.sessionsLog, e)
	}
	if len(s.sessionsLog) > 200 {
		s.sessionsLog = s.sessionsLog[len(s.sessionsLog)-200:]
	}
	s.Settings["poll_interval"] = maxInt64(65, toIntLoose(s.Settings["poll_interval"], 90))
	for key := range s.stats {
		if _, ok := s.accounts[key]; !ok {
			delete(s.stats, key)
		}
	}
	for key := range s.accounts {
		if _, ok := s.stats[key]; !ok {
			s.stats[key] = map[string]any{"samples": [][]int64{}, "sessions": int64(0), "seconds": 0.0}
		}
	}
	s.Log("info", "State loaded.")
	if droppedX > 0 {
		s.Log("warn", fmt.Sprintf("Removed %d legacy X broadcast account(s); this version records TikTok only.", droppedX))
		s.Save()
	}
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case nil:
		return false
	default:
		return true
	}
}

func clampInt(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (s *State) LoadFailed() bool { return s.loadFailed }

// payloadLocked mirrors _payload (caller holds lock).
func (s *State) payloadLocked() store.Payload {
	settings := make(map[string]any, len(s.Settings))
	for k, v := range s.Settings {
		settings[k] = v
	}
	stats := map[string]map[string]any{}
	for k, v := range s.stats {
		if _, ok := s.accounts[k]; ok {
			cpy := make(map[string]any, len(v))
			for kk, vv := range v {
				cpy[kk] = vv
			}
			stats[k] = cpy
		}
	}
	sessions := s.sessionsLog
	if len(sessions) > 200 {
		sessions = sessions[len(sessions)-200:]
	}
	accounts := []map[string]any{}
	appendAcc := func(a *Account) {
		var cp any
		if a.CookieProfile != nil {
			cp = *a.CookieProfile
		}
		accounts = append(accounts, map[string]any{
			"username":         a.Username,
			"platform":         a.Platform,
			"auto_record":      a.AutoRecord,
			"save_chat":        a.SaveChat,
			"added":            a.Added,
			"room_id":          a.RoomID,
			"room_resolved_at": a.RoomResolvedAt,
			"cookie_profile":   cp,
			"tags":             a.Tags,
			"notes":            a.Notes,
			"priority":         a.Priority,
		})
	}
	for _, key := range s.order {
		if a, ok := s.accounts[key]; ok {
			appendAcc(a)
		}
	}
	for key, a := range s.accounts {
		found := false
		for _, k := range s.order {
			if k == key {
				found = true
				break
			}
		}
		if !found {
			appendAcc(a)
		}
	}
	order := append([]string(nil), s.order...)
	return store.Payload{
		SchemaVersion: 1,
		Settings:      settings,
		Order:         order,
		Stats:         stats,
		SessionsLog:   append([]map[string]any(nil), sessions...),
		Accounts:      accounts,
	}
}

// Save persists state, mirroring AppState.save (load-failed guard,
// rate-limited persist-failure log).
func (s *State) Save() {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	if s.loadFailed {
		s.mu.Unlock()
		s.logPersistFailureLocked()
		return
	}
	payload := s.payloadLocked()
	s.mu.Unlock()
	if err := s.persist(payload); err != nil {
		s.logPersistFailureLocked()
	}
}

func (s *State) logPersistFailureLocked() {
	s.mu.Lock()
	now := time.Now()
	if now.Sub(s.lastPersistErr) >= time.Minute {
		s.lastPersistErr = now
		s.mu.Unlock()
		s.Log("error", "Changes could not be saved to disk; check storage.")
		return
	}
	s.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Logging + broadcast
// ---------------------------------------------------------------------------

func (s *State) Log(level, message string) {
	message = s.scrubText(message)
	entry := LogEntry{TS: float64(time.Now().UnixMilli()) / 1000, Level: level, Message: message}
	s.mu.Lock()
	s.logs = append(s.logs, entry)
	if len(s.logs) > logRingMax {
		s.logs = append([]LogEntry(nil), s.logs[len(s.logs)-logRingMax:]...)
	}
	if level == "error" {
		s.telemErrors++
	}
	s.mu.Unlock()
	if level == "error" {
		if client := s.telemetryClient(); client != nil {
			kind, stage, detail := telemetry.ClassifyError(message, "app")
			client.AppError(kind, stage, detail)
		}
	}
	safe := entry
	safe.Message = truncateRunes(message, logEventMessageLimit)
	s.Broadcast("log", map[string]any{"log": safe})
}

func (s *State) Logs() []LogEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]LogEntry, len(s.logs))
	copy(out, s.logs)
	return out
}

func (s *State) Subscribe() chan map[string]any {
	q := make(chan map[string]any, subscriberQueueSize)
	s.mu.Lock()
	s.subscribers[q] = struct{}{}
	s.mu.Unlock()
	return q
}

func (s *State) Unsubscribe(q chan map[string]any) {
	s.mu.Lock()
	delete(s.subscribers, q)
	s.mu.Unlock()
}

// Broadcast mirrors broadcast(): msg = {type, ts, **payload}, drop on full.
func (s *State) Broadcast(kind string, payload map[string]any) {
	select {
	case <-s.shutdownCh:
		return
	default:
	}
	msg := map[string]any{"type": kind, "ts": float64(time.Now().UnixMilli()) / 1000}
	for k, v := range payload {
		msg[k] = v
	}
	s.mu.Lock()
	subs := make([]chan map[string]any, 0, len(s.subscribers))
	for q := range s.subscribers {
		subs = append(subs, q)
	}
	s.mu.Unlock()
	for _, q := range subs {
		select {
		case q <- msg:
		default:
		}
	}
}

// ---------------------------------------------------------------------------
// Settings access
// ---------------------------------------------------------------------------

func (s *State) SettingsSnapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]any, len(s.Settings))
	for k, v := range s.Settings {
		out[k] = v
	}
	return out
}

// ApplySettings merges updates, persists, and returns the new settings copy.
func (s *State) ApplySettings(updates map[string]any) map[string]any {
	s.mu.Lock()
	for k, v := range updates {
		s.Settings[k] = v
	}
	if _, ok := updates["euler_api_key"]; ok {
		s.chatPausedUntil = time.Time{} // the pause was for the old key's plan
	}
	out := make(map[string]any, len(s.Settings))
	for k, v := range s.Settings {
		out[k] = v
	}
	s.mu.Unlock()
	s.Save()
	if s.recordingsLib != nil {
		if v, ok := out["ffmpeg_path"].(string); ok {
			s.recordingsLib.SetFFmpegPath(v)
		}
	}
	return out
}

func (s *State) Setting(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Settings[key]
}

func (s *State) SettingString(key string) string {
	v, _ := s.Setting(key).(string)
	return v
}

func (s *State) SettingBool(key string, def bool) bool {
	switch t := s.Setting(key).(type) {
	case bool:
		return t
	case string:
		return strings.ToLower(t) == "true"
	case float64:
		return t != 0
	case nil:
		return def
	}
	return def
}

// ---------------------------------------------------------------------------
// Accounts (public shapes + mutations)
// ---------------------------------------------------------------------------

func (s *State) avatarCachePath(username string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(username)) + "\x00avatar"))
	return filepath.Join(s.dataDir, "avatar_cache", hex.EncodeToString(sum[:])+".b64")
}

func (s *State) adoptCachedAvatarLocked(a *Account) {
	if a.avatarCached != "" {
		return
	}
	path := s.avatarCachePath(a.Username)
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return
	}
	if time.Since(st.ModTime()) > avatarCacheMaxAgeS*time.Second {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if txt := strings.TrimSpace(string(data)); txt != "" {
		a.avatarCached = txt
	}
}

// publicAccountLocked mirrors public_account (no recorder jobs in Phase 1).
func (s *State) publicAccountLocked(a *Account, includeStreams bool) map[string]any {
	s.adoptCachedAvatarLocked(a)
	var streams any
	if includeStreams {
		if a.Streams == nil {
			streams = []tiktok.Stream{}
		} else {
			streams = a.Streams
		}
	} else {
		streams = []tiktok.Stream{}
	}
	var avatarCached any
	if a.avatarCached != "" {
		avatarCached = a.avatarCached
	}
	var cp any
	if a.CookieProfile != nil {
		cp = *a.CookieProfile
	}
	tags := a.Tags
	if tags == nil {
		tags = []string{}
	}
	// Job-aware fields (mirror public_account's job lookup).
	recording := false
	elapsed := 0.0
	var bytesWritten int64
	jobStatus := "idle"
	if job, ok := s.jobs[strings.ToLower(a.Username)]; ok && job != nil {
		st := job.Stats()
		running := job.IsRunning()
		jobStatus = st.Status
		if !running && (jobStatus == "starting" || jobStatus == "recording" || jobStatus == "stopping" || jobStatus == "converting") {
			jobStatus = "stopped"
		}
		recording = running && (jobStatus == "starting" || jobStatus == "recording")
		elapsed = st.Elapsed
		bytesWritten = st.BytesWritten
	}
	return map[string]any{
		"username":          a.Username,
		"platform":          a.Platform,
		"auto_record":       a.AutoRecord,
		"save_chat":         a.SaveChat,
		"live":              a.Live,
		"viewers":           a.Viewers,
		"title":             a.Title,
		"nickname":          a.Nickname,
		"avatar":            a.Avatar,
		"cover":             a.Cover,
		"avatar_cached":     avatarCached,
		"room_id":           a.RoomID,
		"streams":           streams,
		"last_checked":      a.LastChecked,
		"error":             a.Error,
		"recording":         recording,
		"elapsed":           round1(elapsed),
		"bytes":             bytesWritten,
		"job_status":        jobStatus,
		"cookie_profile":    cp,
		"tags":              tags,
		"notes":             a.Notes,
		"priority":          a.Priority,
		"cookie_status":     a.CookieStatus,
		"cookie_checked_at": a.CookieCheckedAt,
		"last_failure_kind": a.LastFailureKind,
	}
}

func (s *State) PublicAccount(name string) map[string]any {
	key := strings.ToLower(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.accounts[key]
	if !ok {
		return nil
	}
	return s.publicAccountLocked(a, true)
}

func (s *State) AccountsPublic(includeStreams bool) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []map[string]any{}
	for _, key := range s.order {
		if a, ok := s.accounts[key]; ok {
			out = append(out, s.publicAccountLocked(a, includeStreams))
		}
	}
	return out
}

func (s *State) broadcastAccounts() {
	s.Broadcast("accounts", map[string]any{"accounts": s.AccountsPublic(false)})
}

// SetFetchOverrideForTest replaces the network fetcher in checkAccountClaimed.
func (s *State) SetFetchOverrideForTest(fn func(username, liveURL, roomID string) liveinfo.Info) {
	s.mu.Lock()
	s.fetchOverride = fn
	s.mu.Unlock()
}

// insertAccount mirrors _insert_account, returning (public, created).
func (s *State) insertAccount(input string) (map[string]any, bool) {
	return s.insertAccountWithRoom(input, "")
}

func (s *State) insertAccountWithRoom(input, roomID string) (map[string]any, bool) {
	provider, username, url, _ := platform.Detect(input)
	if provider == nil {
		provider = platform.Get("tiktok")
	}
	if username == "" && url == "" {
		// Fall back to legacy ParseInput for inputs the providers did not claim.
		username, url = ParseInput(input)
	}
	name := SanitizeUsername(username)
	platformID := "tiktok"
	if provider != nil {
		platformID = provider.ID()
	}
	if name == "" && url != "" {
		// Short link: resolve once over the network (guest profile 0).
		if resolved := s.resolveUsernameFromURL(url); resolved != "" {
			name = resolved
		}
	}
	if name == "" {
		name = roomID
	}
	if name == "" {
		return nil, false
	}
	key := strings.ToLower(name)
	s.mu.Lock()
	if existing, ok := s.accounts[key]; ok {
		pub := s.publicAccountLocked(existing, true)
		s.mu.Unlock()
		return pub, false
	}
	profileCount := len(ReadCookieProfiles(s.cookiesPath))
	cp := int64(len(s.accounts) % maxInt(1, profileCount))
	acc := &Account{
		Username:      name,
		Platform:      platformID,
		Added:         float64(time.Now().Unix()),
		RoomID:        roomID,
		Streams:       []tiktok.Stream{},
		CookieProfile: &cp,
		Tags:          []string{},
	}
	s.accounts[key] = acc
	s.order = append(s.order, key)
	if _, ok := s.stats[key]; !ok {
		s.stats[key] = map[string]any{"samples": [][]int64{}, "sessions": int64(0), "seconds": 0.0}
	}
	pub := s.publicAccountLocked(acc, true)
	s.mu.Unlock()
	s.Save()
	s.Log("info", fmt.Sprintf("Added @%s to the watchlist.", name))
	s.broadcastAccounts()
	return pub, true
}

// AddAccount mirrors add_account (public account only).
func (s *State) AddAccount(input string) map[string]any {
	pub, _ := s.insertAccount(input)
	return pub
}

// normalizeAccountKeys sanitizes and de-duplicates account names while
// preserving request order (lowercased, matching State.accounts keys).
func normalizeAccountKeys(names []string) []string {
	seen := map[string]bool{}
	keys := make([]string, 0, len(names))
	for _, raw := range names {
		clean := SanitizeUsername(raw)
		if clean == "" {
			continue
		}
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	return keys
}

func moveKey[V any](m map[string]V, from, to string) {
	if v, ok := m[from]; ok {
		m[to] = v
		delete(m, from)
	}
}

// renameAccountLocked follows a creator who changed their TikTok username and
// returns the key the account is stored under. A running job or another
// tracked account with that name keeps the old one. Caller holds s.mu.
func (s *State) renameAccountLocked(key string, acc *Account, name string) string {
	newKey := strings.ToLower(name)
	if newKey == key {
		acc.Username = name
		return key
	}
	job := s.jobs[key]
	if _, taken := s.accounts[newKey]; taken || (job != nil && job.IsRunning()) {
		return key
	}
	acc.Username = name
	moveKey(s.accounts, key, newKey)
	moveKey(s.stats, key, newKey)
	moveKey(s.jobs, key, newKey)
	moveKey(s.jobProgress, key, newKey)
	moveKey(s.manualStop, key, newKey)
	moveKey(s.resumePending, key, newKey)
	moveKey(s.offlineSince, key, newKey)
	moveKey(s.deadStreak, key, newKey)
	moveKey(s.deadRetryAt, key, newKey)
	moveKey(s.nextCheck, key, newKey)
	moveKey(s.checkBackoff, key, newKey)
	moveKey(s.lastJobEnd, key, newKey)
	for i, k := range s.order {
		if k == key {
			s.order[i] = newKey
		}
	}
	return newKey
}

func (s *State) RemoveAccount(name string) {
	s.RemoveAccounts([]string{name})
}

// RemoveAccounts removes several tracked accounts under one lock, one save
// and one broadcast. Running recordings for the removed accounts are asked to
// stop; saved recordings on disk are untouched. It returns the removed keys
// in request order.
func (s *State) RemoveAccounts(names []string) []string {
	keys := normalizeAccountKeys(names)
	if len(keys) == 0 {
		return []string{}
	}
	removed := []string{}
	removeSet := map[string]bool{}
	var jobs []*recorder.Job
	s.mu.Lock()
	for _, key := range keys {
		if _, ok := s.accounts[key]; !ok {
			continue
		}
		removeSet[key] = true
		removed = append(removed, key)
		if existing, ok := s.jobs[key]; ok && existing != nil {
			jobs = append(jobs, existing)
		}
		delete(s.accounts, key)
		delete(s.stats, key)
		delete(s.jobs, key)
		delete(s.manualStop, key)
		delete(s.resumePending, key)
		delete(s.offlineSince, key)
		delete(s.deadStreak, key)
		delete(s.deadRetryAt, key)
		delete(s.nextCheck, key)
		delete(s.checkBackoff, key)
		delete(s.lastJobEnd, key)
		delete(s.starting, key)
	}
	if len(removed) > 0 {
		next := make([]string, 0, len(s.order))
		for _, k := range s.order {
			if !removeSet[k] {
				next = append(next, k)
			}
		}
		s.order = next
	}
	s.mu.Unlock()
	if len(removed) == 0 {
		return []string{}
	}
	for _, job := range jobs {
		if job.IsRunning() {
			job.RequestStop()
		}
	}
	s.Save()
	s.broadcastAccounts()
	return removed
}

// SetAutoRecordMany toggles auto-record for several accounts with one save and
// one broadcast. Returns the updated account keys in request order.
func (s *State) SetAutoRecordMany(names []string, value bool) []string {
	keys := normalizeAccountKeys(names)
	if len(keys) == 0 {
		return []string{}
	}
	updated := []string{}
	nextCap := float64(time.Now().Unix()) + 60
	s.mu.Lock()
	for _, key := range keys {
		a, ok := s.accounts[key]
		if !ok {
			continue
		}
		a.AutoRecord = value
		if value {
			// Don't let an earlier offline backoff delay the 60 s cadence.
			if _, has := s.nextCheck[key]; has && s.nextCheck[key] > nextCap {
				s.nextCheck[key] = nextCap
			}
		}
		updated = append(updated, key)
	}
	s.mu.Unlock()
	if len(updated) == 0 {
		return []string{}
	}
	s.Save()
	s.broadcastAccounts()
	return updated
}

func (s *State) SetAutoRecord(name string, value bool) {
	key := strings.ToLower(name)
	s.mu.Lock()
	if a, ok := s.accounts[key]; ok {
		a.AutoRecord = value
		if value {
			// Don't let an earlier offline backoff delay the 60 s cadence.
			if _, has := s.nextCheck[key]; has {
				cap := float64(time.Now().Unix()) + 60
				if s.nextCheck[key] > cap {
					s.nextCheck[key] = cap
				}
			}
		}
	}
	s.mu.Unlock()
	s.Save()
	s.broadcastAccounts()
}

// UpdateAccount mirrors update_account (tags/notes/priority/cookie_profile).
func (s *State) UpdateAccount(name string, data map[string]any) map[string]any {
	key := strings.ToLower(name)
	s.mu.Lock()
	a, ok := s.accounts[key]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	if v, present := data["tags"]; present {
		a.Tags = normalizeTags(v)
	}
	if v, ok := data["save_chat"].(bool); ok {
		a.SaveChat = v
	}
	if v, present := data["notes"]; present {
		a.Notes = truncateRunes(strValue(v), 2000)
	}
	if v, present := data["priority"]; present {
		a.Priority = clampInt(toIntLoose(v, 0), 0, 100)
	}
	if v, present := data["cookie_profile"]; present {
		cp := maxInt64(0, toIntLoose(v, 0))
		a.CookieProfile = &cp
	}
	pub := s.publicAccountLocked(a, true)
	s.mu.Unlock()
	s.Save()
	s.broadcastAccounts()
	return pub
}

func (s *State) Reorder(order []string) {
	s.mu.Lock()
	keys := make([]string, 0, len(order))
	for _, n := range order {
		keys = append(keys, strings.ToLower(n))
	}
	next := []string{}
	seen := map[string]bool{}
	for _, k := range keys {
		if _, ok := s.accounts[k]; ok && !seen[k] {
			next = append(next, k)
			seen[k] = true
		}
	}
	for _, k := range s.order {
		if _, ok := s.accounts[k]; ok && !seen[k] {
			next = append(next, k)
			seen[k] = true
		}
	}
	for k := range s.accounts {
		if !seen[k] {
			next = append(next, k)
			seen[k] = true
		}
	}
	s.order = next
	s.mu.Unlock()
	s.Save()
	s.broadcastAccounts()
}

// ProviderFor returns the platform provider for an account (defaults to tiktok).
func (s *State) ProviderFor(acc *Account) platform.Provider {
	if acc != nil && acc.Platform != "" {
		if p := platform.Get(acc.Platform); p != nil {
			return p
		}
	}
	return platform.Get("tiktok")
}

func (s *State) AccountCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.accounts)
}

func (s *State) LiveAccountCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, a := range s.accounts {
		if a.Live {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// Stats / storage / telemetry / discord public payloads
// ---------------------------------------------------------------------------

// StatsPublic mirrors stats_public.
func (s *State) StatsPublic() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	per := map[string]any{}
	totalSeconds := 0.0
	var totalSessions int64
	globalPeak := int64(0)
	for key, st := range s.stats {
		acc, ok := s.accounts[key]
		if !ok {
			continue
		}
		seconds := safeNonnegativeFloat(st["seconds"])
		sessions := safeNonnegativeInt(st["sessions"])
		totalSeconds += seconds
		totalSessions += sessions
		samples := safeSessionSamples(st["samples"])
		if len(samples) > 240 {
			samples = samples[len(samples)-240:]
		}
		var peak int64
		viewers := make([]int64, 0, len(samples))
		for _, smp := range samples {
			viewers = append(viewers, smp[1])
			if smp[1] > peak {
				peak = smp[1]
			}
		}
		if peak > globalPeak {
			globalPeak = peak
		}
		samplesAny := make([]any, len(samples))
		for i, smp := range samples {
			samplesAny[i] = []int64{smp[0], smp[1]}
		}
		var last int64
		if len(viewers) > 0 {
			last = viewers[len(viewers)-1]
		}
		per[acc.Username] = map[string]any{
			"samples":      samplesAny,
			"seconds":      round1(seconds),
			"sessions":     sessions,
			"peak_viewers": peak,
			"last_viewers": last,
			"sample_count": len(viewers),
		}
	}
	sessionsLog := []map[string]any{}
	src := s.sessionsLog
	if len(src) > 100 {
		src = src[len(src)-100:]
	}
	for i := len(src) - 1; i >= 0; i-- {
		sessionsLog = append(sessionsLog, src[i])
	}
	return map[string]any{
		"total_seconds":  round1(totalSeconds),
		"total_sessions": totalSessions,
		"peak_viewers":   globalPeak,
		"per_account":    per,
		"sessions_log":   sessionsLog,
	}
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

// StorageStatus mirrors storage_status (no .bak recovery state in Phase 1).
func (s *State) StorageStatus() map[string]any {
	var loadErr any
	if s.loadFailed && s.lastLoadError != "" {
		loadErr = s.lastLoadError
	}
	return map[string]any{
		"load_error":            loadErr,
		"recovered_from_backup": false,
		"accounts_on_disk":      s.store.HasSavedAccounts(),
	}
}

// DefaultTelemetryEndpoint mirrors telemetry.DEFAULT_ENDPOINT.
const DefaultTelemetryEndpoint = "https://telemetry.ianlab.net.eu.org"

func (s *State) effectiveDiscordClientID() string {
	if v := strings.TrimSpace(s.SettingString("discord_client_id")); v != "" {
		return v
	}
	return sharedDiscordClientID
}

// DiscordPublic is implemented in state_discord.go (client passthrough).

// CookieGateNeeded mirrors cookie_gate_needed.
func (s *State) CookieGateNeeded() bool {
	if s.SettingBool("cookie_gate_ack", false) {
		return false
	}
	if len(ReadCookieProfiles(s.cookiesPath)) == 0 {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.accounts {
		if a.CookieProfile == nil {
			return true
		}
	}
	return false
}

func (s *State) AckCookieGate() {
	s.mu.Lock()
	s.Settings["cookie_gate_ack"] = true
	s.mu.Unlock()
	s.Save()
}

// OutputFolder resolves the configured output_dir (mirror output_folder()).
// MUST NOT be called with s.mu held (snapshots settings internally).
func (s *State) OutputFolder() string {
	return outputFolderFrom(s.SettingsSnapshot())
}

func outputFolderFrom(settings map[string]any) string {
	raw := strings.TrimSpace(settingStr(settings, "output_dir", ""))
	if raw == "" {
		raw = DefaultSettings()["output_dir"].(string)
	}
	return expandUserAbs(raw)
}

func expandUserAbs(value string) string {
	v := strings.TrimSpace(value)
	if v == "~" || strings.HasPrefix(v, "~/") || strings.HasPrefix(v, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			if v == "~" {
				v = home
			} else {
				v = filepath.Join(home, v[2:])
			}
		}
	}
	abs, err := filepath.Abs(v)
	if err != nil {
		return v
	}
	return abs
}

// HealthPublic mirrors health_public. Encoder auto-detection probing is
// deferred to the ffmpeg phase; Phase 1 reports the configured choice.
func (s *State) HealthPublic() map[string]any {
	folder := s.OutputFolder()
	free, total := paths.DiskUsageForNewPath(folder)
	choice := s.SettingString("encoder")
	if choice == "" {
		choice = "auto"
	}
	ffmpeg := resolveFFmpeg(s.SettingString("ffmpeg_path"))
	return map[string]any{
		"free_bytes":       free,
		"total_bytes":      total,
		"free_gb":          math.Round(float64(free)/float64(1024*1024*1024)*100) / 100,
		"ffmpeg_available": ffmpegAvailable(ffmpeg),
		"encoder":          choice,
		"recording_jobs":   s.runningJobCount(),
		"accounts":         s.AccountCount(),
		"live_accounts":    s.LiveAccountCount(),
		"output_dir":       folder,
	}
}

// ClearLogs mirrors POST /api/logs/clear.
func (s *State) ClearLogs() {
	s.mu.Lock()
	s.logs = nil
	s.mu.Unlock()
}

// CookieProfilesPublic mirrors cookie_profiles_public (no cookie values,
// no cookie names — counts only).
func (s *State) CookieProfilesPublic() []map[string]any {
	s.mu.Lock()
	assigned := map[int64][]string{}
	for _, key := range s.order {
		a := s.accounts[key]
		if a != nil && a.CookieProfile != nil {
			assigned[*a.CookieProfile] = append(assigned[*a.CookieProfile], a.Username)
		}
	}
	s.mu.Unlock()
	out := []map[string]any{}
	for _, p := range ReadCookieProfiles(s.cookiesPath) {
		hasSession := p.Cookies["sessionid"] != nil || p.Cookies["sessionid_ss"] != nil
		if v, ok := p.Cookies["sessionid"].(string); ok && v == "" {
			hasSession = p.Cookies["sessionid_ss"] != nil
		}
		accts := assigned[int64(p.Index)]
		if accts == nil {
			accts = []string{}
		}
		out = append(out, map[string]any{
			"index":       p.Index,
			"name":        p.Name,
			"source":      filepath.Base(p.Source),
			"has_session": hasSession,
			"key_count":   len(p.Cookies),
			"accounts":    accts,
		})
	}
	return out
}

// CookieProfileCount exposes the profile count for handlers/tests.
func (s *State) CookieProfileCount() int {
	return len(ReadCookieProfiles(s.cookiesPath))
}
