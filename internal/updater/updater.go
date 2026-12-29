// Package updater is the Go counterpart of src/gui/webapp/updater.py:
// a lightweight release notifier. In development builds it only checks
// GitHub releases (Python parity); in packaged builds the app wires the
// MyGo signed updater through the Signed* hooks and Install() applies
// signed delta updates.
package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	Repo                     = "fervids/TikTokLiveRecorderStudio"
	APIURL                   = "https://api.github.com/repos/" + Repo + "/releases/latest"
	ReleasesURL              = "https://github.com/" + Repo + "/releases"
	checkCooldownS           = 60
	DefaultAutoCheckInterval = 15 * time.Minute
	DefaultAutoApplyDelay    = 10 * time.Second
)

var versionRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)

func ParseVersion(value string) (major, minor, patch int, ok bool) {
	m := versionRe.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return 0, 0, 0, false
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	patch, _ = strconv.Atoi(m[3])
	return major, minor, patch, true
}

func IsNewerVersion(candidate, current string) bool {
	cMaj, cMin, cPat, cok := ParseVersion(candidate)
	oMaj, oMin, oPat, ook := ParseVersion(current)
	if !cok || !ook {
		return false
	}
	if cMaj != oMaj {
		return cMaj > oMaj
	}
	if cMin != oMin {
		return cMin > oMin
	}
	return cPat > oPat
}

type statusFields struct {
	State         string
	Version       string
	Available     bool
	Latest        string
	Tag           string
	Notes         string
	URL           string
	PublishedAt   string
	Error         string
	UpgradeType   string
	Channel       string
	Ready         bool
	StagedVersion string
	NotesVersion  string
}

func (s statusFields) toMap() map[string]any {
	return map[string]any{
		"state":          s.State,
		"version":        s.Version,
		"available":      s.Available,
		"latest":         s.Latest,
		"tag":            s.Tag,
		"notes":          s.Notes,
		"url":            s.URL,
		"published_at":   s.PublishedAt,
		"error":          s.Error,
		"upgrade_type":   s.UpgradeType,
		"channel":        s.Channel,
		"ready":          s.Ready,
		"staged_version": s.StagedVersion,
		"notes_version":  s.NotesVersion,
	}
}

// SignedUpdate is what a signed check found.
type SignedUpdate struct {
	Version string
	Notes   string
	Date    time.Time
}

// ErrInstallUnavailable means this build cannot apply signed updates
// (development build, or updates not configured at packaging time).
var ErrInstallUnavailable = errors.New("signed updates are not available in this build")

// Manager mirrors UpdateManager.
type Manager struct {
	mu            sync.Mutex
	status        statusFields
	lastCheck     time.Time
	version       string // current app version reported in status
	channel       string
	installing    bool
	stagedVersion string
	notes         string
	notesVersion  string

	autoMu            sync.Mutex
	autoCheckEnabled  bool
	autoCheckInterval time.Duration
	autoStop          chan struct{}
	autoRunning       bool

	// Hooks (set by the app; nil-safe).
	OnBroadcast        func(kind string, payload map[string]any)
	OnSaveLastCheck    func(isoTimestamp string)
	OnSaveUpdateField  func(key, value string)
	OnActiveRecordings func() []string
	OnInstalled        func() // app relaunches after a successful install
	// OnWindowHidden reports whether the main window exists and is hidden.
	// OnSilentRelaunch quits and relaunches into the staged update without
	// showing anything. Both are nil in headless builds, disabling auto-apply.
	OnWindowHidden   func() bool
	OnSilentRelaunch func(version string)

	// Signed updater hooks (wired to mygo.Updater by main; nil in
	// development builds and tests, where Enabled reports false).
	SignedEnabled func() bool
	SignedCheck   func(ctx context.Context) (*SignedUpdate, error)
	SignedInstall func(ctx context.Context, progress func(downloaded, total int64)) error

	// ReleaseNotes loads notes bundled with this build for a given version.
	ReleaseNotes func(version string) string

	// Silent auto-apply state (hidden + idle after a fresh stage this session).
	applyMu         sync.Mutex
	autoApplyVer    string
	autoApplyActive bool
	autoApplySeq    int
	autoApplyDelay  time.Duration // 0 uses DefaultAutoApplyDelay; tests override

	// apiURL is overridable in tests.
	apiURL string
	client *http.Client
}

