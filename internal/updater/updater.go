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
	Repo           = "fervids/TikTokLiveRecorderStudio"
	APIURL         = "https://api.github.com/repos/" + Repo + "/releases/latest"
	ReleasesURL    = "https://github.com/" + Repo + "/releases"
	checkCooldownS = 60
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
	State        string
	Version      string
	Available    bool
	Latest       string
	Tag          string
	Notes        string
	URL          string
	PublishedAt  string
	Error        string
	UpgradeType  string
	Channel      string
}

func (s statusFields) toMap() map[string]any {
	return map[string]any{
		"state":         s.State,
		"version":       s.Version,
		"available":     s.Available,
		"latest":        s.Latest,
		"tag":           s.Tag,
		"notes":         s.Notes,
		"url":           s.URL,
		"published_at":  s.PublishedAt,
		"error":         s.Error,
		"upgrade_type":  s.UpgradeType,
		"channel":       s.Channel,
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
	mu         sync.Mutex
	status     statusFields
	lastCheck  time.Time
	version    string // current app version reported in status
	channel    string
	installing bool

	// Hooks (set by the app; nil-safe).
	OnBroadcast     func(kind string, payload map[string]any)
	OnSaveLastCheck func(isoTimestamp string)
	OnInstalled     func() // app relaunches after a successful install

	// Signed updater hooks (wired to mygo.Updater by main; nil in
	// development builds and tests, where Enabled reports false).
	SignedEnabled func() bool
	SignedCheck   func(ctx context.Context) (*SignedUpdate, error)
	SignedInstall func(ctx context.Context, progress func(downloaded, total int64)) error

	// apiURL is overridable in tests.
	apiURL string
	client *http.Client
}

func NewManager(version string) *Manager {
	return &Manager{
		version: version,
		channel: "stable",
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
	out := m.status.toMap()
	out["version"] = m.version
	return out
}

func (m *Manager) set(changes map[string]any) map[string]any {
	m.mu.Lock()
	applyStatusChanges(&m.status, changes)
	snap := m.status.toMap()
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
		}
	}
}

func (m *Manager) broadcast(kind string, payload map[string]any) {
	if m.OnBroadcast != nil {
		m.OnBroadcast(kind, payload)
	}
}

func (m *Manager) saveLastCheck() {
	if m.OnSaveLastCheck != nil {
		m.OnSaveLastCheck(time.Now().UTC().Format("2006-01-02T15:04:05.999999+00:00"))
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
	if m.status.State == "checking" {
		m.mu.Unlock()
		return m.Status()
	}
	m.lastCheck = now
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
		notes = truncateRunes(v, 2000)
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
		changes := withBase(base, map[string]any{"state": "available", "available": true, "error": ""})
		m.set(changes)
		m.broadcast("update_available", map[string]any{"update": m.Status()})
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
	checking := m.status.State == "checking"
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
	m.set(map[string]any{
		"state": "available", "available": true, "error": "",
		"latest": latest, "tag": "v" + latest, "version": current,
		"notes": truncateRunes(info.Notes, 2000), "url": ReleasesURL,
		"published_at": pubAt,
		"upgrade_type": UpgradeType("v"+latest, current),
	})
	m.broadcast("update_available", map[string]any{"update": m.Status()})
	return m.Status(), true
}

// Install applies the signed update staged by the last signed check.
// It returns ErrInstallUnavailable when this build has no signed updater.
func (m *Manager) Install(ctx context.Context) error {
	m.mu.Lock()
	if m.installing {
		m.mu.Unlock()
		return errors.New("an update install is already running")
	}
	m.installing = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.installing = false
		m.mu.Unlock()
	}()
	if m.SignedInstall == nil || m.SignedEnabled == nil || !m.SignedEnabled() {
		return ErrInstallUnavailable
	}
	m.set(map[string]any{"state": "installing", "error": ""})
	progress := func(downloaded, total int64) {
		m.broadcast("update_progress", map[string]any{"downloaded": downloaded, "total": total})
	}
	if err := m.SignedInstall(ctx, progress); err != nil {
		m.set(map[string]any{
			"state": "error", "available": false,
			"error": "Update install failed. Open the release page to update manually.",
		})
		return err
	}
	m.set(map[string]any{"state": "installing", "error": ""})
	return nil
}

// NotifyInstalled runs the app's post-install hook (relaunch).
func (m *Manager) NotifyInstalled() {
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