func NewManager(version string) *Manager {
	return &Manager{
		version:           version,
		channel:           "stable",
		autoCheckEnabled:  true,
		autoCheckInterval: DefaultAutoCheckInterval,
		status: statusFields{
			State:   "idle",
			Version: version,
			URL:     ReleasesURL,
			Channel: "stable",
		},
		apiURL: APIURL,
		client: &http.Client{},
	}
}

// RestoreMeta hydrates staging and release-note metadata from saved state
// after a restart that did not switch versions yet.
func (m *Manager) RestoreMeta(stagedVersion, notes, notesVersion string) {
	m.mu.Lock()
	m.stagedVersion = strings.TrimPrefix(strings.TrimSpace(stagedVersion), "v")
	m.notes = notes
	m.notesVersion = strings.TrimPrefix(strings.TrimSpace(notesVersion), "v")
	m.status.StagedVersion = m.stagedVersion
	latest := strings.TrimPrefix(strings.TrimSpace(m.status.Latest), "v")
	if m.stagedVersion != "" && latest == m.stagedVersion && m.status.Available {
		m.status.Ready = true
	}
	m.mu.Unlock()
}

func (m *Manager) Channel() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.channel == "" {
		return "stable"
	}
	return m.channel
}

func (m *Manager) SetChannel(channel string) {
	channel = strings.TrimSpace(strings.ToLower(channel))
	if channel != "stable" && channel != "beta" {
		channel = "stable"
	}
	m.mu.Lock()
	m.channel = channel
	m.status.Channel = channel
	m.mu.Unlock()
}

func (m *Manager) Status() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

// snapshotLocked adds live derived fields (auto-check, staging, recordings)
// to the status map. Caller must hold m.mu.
func (m *Manager) snapshotLocked() map[string]any {
	out := m.status.toMap()
	out["version"] = m.version
	out["auto_check"] = m.autoCheckEnabled
	out["check_interval"] = int(m.autoCheckInterval / time.Second)
	signed := m.signedEnabledLocked()
	out["signed"] = signed
	names := []string{}
	if m.OnActiveRecordings != nil {
		if active := m.OnActiveRecordings(); len(active) > 0 {
			names = active
		}
	}
	out["recording_names"] = names
	out["can_stage"] = signed && m.signedInstallEnabledLocked() && m.status.Available &&
		!m.status.Ready && m.stagedVersion != m.status.Latest && len(names) == 0
	return out
}

func (m *Manager) set(changes map[string]any) map[string]any {
	m.mu.Lock()
	applyStatusChanges(&m.status, changes)
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.broadcast("update_status", map[string]any{"update": snap})
	return snap
}

func applyStatusChanges(s *statusFields, changes map[string]any) {
	for k, v := range changes {
		switch k {
		case "state":
			if str, ok := v.(string); ok {
				s.State = str
			}
		case "version":
			if str, ok := v.(string); ok {
				s.Version = str
			}
		case "available":
			if b, ok := v.(bool); ok {
				s.Available = b
			}
		case "latest":
			if str, ok := v.(string); ok {
				s.Latest = str
			}
		case "tag":
			if str, ok := v.(string); ok {
				s.Tag = str
			}
		case "notes":
			if str, ok := v.(string); ok {
				s.Notes = str
			}
		case "url":
			if str, ok := v.(string); ok {
				s.URL = str
			}
		case "published_at":
			if str, ok := v.(string); ok {
				s.PublishedAt = str
			}
		case "error":
			if str, ok := v.(string); ok {
				s.Error = str
			}
		case "upgrade_type":
			if str, ok := v.(string); ok {
				s.UpgradeType = str
			}
		case "channel":
			if str, ok := v.(string); ok {
				s.Channel = str
			}
		case "ready":
			if b, ok := v.(bool); ok {
				s.Ready = b
			}
		case "staged_version":
			if str, ok := v.(string); ok {
				s.StagedVersion = str
			}
		case "notes_version":
			if str, ok := v.(string); ok {
				s.NotesVersion = str
			}
		}
	}
}

func (m *Manager) broadcast(kind string, payload map[string]any) {
	if m.OnBroadcast != nil {
		m.OnBroadcast(kind, payload)
	}
}

func (m *Manager) saveField(key, value string) {
	switch key {
	case "update_last_check":
		if m.OnSaveLastCheck != nil {
			m.OnSaveLastCheck(value)
			return
		}
	}
	if m.OnSaveUpdateField != nil {
		m.OnSaveUpdateField(key, value)
	}
}

func (m *Manager) saveLastCheck() {
	m.saveField("update_last_check", time.Now().UTC().Format("2006-01-02T15:04:05.999999+00:00"))
}

func (m *Manager) saveNotes(version, notes string) {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	m.mu.Lock()
	m.notes = notes
	m.notesVersion = version
	m.mu.Unlock()
	if version == "" {
		return
	}
	m.saveField("update_notes_version", version)
	if notes != "" {
		m.saveField("update_notes", notes)
	} else {
		m.saveField("update_notes", "")
	}
}

// NotesFor returns saved release notes for version, falling back to notes
// bundled with the build. Empty means no notes are available locally.
func (m *Manager) NotesFor(version string) string {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	m.mu.Lock()
	notes, nv := m.notes, m.notesVersion
	m.mu.Unlock()
	if version != "" && version == nv && notes != "" {
		return notes
	}
	if m.ReleaseNotes != nil {
		return m.ReleaseNotes(version)
	}
	return ""
}

func (m *Manager) signedEnabledLocked() bool {
	return m.SignedEnabled != nil && m.SignedCheck != nil && m.SignedEnabled()
}

func (m *Manager) signedInstallEnabledLocked() bool {
	return m.SignedEnabled != nil && m.SignedInstall != nil && m.SignedEnabled()
}

func (m *Manager) activeRecordings() []string {
	if m.OnActiveRecordings == nil {
		return nil
	}
	return m.OnActiveRecordings()
}

// AutoCheckEnabled reports whether the in-app background check is on.
func (m *Manager) AutoCheckEnabled() bool {
	m.autoMu.Lock()
	defer m.autoMu.Unlock()
	return m.autoCheckEnabled
}

// SetAutoCheckEnabled turns periodic background checks on or off at runtime.
func (m *Manager) SetAutoCheckEnabled(on bool) {
	m.autoMu.Lock()
	was := m.autoCheckEnabled
	m.autoCheckEnabled = on
	m.autoMu.Unlock()
	m.set(map[string]any{})
	if on {
		m.StartAutoCheck()
		if !was {
			// Respond promptly when the user turns automatic checks back on.
			m.StartCheck(m.version, false)
		}
	}
}

// StartAutoCheck runs a periodic check while the app is open, so a new
// release is noticed without restarting the app. It is safe to call twice.
func (m *Manager) StartAutoCheck() {
	m.autoMu.Lock()
	if m.autoRunning {
		m.autoMu.Unlock()
		return
	}
	stop := make(chan struct{})
	m.autoStop = stop
	m.autoRunning = true
	interval := m.autoCheckInterval
	m.autoMu.Unlock()

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if !m.AutoCheckEnabled() {
					continue
				}
				m.StartCheck(m.version, true)
			}
		}
	}()
}

// StopAutoCheck ends the periodic loop (used by tests).
func (m *Manager) StopAutoCheck() {
	m.autoMu.Lock()
	stop := m.autoStop
	m.autoStop = nil
	m.autoRunning = false
	m.autoMu.Unlock()
	if stop != nil {
		close(stop)
	}
}

// Check mirrors check() synchronously.
func (m *Manager) Check(current string, force bool) map[string]any {
	if current == "" {
		current = m.version
	}
	now := time.Now()
	m.mu.Lock()
	if !force && now.Sub(m.lastCheck) < checkCooldownS*time.Second {
		m.mu.Unlock()
		return m.Status()
	}
	if m.status.State == "checking" || m.installing {
		m.mu.Unlock()
		return m.Status()
	}
	m.lastCheck = now
	staged := m.stagedVersion
	m.mu.Unlock()

	m.set(map[string]any{"state": "checking", "error": "", "version": current, "channel": m.Channel()})
	if snap, handled := m.signedCheck(current); handled {
		return snap
	}
	data, err := m.fetchLatestForChannel()
	if err != nil {
		return m.set(map[string]any{
			"state":     "error",
			"available": false,
			"error":     "Could not check for updates. Try again later.",
		})
	}
	tag := strings.TrimSpace(fmt.Sprint(data["tag_name"]))
	sv, ok := ParseSemVer(tag)
	if !ok {
		return m.set(map[string]any{
			"state":     "error",
			"available": false,
			"error":     "Could not check for updates. Try again later.",
		})
	}
	latest := sv.String()
	notes := ""
	if v, ok := data["body"].(string); ok {
		notes = truncateRunes(v, 6000)
	}
	urlStr := ReleasesURL
	if v, ok := data["html_url"].(string); ok && v != "" {
		urlStr = v
	}
	pubAt := ""
	if v, ok := data["published_at"].(string); ok {
		pubAt = v
	}
	base := map[string]any{
		"tag":          tag,
		"latest":       latest,
		"notes":        notes,
		"url":          urlStr,
		"published_at": pubAt,
		"version":      current,
		"upgrade_type": UpgradeType(tag, current),
		"channel":      m.Channel(),
	}
	m.saveLastCheck()
	if IsNewerSemVer(tag, current) {
		m.saveNotes(latest, notes)
		ready := staged == latest
		state := "available"
		if ready {
			state = "ready"
		}
		changes := withBase(base, map[string]any{
			"state": state, "available": true, "ready": ready,
			"error": "", "notes_version": latest, "staged_version": staged,
		})
		m.set(changes)
		m.broadcast("update_available", map[string]any{"update": m.Status()})
		m.maybeAutoStage()
	} else {
		m.set(withBase(base, map[string]any{"state": "up_to_date", "available": false, "error": ""}))
	}
	return m.Status()
}

func withBase(base, extra map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(extra))
	for k, v := range extra {
		out[k] = v
	}
	for k, v := range base {
		out[k] = v
	}
	return out
}

// fetchLatestForChannel selects the appropriate release for the configured
// channel. Stable uses GitHub's "latest" endpoint (non-prereleases only);
// beta scans the recent releases list and picks the highest SemVer, including
// pre-releases.
func (m *Manager) fetchLatestForChannel() (map[string]any, error) {
	if m.Channel() != "beta" {
		return m.fetchLatest()
	}
	releases, err := m.fetchReleases()
	if err != nil {
		return nil, err
	}
	var best map[string]any
	var bestV SemVer
	have := false
	for _, r := range releases {
		tag := strings.TrimSpace(fmt.Sprint(r["tag_name"]))
		sv, ok := ParseSemVer(tag)
		if !ok {
			continue
		}
		if !have || sv.Compare(bestV) > 0 {
			best = r
			bestV = sv
			have = true
		}
	}
	if !have {
		return nil, fmt.Errorf("no usable release found")
	}
	return best, nil
}

func (m *Manager) fetchReleases() ([]map[string]any, error) {
	url := strings.TrimSuffix(m.apiURL, "/latest") + "/releases?per_page=30"
	ctx, cancel := context.WithTimeout(context.Background(), 17*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "TikTokLiveRecorder-Studio")
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("http status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var data []map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	return data, nil
}

func (m *Manager) fetchLatest() (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 17*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "TikTokLiveRecorder-Studio")
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("http status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	if data == nil {
		return nil, fmt.Errorf("unexpected release response")
	}
	return data, nil
}

// StartCheck mirrors start_check (async; returns current status immediately).
func (m *Manager) StartCheck(current string, force bool) map[string]any {
	m.mu.Lock()
	checking := m.status.State == "checking" || m.installing
	m.mu.Unlock()
	if checking {
		return m.Status()
	}
	go m.Check(current, force)
	return m.Status()
}

// signedCheck runs the wired signed updater when this build supports it.
// handled=false means "fall back to the GitHub release check" (development
// builds), preserving the Python-parity status shape exactly there.
func (m *Manager) signedCheck(current string) (map[string]any, bool) {
	if m.SignedCheck == nil || m.SignedEnabled == nil || !m.SignedEnabled() {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	info, err := m.SignedCheck(ctx)
	if err != nil {
		return m.set(map[string]any{
			"state":     "error",
			"available": false,
			"error":     "Could not check for updates. Try again later.",
		}), true
	}
	m.saveLastCheck()
	if info == nil {
		return m.set(map[string]any{
			"state": "up_to_date", "available": false, "error": "",
			"latest": current, "tag": "v" + current, "version": current,
		}), true
	}
	latest := strings.TrimPrefix(strings.TrimSpace(info.Version), "v")
	pubAt := ""
	if !info.Date.IsZero() {
		pubAt = info.Date.UTC().Format("2006-01-02T15:04:05Z")
	}
	notes := truncateRunes(info.Notes, 6000)
	m.saveNotes(latest, notes)
	m.mu.Lock()
	staged := m.stagedVersion
	m.mu.Unlock()
	ready := staged == latest
	state := "available"
	if ready {
		state = "ready"
	}
	m.set(map[string]any{
		"state": state, "available": true, "ready": ready, "error": "",
		"latest": latest, "tag": "v" + latest, "version": current,
		"notes": notes, "notes_version": latest, "staged_version": staged,
		"url": ReleasesURL, "published_at": pubAt,
		"upgrade_type": UpgradeType("v"+latest, current),
	})
	m.broadcast("update_available", map[string]any{"update": m.Status()})
	m.maybeAutoStage()
	return m.Status(), true
}

// maybeAutoStage downloads the signed update in the background when the app
// is idle, so the user only has to restart to apply it. It never relaunches
// or interrupts a recording; the UI can ask again once recordings finish.
func (m *Manager) maybeAutoStage() {
	if !m.AutoCheckEnabled() {
		return
	}
	status := m.Status()
	if status["can_stage"] != true || len(m.activeRecordings()) > 0 {
		return
	}
	go func() { _ = m.Stage(context.Background()) }()
}

// autoApplySupported reports whether silent auto-apply has its desktop hooks
// and automatic checks enabled. Visibility and recordings are checked separately.
func (m *Manager) autoApplySupported() bool {
	return m.AutoCheckEnabled() && m.OnWindowHidden != nil && m.OnSilentRelaunch != nil
}

// autoApplyContextOK reports whether silent auto-apply is allowed by settings,
// desktop hooks and window visibility. Active recordings are checked separately.
func (m *Manager) autoApplyContextOK() bool {
	return m.autoApplySupported() && m.OnWindowHidden()
}

// AutoApplyAllowed reports whether a silent auto-relaunch may proceed right
// now: an update was freshly staged in this session, automatic checks are on,
// the main window is hidden, and no recording is active.
func (m *Manager) AutoApplyAllowed() bool {
	m.applyMu.Lock()
	armed := m.autoApplyVer != ""
	m.applyMu.Unlock()
	return armed && m.autoApplyContextOK() && len(m.activeRecordings()) == 0
}

// startAutoApply arms a silent relaunch after a fresh in-process stage. A
// visible window only delays it until it is hidden and idle.
func (m *Manager) startAutoApply(version string) {
	if version == "" {
		return
	}
	if !m.autoApplySupported() {
		m.cancelAutoApply()
		return
	}
	m.applyMu.Lock()
	if m.autoApplyVer == version {
		m.applyMu.Unlock()
		return
	}
	m.autoApplyVer = version
	m.autoApplyActive = true
	m.autoApplySeq++
	seq := m.autoApplySeq
	delay := m.autoApplyDelay
	if delay <= 0 {
		delay = DefaultAutoApplyDelay
	}
	m.applyMu.Unlock()
	go m.autoApplyLoop(version, seq, delay)
}

// RetryAutoApply re-arms the scheduler after an auto relaunch was cancelled
// because a recording had just started or the window was reopened.
func (m *Manager) RetryAutoApply() {
	if !m.autoApplySupported() {
		m.cancelAutoApply()
		return
	}
	m.applyMu.Lock()
	if m.autoApplyVer == "" || m.autoApplyActive {
		m.applyMu.Unlock()
		return
	}
	m.autoApplyActive = true
	m.autoApplySeq++
	seq := m.autoApplySeq
	version := m.autoApplyVer
	delay := m.autoApplyDelay
	if delay <= 0 {
		delay = DefaultAutoApplyDelay
	}
	m.applyMu.Unlock()
	go m.autoApplyLoop(version, seq, delay)
}

// CancelAutoApply stops an armed or pending silent auto-apply.
func (m *Manager) CancelAutoApply() {
	m.cancelAutoApply()
}

func (m *Manager) autoApplyCurrent(version string, seq int) bool {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	return m.autoApplyVer == version && m.autoApplyActive && m.autoApplySeq == seq
}

func (m *Manager) claimAutoApply(version string, seq int) bool {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	if m.autoApplyVer != version || !m.autoApplyActive || m.autoApplySeq != seq {
		return false
	}
	m.autoApplyActive = false
	return true
}

func (m *Manager) clearAutoApply(version string, seq int) {
	m.applyMu.Lock()
	if m.autoApplyVer == version && m.autoApplySeq == seq {
		m.autoApplyVer = ""
		m.autoApplyActive = false
		m.autoApplySeq++
	}
	m.applyMu.Unlock()
}

func (m *Manager) cancelAutoApply() {
	m.applyMu.Lock()
	m.autoApplyVer = ""
	m.autoApplyActive = false
	m.autoApplySeq++
	m.applyMu.Unlock()
}

// autoApplyLoop waits until the window has been hidden with no active
// recordings continuously for the idle delay, then relaunches. Visibility or
// a recording resets the idle window but keeps the update armed; disabling
// automatic checks or removing the desktop hooks cancels it permanently.
func (m *Manager) autoApplyLoop(version string, seq int, delay time.Duration) {
	poll := delay / 4
	if poll <= 0 {
		poll = time.Millisecond
	}
	if poll > time.Second {
		poll = time.Second
	}
	idleSince := time.Now()
	timer := time.NewTimer(poll)
	defer timer.Stop()
	for {
		<-timer.C
		if !m.autoApplyCurrent(version, seq) {
			return
		}
		if !m.autoApplySupported() {
			m.clearAutoApply(version, seq)
			return
		}
		if !m.OnWindowHidden() || len(m.activeRecordings()) > 0 {
			idleSince = time.Time{}
		} else if idleSince.IsZero() {
			idleSince = time.Now()
		}
		if !idleSince.IsZero() && time.Since(idleSince) >= delay {
			if !m.claimAutoApply(version, seq) {
				return
			}
			m.OnSilentRelaunch(version)
			return
		}
		timer.Reset(poll)
	}
}

// Install applies the signed update staged by the last signed check.
// It returns ErrInstallUnavailable when this build has no signed updater.
// The caller decides when to relaunch (NotifyInstalled) so the UI can first
// confirm that no recordings are in progress.
func (m *Manager) Install(ctx context.Context) error {
	return m.install(ctx, true)
}

// Stage downloads and applies the signed update without relaunching. The
// running app keeps going and the new version is picked up on the next start
// or when the user chooses Install and restart.
func (m *Manager) Stage(ctx context.Context) error {
	return m.install(ctx, false)
}

func (m *Manager) install(ctx context.Context, userInitiated bool) error {
	if userInitiated {
		m.cancelAutoApply()
	}
	m.mu.Lock()
	if m.installing {
		m.mu.Unlock()
		return errors.New("an update install is already running")
	}
	m.installing = true
	staged := m.stagedVersion
	latest := m.status.Latest
	available := m.status.Available
	signed := m.signedInstallEnabledLocked()
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.installing = false
		m.mu.Unlock()
	}()
	if !signed {
		return ErrInstallUnavailable
	}
	// A background check may already have staged this exact version while
	// the user was away, or since the last check. Skip the download.
	if staged != "" && staged == latest && available {
		if !userInitiated {
			return nil
		}
		m.set(map[string]any{"state": "installing", "error": ""})
		return nil
	}
	m.set(map[string]any{"state": "installing", "ready": false, "error": ""})
	progress := func(downloaded, total int64) {
		m.broadcast("update_progress", map[string]any{"downloaded": downloaded, "total": total})
	}
	if err := m.SignedInstall(ctx, progress); err != nil {
		if userInitiated {
			m.set(map[string]any{
				"state": "error", "available": false, "ready": false,
				"error": "Update install failed. Open the release page to update manually.",
			})
		} else {
			// Background staging is best-effort; leave the update available.
			m.set(map[string]any{"state": "available", "available": true, "ready": false, "error": ""})
		}
		return err
	}
	m.mu.Lock()
	m.stagedVersion = latest
	m.mu.Unlock()
	m.saveField("update_staged_version", latest)
	m.set(map[string]any{
		"state": "ready", "available": true, "ready": true,
		"staged_version": latest, "error": "",
	})
	m.broadcast("update_ready", map[string]any{"update": m.Status()})
	if !userInitiated {
		m.startAutoApply(latest)
	}
	return nil
}

// NotifyInstalled runs the app's post-install hook (relaunch).
func (m *Manager) NotifyInstalled() {
	m.cancelAutoApply()
	if m.OnInstalled != nil {
		m.OnInstalled()
	}
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
