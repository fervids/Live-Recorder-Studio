package state

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
	"github.com/fervids/Live-Recorder-Studio/internal/paths"
	"github.com/fervids/Live-Recorder-Studio/internal/platform"
	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
	"github.com/fervids/Live-Recorder-Studio/internal/telemetry"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
	"github.com/fervids/Live-Recorder-Studio/internal/webhook"
)

// ---------------------------------------------------------------------------
// Profile / pacer caches (mirror _build_profile/_build_pacer + _cached)
// ---------------------------------------------------------------------------

var fingerprintKeys = []string{"fingerprint_profile", "locale", "http2_enabled", "tls_version"}

var pacingKeys = []string{
	"min_request_gap_ms", "gap_jitter_ms", "jitter_profile", "jitter_cv",
	"jitter_min_s", "jitter_max_s", "respect_retry_after", "adaptive_enabled",
	"max_detect_delay_s", "human_window_enabled", "phase_spread", "scheduler_tick_s",
}

func settingsSignature(settings map[string]any, keys []string) string {
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%v\x00", k, settings[k])
	}
	return b.String()
}

func (s *State) buildProfile() *fingerprint.Profile {
	settings := s.SettingsSnapshot()
	sig := settingsSignature(settings, fingerprintKeys)
	s.mu.Lock()
	if s.profileCache != nil && s.profileCacheSig == sig {
		p := s.profileCache
		s.mu.Unlock()
		return p
	}
	s.mu.Unlock()
	name := settingStr(settings, "fingerprint_profile", "chrome136")
	version := name
	if strings.HasPrefix(strings.ToLower(version), "chrome") {
		version = version[6:]
	}
	if version == "" {
		version = "136"
	}
	p := fingerprint.NewProfile(
		version,
		settingStr(settings, "locale", "en-US"),
		"chrome"+version,
		settingBool(settings, "http2_enabled", true),
		settingStr(settings, "tls_version", "auto"),
		"",
	)
	s.mu.Lock()
	s.profileCache, s.profileCacheSig = p, sig
	s.mu.Unlock()
	return p
}

func (s *State) buildPacer() *pacing.Pacer {
	settings := s.SettingsSnapshot()
	sig := settingsSignature(settings, pacingKeys)
	s.mu.Lock()
	if s.pacerCache != nil && s.pacerCacheSig == sig {
		p := s.pacerCache
		s.mu.Unlock()
		return p
	}
	s.mu.Unlock()
	policy := pacing.DefaultPolicy()
	policy.MinGapMs = int(maxInt64(0, toIntLoose(settings["min_request_gap_ms"], 500)))
	policy.GapJitterMs = int(maxInt64(0, toIntLoose(settings["gap_jitter_ms"], 700)))
	policy.JitterProfile = settingStr(settings, "jitter_profile", "lognormal")
	policy.JitterCV = maxFloat(0, toFloatLoose(settings["jitter_cv"], 0.35))
	policy.JitterMinS = maxFloat(0, toFloatLoose(settings["jitter_min_s"], 3.0))
	policy.JitterMaxS = maxFloat(0, toFloatLoose(settings["jitter_max_s"], 25.0))
	policy.RespectRetryAfter = settingBool(settings, "respect_retry_after", true)
	policy.AdaptiveEnabled = settingBool(settings, "adaptive_enabled", true)
	policy.MaxDetectDelayS = mathMax(65.0, toFloatLoose(settings["max_detect_delay_s"], 120.0))
	policy.HumanWindowEnabled = settingBool(settings, "human_window_enabled", false)
	p := pacing.NewPacer(policy)
	p.SetOutcomeHook(func(kind string, status int, latencyMs float64) {
		metrics.RecordOutcome(kind, status, latencyMs, nil)
	})
	metrics.BindFactorProvider(p.AdaptiveFactor)
	s.mu.Lock()
	s.pacerCache, s.pacerCacheSig = p, sig
	s.mu.Unlock()
	return p
}

func settingStr(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok && v != "" {
		return v
	}
	if v, present := m[key]; present {
		if v == nil || v == "" {
			return def
		}
	}
	return def
}

func settingBool(m map[string]any, key string, def bool) bool {
	switch t := m[key].(type) {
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

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func mathMax(a, b float64) float64 { return maxFloat(a, b) }

// pollInterval/maxDetectDelay snapshot internally; MUST NOT be called
// with s.mu held (SettingsSnapshot locks). Locked sections use the
// *From(settings) helpers with a pre-lock snapshot.
func (s *State) pollInterval() int64 {
	return pollIntervalFrom(s.SettingsSnapshot())
}

func (s *State) requestTimeoutS() float64 {
	v := toFloatLoose(s.Setting("request_timeout_s"), 15)
	if v == 0 {
		return 15
	}
	return v
}

// cookieProfile mirrors _cookie_profile(index).
func (s *State) cookieProfile(index *int64) (cookies []httpclient.CookiePair, deviceID string) {
	profiles := ReadCookieProfiles(s.cookiesPath)
	if len(profiles) == 0 {
		return nil, ""
	}
	idx := int64(0)
	if index != nil && *index > 0 {
		idx = *index
	}
	p := profiles[int(idx%int64(len(profiles)))]
	return httpclient.CookiesFromAny(p.Cookies), p.DeviceID
}

// ---------------------------------------------------------------------------
// Pooled API clients (mirror _PacedLiveInfoFetcher pool + warming)
// ---------------------------------------------------------------------------

type pooledAPI struct {
	api      *tiktok.API
	key      string
	state    *State
	released bool
}

func (p *pooledAPI) GetRoomAndUserFromURL(ctx context.Context, url string) (string, string, error) {
	return p.api.GetRoomAndUserFromURL(ctx, url)
}
func (p *pooledAPI) GetUserFromRoomID(ctx context.Context, roomID string) (string, error) {
	return p.api.GetUserFromRoomID(ctx, roomID)
}
func (p *pooledAPI) LookupRoom(ctx context.Context, user string) (string, bool, error) {
	return p.api.LookupRoom(ctx, user)
}
func (p *pooledAPI) ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
	return p.api.ResolveStream(ctx, roomID, user)
}

// Close releases the API back to the pool (liveinfo.Fetcher defers Close).
func (p *pooledAPI) Close() {
	if p.released {
		return
	}
	p.released = true
	s := p.state
	s.apiPoolMu.Lock()
	idle := s.apiPool[p.key]
	if len(idle) < 4 {
		s.apiPool[p.key] = append(idle, p)
		s.apiPoolMu.Unlock()
		return
	}
	s.apiPoolMu.Unlock()
	p.api.Close()
}

func cookieFingerprint(cookies []httpclient.CookiePair) string {
	var b strings.Builder
	for _, c := range cookies {
		b.WriteString(c.Name)
		b.WriteString("=")
		b.WriteString(c.Value)
		b.WriteString(";")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// checkoutAPI returns a pooled/warmed API for the given identity parts.
func (s *State) checkoutAPI(cookies []httpclient.CookiePair, deviceID string) *pooledAPI {
	settings := s.SettingsSnapshot()
	profile := s.buildProfile()
	pacer := s.buildPacer()
	proxy := settingStr(settings, "proxy", "")
	timeout := s.requestTimeoutS()
	key := strings.Join([]string{
		proxy, deviceID, cookieFingerprint(cookies),
		strconv.FormatBool(settingBool(settings, "use_tikrec", true)),
		profile.Version + "|" + profile.Locale,
		settingStr(settings, "fingerprint_profile", "chrome136"),
		strconv.FormatFloat(timeout, 'g', -1, 64),
	}, "|")

	s.apiPoolMu.Lock()
	if idle := s.apiPool[key]; len(idle) > 0 {
		p := idle[len(idle)-1]
		s.apiPool[key] = idle[:len(idle)-1]
		p.released = false
		s.apiPoolMu.Unlock()
		return p
	}
	s.apiPoolMu.Unlock()

	api := tiktok.NewAPI(tiktok.Options{
		Proxy:           proxy,
		Cookies:         cookies,
		DeviceID:        deviceID,
		UseTikrec:       settingBool(settings, "use_tikrec", true),
		Profile:         profile,
		Pacer:           pacer,
		DefaultTimeoutS: timeout,
	})
	api.WarmForYou(context.Background())
	return &pooledAPI{api: api, key: key, state: s}
}

func (s *State) fetcherFor(cookies []httpclient.CookiePair, deviceID string) *liveinfo.Fetcher {
	return &liveinfo.Fetcher{NewAPI: func() liveinfo.API {
		return s.checkoutAPI(cookies, deviceID)
	}}
}

func (s *State) resolveUsernameFromURL(rawURL string) string {
	cookies, deviceID := s.cookieProfile(nil)
	fetcher := s.fetcherFor(cookies, deviceID)
	info := fetcher.Fetch(context.Background(), rawURL, "", "")
	return SanitizeUsername(info.Username)
}

// ---------------------------------------------------------------------------
// Avatar download/cache (mirror _download_avatar_bytes + store/prune)
// ---------------------------------------------------------------------------

func avatarIdentity(rawURL string) string {
	text := strings.TrimSpace(rawURL)
	if text == "" {
		return ""
	}
	if u, err := url.Parse(text); err == nil && u.Path != "" {
		return u.Path
	}
	return text
}

func (s *State) avatarPlainClient(proxy string) *httpclient.Client {
	s.avatarClMu.Lock()
	if s.avatarCl == nil {
		s.avatarCl = map[string]*httpclient.Client{}
	}
	if c, ok := s.avatarCl[proxy]; ok {
		s.avatarClMu.Unlock()
		return c
	}
	s.avatarClMu.Unlock()
	profile := fingerprint.NewProfile("136", "en-US", "chrome136", true, "auto", "")
	c := httpclient.NewClient(proxy, nil, "", profile, pacing.NewDefaultPacer(), 5, 20)
	s.avatarClMu.Lock()
	s.avatarCl[proxy] = c
	s.avatarClMu.Unlock()
	return c
}

const avatarCacheMaxBytes = 256 * 1024

func (s *State) downloadAvatarBytes(rawURL, proxy string) string {
	client := s.avatarPlainClient(proxy)
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "image/avif,image/webp,image/*,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Referer", "https://www.tiktok.com/")
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	resp, err := client.Plain().Do(req.WithContext(ctx))
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ""
	}
	head := resp.Header.Get("Content-Type")
	data, err := io.ReadAll(io.LimitReader(resp.Body, avatarCacheMaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > avatarCacheMaxBytes {
		return ""
	}
	isImage := strings.HasPrefix(strings.ToLower(head), "image/") ||
		(len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff) ||
		(len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n") ||
		(len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP") ||
		(len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"))
	if !isImage {
		return ""
	}
	return base64.StdEncoding.EncodeToString(data)
}

func (s *State) storeCachedAvatar(username, blobB64 string) {
	if username == "" || blobB64 == "" {
		return
	}
	path := s.avatarCachePath(username)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(blobB64), 0o644)
	// Prune expired (mirror _prune_avatar_cache).
	cutoff := time.Now().Add(-avatarCacheMaxAgeS * time.Second)
	if entries, err := os.ReadDir(filepath.Dir(path)); err == nil {
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".b64") {
				continue
			}
			p := filepath.Join(filepath.Dir(path), e.Name())
			if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
				_ = os.Remove(p)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Webhook notify (mirror utils/notifier.notify_async/send_webhook)
// ---------------------------------------------------------------------------

func (s *State) notificationContent(title, message string) string {
	content := s.scrubText(message)
	if title != "" {
		content = "**" + s.scrubText(title) + "**\n" + content
	}
	return content
}

func (s *State) notify(title, message, kind, enabledKey string) {
	if !s.SettingBool(enabledKey, true) {
		return
	}
	rawURL := s.SettingString("webhook_url")
	if rawURL == "" {
		return
	}
	content := s.notificationContent(title, message)
	go func() {
		target := strings.TrimSpace(rawURL)
		if !webhook.ValidForSend(target) {
			return
		}
		payload, _ := json.Marshal(map[string]string{"content": content, "username": "TikTok Live Recorder"})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		client := &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		resp, err := client.Do(req)
		if err != nil {
			return
		}
		resp.Body.Close()
	}()
}

// ---------------------------------------------------------------------------
// Check accounting helpers
// ---------------------------------------------------------------------------

// pacedDelaySnap is pacedDelay over an explicit settings snapshot + pacer.
// Safe to call while holding s.mu (no lock-taking helpers inside).
func pacedDelaySnap(settings map[string]any, pacer *pacing.Pacer, delaySec float64, autoRecord bool) float64 {
	base := delaySec
	if base < 65 {
		base = 65
	}
	kind := "api"
	if autoRecord {
		kind = "live"
	}
	var delay float64
	if pacer != nil {
		paced := pacer.NextDelay(base, kind)
		floor := toFloatLoose(settings["jitter_min_s"], 3.0)
		if paced >= base {
			delay = paced
		} else {
			extra := paced - floor
			if extra < 0 {
				extra = 0
			}
			delay = base + extra
		}
	} else {
		delay = base + randFloat01()*10
	}
	if delay < 65 {
		delay = 65
	}
	if autoRecord {
		capDelay := maxDetectDelayFrom(settings)
		if capDelay < 60 {
			capDelay = 60
		}
		if delay < 60 {
			delay = 60
		}
		if delay > capDelay {
			delay = capDelay
		}
	}
	return delay
}

func pollIntervalFrom(settings map[string]any) int64 {
	return maxInt64(65, toIntLoose(settings["poll_interval"], 90))
}

func maxDetectDelayFrom(settings map[string]any) float64 {
	return mathMax(65.0, toFloatLoose(settings["max_detect_delay_s"], 120.0))
}

func randFloat01() float64 {
	return float64(time.Now().UnixNano()&0xffffff) / float64(1<<24)
}

func (s *State) sampleLocked(key string, viewers int64, live bool) {
	st, ok := s.stats[key]
	if !ok {
		st = map[string]any{"samples": [][]int64{}, "sessions": int64(0), "seconds": 0.0}
		s.stats[key] = st
	}
	samples := safeSessionSamples(st["samples"])
	st["samples"] = samples
	st["sessions"] = safeNonnegativeInt(st["sessions"])
	st["seconds"] = safeNonnegativeFloat(st["seconds"])
	if live {
		samples = append(samples, []int64{time.Now().Unix(), viewers})
		if len(samples) > 720 {
			samples = samples[len(samples)-720:]
		}
		st["samples"] = samples
	}
}

func formatCommas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// ---------------------------------------------------------------------------
// CheckAccount (mirror check_account core path)
// ---------------------------------------------------------------------------

var errCheckTimeout = fmt.Errorf("live status check timed out")

func (s *State) waitForCheck(key string, timeoutS float64) (bool, bool) {
	// Returns (waited, timedOut).
	deadline := time.Now().Add(time.Duration(timeoutS * float64(time.Second)))
	waited := false
	for {
		s.mu.Lock()
		busy := s.checking[key]
		s.mu.Unlock()
		if !busy {
			return waited, false
		}
		waited = true
		if time.Now().After(deadline) {
			return waited, true
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// checkAccount mirrors check_account (manual/scheduler entry points).
// Returns the public account (with streams) or nil; error only for the
// wait_for_check timeout path (mirrors Python's TimeoutError raise).
func (s *State) checkAccount(name string, respectSchedule, waitForCheck bool) (map[string]any, error) {
	key := strings.ToLower(name)
	// Claim phase (mirror Python guard loop, simplified).
	for {
		s.mu.Lock()
		acc, ok := s.accounts[key]
		if !ok {
			s.mu.Unlock()
			return nil, nil
		}
		if respectSchedule {
			if nc, has := s.nextCheck[key]; has && float64(time.Now().Unix()) < nc {
				pub := s.publicAccountLocked(acc, true)
				s.mu.Unlock()
				return pub, nil
			}
		}
		if s.checking[key] {
			if waitForCheck {
				s.mu.Unlock()
				_, timedOut := s.waitForCheck(key, 30)
				if timedOut {
					return nil, errCheckTimeout
				}
				// A real check finished: reuse its snapshot.
				s.mu.Lock()
				if a2, ok2 := s.accounts[key]; ok2 {
					pub := s.publicAccountLocked(a2, true)
					s.mu.Unlock()
					return pub, nil
				}
				s.mu.Unlock()
				return nil, nil
			}
			pub := s.publicAccountLocked(acc, true)
			s.mu.Unlock()
			return pub, nil
		}
		s.checking[key] = true
		s.mu.Unlock()
		break
	}
	defer func() {
		s.mu.Lock()
		delete(s.checking, key)
		s.mu.Unlock()
	}()

	metrics.Bump("checks_full", 1)
	return s.checkAccountClaimed(key, name)
}

// classifyCookieError spots a block or captcha in platform error text. Expired
// logins come only from checkCookieSessions: a private or country-blocked LIVE
// also says "login required" while the cookies are fine.
func classifyCookieError(msg string) string {
	if msg == "" {
		return ""
	}
	low := strings.ToLower(msg)
	if strings.Contains(low, "blocked") || strings.Contains(low, "captcha") || strings.Contains(low, "rate limit") {
		return "blocked"
	}
	return ""
}

// CheckCookieHealth actively probes the cookie profile assigned to an account
// and records the verdict. It is safe to call from an HTTP handler.
// resumeWindowS is how long a dropped stream may stay offline before the
// pending auto-resume is abandoned (Phase 1c).
func (s *State) resumeWindowS() float64 {
	v := toFloatLoose(s.Setting("resume_window_seconds"), 120)
	if v < 0 {
		return 0
	}
	if v > 3600 {
		return 3600
	}
	return v
}

func (s *State) CheckCookieHealth(name string) (string, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	s.mu.Lock()
	acc := s.accounts[key]
	if acc == nil {
		s.mu.Unlock()
		return "", errors.New("account not found")
	}
	provider := s.ProviderFor(acc)
	accUsername := acc.Username
	cookieProfile := acc.CookieProfile
	platformID := acc.Platform
	s.mu.Unlock()

	cookies, deviceID := s.cookieProfile(cookieProfile)
	status, err := s.probeCookies(provider, cookies, deviceID)
	if status == "" {
		status = "unknown"
	}
	for _, c := range cookies {
		if c.Name == "sessionid" && c.Value != "" {
			s.noteCookieVerdict(c.Value, status, epochNow())
		}
	}
	s.mu.Lock()
	if current := s.accounts[key]; current != nil {
		current.CookieStatus = status
		current.CookieCheckedAt = float64(time.Now().Unix())
	}
	s.mu.Unlock()
	if platformID != "tiktok" {
		// Non-authenticated platforms always report ok.
		_ = accUsername
	}
	s.broadcastAccounts()
	return status, err
}

func (s *State) checkAccountClaimed(key, name string) (map[string]any, error) {
	s.mu.Lock()
	accRef := s.accounts[key]
	if accRef == nil {
		s.mu.Unlock()
		return nil, nil
	}
	// Snapshot fields needed outside the lock.
	accUsername := accRef.Username
	accProfile := accRef.CookieProfile
	roomID := accRef.RoomID
	roomResolvedAt := accRef.RoomResolvedAt
	manualRoom := roomID != "" && roomResolvedAt == 0
	// Without a fresh cached avatar the full room payload is still needed.
	lookupFirst := !accRef.Live && !manualRoom && accRef.avatarCached != "" &&
		float64(time.Now().Unix())-accRef.AvatarCacheAt <= avatarCacheMaxAgeS
	s.mu.Unlock()

	cookies, deviceID := s.cookieProfile(accProfile)
	if roomID != "" && !manualRoom && float64(time.Now().Unix())-roomResolvedAt > 86400 {
		roomID = ""
	}
	// Determine platform for this account (defaults to tiktok).
	platformID := "tiktok"
	s.mu.Lock()
	if accRef2 := s.accounts[key]; accRef2 != nil && accRef2.Platform != "" {
		platformID = accRef2.Platform
	}
	s.mu.Unlock()

	var info liveinfo.Info
	if s.fetchOverride != nil {
		info = s.fetchOverride(accUsername, "", roomID)
	} else if platformID != "tiktok" {
		prov := platform.Get(platformID)
		if prov == nil {
			prov = platform.Get("tiktok")
		}
		rc := platform.ResolveContext{
			Ctx:      context.Background(),
			Cookies:  cookies,
			DeviceID: deviceID,
			Proxy:    s.SettingString("proxy"),
			TimeoutS: s.requestTimeoutS(),
		}
		if resolved, err := prov.Resolve(rc, accUsername, "", roomID); err != nil {
			info = liveinfo.Info{IsUnknown: true, Error: err.Error()}
		} else {
			info = resolved
		}
	} else {
		fetcher := s.fetcherFor(cookies, deviceID)
		fetcher.LookupFirst = lookupFirst
		info = fetcher.Fetch(context.Background(), accUsername, "", roomID)
	}

	// Snapshot everything the locked apply section needs BEFORE locking:
	// Setting()/buildPacer() lock s.mu themselves and must never be called
	// with it held (Phase 2 deadlock found live on kaihsg2 check).
	settingsSnap := s.SettingsSnapshot()
	pacerSnap := s.buildPacer()
	proxyStr := settingStr(settingsSnap, "proxy", "")
	pollBase := pollIntervalFrom(settingsSnap)
	rateSaver := settingBool(settingsSnap, "rate_saver", true)
	notifyAllLive := settingBool(settingsSnap, "notify_all_live", false)
	notifyOnLive := settingBool(settingsSnap, "notify_on_live", true)
	offlineCapSetting := toFloatLoose(settingsSnap["offline_backoff_max"], 900)
	detectCap := maxDetectDelayFrom(settingsSnap)

	// Avatar gate (mirror).
	var fetchAvatarBlob string
	avatarGateHit := false
	s.mu.Lock()
	accNow := s.accounts[key]
	if accNow == nil || accNow != accRef {
		s.mu.Unlock()
		if accNow != nil {
			return s.PublicAccount(key), nil
		}
		return nil, nil
	}
	if info.AvatarURL != "" && float64(time.Now().Unix()) >= accNow.AvatarCacheRetryAt {
		s.adoptCachedAvatarLocked(accNow)
		blobMissing := accNow.avatarCached == ""
		cachedSource := accNow.AvatarCacheSource
		urlChanged := cachedSource != "" && avatarIdentity(cachedSource) != avatarIdentity(info.AvatarURL)
		cacheStale := float64(time.Now().Unix())-accNow.AvatarCacheAt > avatarCacheMaxAgeS
		avatarGateHit = blobMissing || urlChanged || cacheStale
		if avatarGateHit {
			proxy := proxyStr
			// Download outside the lock would be ideal; Python downloads
			// before taking the lock too (it holds acc ref but releases
			// STATE.lock during I/O). We mirror by unlocking around it:
			s.mu.Unlock()
			fetchAvatarBlob = s.downloadAvatarBytes(info.AvatarURL, proxy)
			s.mu.Lock()
			accNow = s.accounts[key]
			if accNow == nil || accNow != accRef {
				s.mu.Unlock()
				if accNow != nil {
					return s.PublicAccount(key), nil
				}
				return nil, nil
			}
		}
	}

	renamed := false
	wasLive := accNow.Live
	unknown := info.IsUnknown
	effectiveLive := info.IsLive || (unknown && wasLive && !info.RoomEnded)
	streams := []tiktok.Stream{}
	if info.IsLive {
		streams = info.Streams
		if streams == nil {
			streams = []tiktok.Stream{}
		}
	} else if effectiveLive && len(accNow.Streams) > 0 {
		// Transient failure: keep cached stream URLs so preview stays usable
		// until the next check resolves the stream.
		streams = accNow.Streams
	}
	accNow.Live = effectiveLive
	accNow.Viewers = info.Viewers
	if !unknown && !info.Unchanged {
		accNow.Title = info.Title
		accNow.Nickname = info.Nickname
		accNow.Avatar = info.AvatarURL
		accNow.Cover = info.CoverURL
	}
	if info.RoomID != "" {
		accNow.RoomID = info.RoomID
	}
	accNow.Streams = streams
	// How late we saw this LIVE. It was missed if an earlier check that did
	// answer came after it started. Without a recent check the app was closed or
	// the creator is new, which says nothing about detection. Local counters only.
	lateBy, missed := int64(0), false
	if info.IsLive && !wasLive && info.StartedAt > 0 && time.Now().Unix()-accNow.LastChecked < 1800 {
		lateBy = max(time.Now().Unix()-info.StartedAt, 1)
		missed = accNow.Error == "" && accNow.LastChecked > info.StartedAt
	}
	accNow.LastChecked = time.Now().Unix()
	if info.IsLive {
		accNow.Error = ""
	} else {
		accNow.Error = info.Error
	}
	// Cookie health (Phase 1a): classify auth/login failures surfaced by the
	// platform fetch so the UI can badge the account and auto-record can pause.
	switch classified := classifyCookieError(info.Error); {
	case accNow.CookieStatus == "expired":
		// Only checkCookieSessions clears this: a dead login still gets clean
		// "offline" answers.
	case classified != "":
		accNow.CookieStatus = classified
	case info.IsUnknown:
		// Network uncertainty is not a cookie verdict; keep last status.
	case info.Error != "":
		accNow.CookieStatus = "unknown"
	default:
		accNow.CookieStatus = "ok"
	}
	accNow.CookieCheckedAt = float64(time.Now().Unix())
	if fetchAvatarBlob != "" {
		accNow.avatarCached = fetchAvatarBlob
		accNow.AvatarCacheSource = info.AvatarURL
		accNow.AvatarCacheAt = float64(time.Now().Unix())
		usernameForCache := accNow.Username
		s.mu.Unlock()
		s.storeCachedAvatar(usernameForCache, fetchAvatarBlob)
		s.mu.Lock()
		accNow = s.accounts[key]
		if accNow == nil {
			s.mu.Unlock()
			return nil, nil
		}
	} else if avatarGateHit {
		accNow.AvatarCacheRetryAt = float64(time.Now().Unix()) + 3600
	}
	if resolvedName := SanitizeUsername(info.Username); resolvedName != "" && !manualRoom {
		newKey := s.renameAccountLocked(key, accNow, resolvedName)
		if renamed = newKey != key; renamed {
			key, name = newKey, newKey
		}
	}
	if info.RoomID != "" && !manualRoom {
		accNow.RoomResolvedAt = float64(time.Now().Unix())
	}
	if !info.IsLive && !unknown {
		delete(s.manualStop, key)
	}
	if !unknown {
		s.sampleLocked(key, info.Viewers, info.IsLive)
	}
	if info.IsLive {
		accNow.OfflineStreak = 0
	} else if !unknown {
		accNow.OfflineStreak++
	}
	base := float64(pollBase)
	if info.Error != "" {
		backoff := s.checkBackoff[key]
		// A rate limit is not this account's fault; the shared cooldown
		// already backs off.
		if pacerSnap.Guard().Remaining() <= 0 {
			backoff = min(backoff+1, 5)
		}
		s.checkBackoff[key] = backoff
		delay := base * float64(int64(1)<<uint(backoff))
		if delay > 900 {
			delay = 900
		}
		s.nextCheck[key] = float64(time.Now().Unix()) + pacedDelaySnap(settingsSnap, pacerSnap, delay, accNow.AutoRecord)
	} else {
		s.checkBackoff[key] = 0
		delay := base
		if rateSaver && !info.IsLive {
			streak := accNow.OfflineStreak
			mult := 1.0
			if streak >= 20 {
				mult = 8
			} else if streak >= 10 {
				mult = 4
			} else if streak >= 5 {
				mult = 2
			}
			capDelay := detectCap
			// Python: cap = max(base, offline_backoff_max setting)
			if offlineCapSetting > capDelay {
				capDelay = offlineCapSetting
			}
			if base*mult < capDelay {
				delay = base * mult
			} else {
				delay = capDelay
			}
			if base > capDelay {
				delay = base
			}
		}
		s.nextCheck[key] = float64(time.Now().Unix()) + pacedDelaySnap(settingsSnap, pacerSnap, delay, accNow.AutoRecord)
	}
	becameLive := info.IsLive && !wasLive && (notifyAllLive || notifyOnLive)
	pubNoStreams := s.publicAccountLocked(accNow, false)
	pubWithStreams := s.publicAccountLocked(accNow, true)
	s.mu.Unlock()

	stateWord := "offline"
	logLevel := "info"
	if info.IsLive {
		stateWord = "LIVE"
		logLevel = "success"
	} else if unknown {
		stateWord = "unknown"
		logLevel = "error"
	}
	msg := "@" + accUsername + " is " + stateWord
	if info.IsLive {
		msg += " · " + formatCommas(info.Viewers) + " watching"
	}
	// Python logs with the (possibly re-resolved) username; accUsername is
	// the pre-check name, matching on the common path.
	s.Log(logLevel, msg)
	if lateBy > 0 {
		metrics.Bump("detect_count", 1)
		metrics.Bump("detect_delay_s_total", lateBy)
		if missed {
			metrics.Bump("detect_missed", 1)
		}
		s.Log("info", fmt.Sprintf("@%s detected %ds after the LIVE started.", accUsername, lateBy))
	}
	if !info.IsLive { // the next live gets a fresh set of retries
		s.mu.Lock()
		delete(s.deadStreak, key)
		delete(s.deadRetryAt, key)
		s.mu.Unlock()
	}
	// Phase 1c: if an auto-recording ended because the stream dropped and the
	// creator came back within the resume window, start a fresh recording.
	if info.IsLive {
		window := s.resumeWindowS() // Setting() locks s.mu — call before locking
		s.mu.Lock()
		pending := s.resumePending[key]
		since := s.offlineSince[key]
		shouldResume := pending && since > 0 && float64(time.Now().Unix())-since <= window
		delete(s.resumePending, key)
		delete(s.offlineSince, key)
		s.mu.Unlock()
		if shouldResume {
			s.Log("info", fmt.Sprintf("Stream reconnected — resuming recording for @%s.", accUsername))
			s.StartRecording(name, true)
		}
	}
	if renamed {
		s.Log("info", fmt.Sprintf("@%s is now @%s on TikTok.", accUsername, key))
		s.Save()
		s.broadcastAccounts()
	}
	s.Broadcast("account", map[string]any{"account": pubNoStreams})
	if becameLive {
		username := accUsername
		message := "@" + username + " just went live."
		s.Log("success", message)
		if notifyAllLive { // the webhook stays opt-in for go-live messages
			s.notify("TikTok LIVE", strings.TrimSpace(message+" "+info.Title), "live", "notify_on_live")
		}
		title := info.Title
		if title == "" {
			title = "TikTok LIVE"
		}
		s.Broadcast("live_notification", map[string]any{
			"username": username,
			"title":    title,
			"viewers":  info.Viewers,
			"message":  message,
		})
	}
	s.Broadcast("stats", map[string]any{"stats": s.StatsPublic()})
	_ = name
	return pubWithStreams, nil
}

// checkedAccount mirrors _checked_account (60 s hard bound on a worker).
func (s *State) checkedAccount(username string) (map[string]any, bool) {
	type outcome struct {
		account map[string]any
		err     error
	}
	ch := make(chan outcome, 1)
	go func() {
		acc, err := s.checkAccount(username, false, true)
		ch <- outcome{acc, err}
	}()
	select {
	case o := <-ch:
		if o.err != nil {
			return nil, true
		}
		return o.account, false
	case <-time.After(60 * time.Second):
		return nil, true
	}
}

const quickAddErrorMsg = "Could not resolve live status right now. Please try again."

// QuickAddAndResolve mirrors quick_add_and_resolve.
// cancelCh may be nil; closed means cancelled.
func (s *State) QuickAddAndResolve(username string, cancelCh <-chan struct{}) (map[string]any, bool, string) {
	return s.quickAddAndResolve(func() (map[string]any, bool) { return s.insertAccount(username) }, cancelCh)
}

// QuickAddRoomID adds an account for a caller-supplied numeric room ID and
// stores room_id so checks resolve the stream without a username lookup.
func (s *State) QuickAddRoomID(roomID string, cancelCh <-chan struct{}) (map[string]any, bool, string) {
	return s.quickAddAndResolve(func() (map[string]any, bool) { return s.insertAccountWithRoom(roomID, roomID) }, cancelCh)
}

func (s *State) quickAddAndResolve(insert func() (map[string]any, bool), cancelCh <-chan struct{}) (map[string]any, bool, string) {
	cancelled := func() bool {
		if cancelCh == nil {
			return false
		}
		select {
		case <-cancelCh:
			return true
		default:
			return false
		}
	}
	if cancelled() {
		return nil, false, ""
	}
	account, added := insert()
	if account == nil {
		return nil, false, ""
	}
	key := strings.ToLower(fmt.Sprint(account["username"]))
	rollback := func() {
		if added {
			s.RemoveAccount(key)
		}
	}
	if cancelled() {
		rollback()
		return nil, added, ""
	}
	resolved, checkFailed := s.checkedAccount(fmt.Sprint(account["username"]))
	if cancelled() {
		rollback()
		return nil, added, ""
	}
	if resolved == nil {
		resolved = s.PublicAccount(key)
		if resolved == nil {
			resolved = account
		}
	}
	result := copyMap(resolved)
	if checkFailed {
		result["error"] = quickAddErrorMsg
		return result, added, quickAddErrorMsg
	}
	if errStr, _ := result["error"].(string); errStr != "" {
		result["error"] = quickAddErrorMsg
		return result, added, quickAddErrorMsg
	}
	return result, added, ""
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// Recording lifecycle (mirror start_recording/stop_recording/_on_job_*)
// ---------------------------------------------------------------------------

func jobStatsMap(st recorder.Stats) map[string]any {
	return map[string]any{
		"username":       st.Username,
		"room_id":        st.RoomID,
		"output_file":    st.OutputFile,
		"elapsed":        st.Elapsed,
		"bytes_written":  st.BytesWritten,
		"status":         st.Status,
		"message":        st.Message,
		"started_at":     st.StartedAt,
		"live_url_index": st.LiveURLIndex,
		"live_url_total": st.LiveURLTotal,
	}
}

func (s *State) runningJobCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, j := range s.jobs {
		if j.IsRunning() {
			n++
		}
	}
	return n
}

// capturing reports whether job is still recording the live. A job that is only
// converting must not keep the creator's next live from being recorded.
func capturing(job *recorder.Job) bool {
	return job.IsRunning() && job.Stats().Status != "converting"
}

// StartRecording mirrors start_recording.
func (s *State) StartRecording(name string, automatic bool) map[string]any {
	key := strings.ToLower(name)
	// Snapshot settings/identity BEFORE locking: Setting()/buildProfile()/
	// buildPacer() lock s.mu themselves (deadlock found live, Phase 2).
	settingsSnap := s.SettingsSnapshot()
	profile := s.buildProfile()
	pacer := s.buildPacer()
	proxyStr := settingStr(settingsSnap, "proxy", "")
	useTikrec := settingBool(settingsSnap, "use_tikrec", true)
	timeout := toFloatLoose(settingsSnap["request_timeout_s"], 15)
	if timeout == 0 {
		timeout = 15
	}
	maxConcurrent := maxInt64(1, toIntLoose(settingsSnap["max_concurrent"], 9))
	minFreeGB := safeNonnegativeFloat(settingsSnap["min_free_gb"])
	outputFolder := outputFolderFrom(settingsSnap)
	s.mu.Lock()
	acc, ok := s.accounts[key]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	if s.starting[key] {
		pub := s.publicAccountLocked(acc, true)
		s.mu.Unlock()
		return pub
	}
	if automatic && s.manualStop[key] {
		pub := s.publicAccountLocked(acc, true)
		s.mu.Unlock()
		return pub
	}
	if automatic && epochNow() < s.deadRetryAt[key] {
		s.mu.Unlock()
		return nil
	}
	if !automatic {
		delete(s.deadStreak, key)
		delete(s.deadRetryAt, key)
	}
	delete(s.manualStop, key)
	if existing, has := s.jobs[key]; has {
		if capturing(existing) {
			pub := s.publicAccountLocked(acc, true)
			s.mu.Unlock()
			return pub
		}
		delete(s.jobs, key)
	}
	running := 0
	for _, j := range s.jobs {
		if capturing(j) {
			running++
		}
	}
	if int64(running) >= maxConcurrent {
		s.mu.Unlock()
		s.Log("warn", "Concurrent recording limit reached.")
		return s.PublicAccount(key)
	}
	// Disk gate (best-effort like Python).
	{
		free, _ := diskFreeBytes(outputFolder)
		minFree := minFreeGB
		if float64(free)/float64(1024*1024*1024) < minFree && minFree > 0 {
			s.mu.Unlock()
			s.Log("error", fmt.Sprintf("Recording blocked: only %.1f GB free.", float64(free)/float64(1024*1024*1024)))
			return s.PublicAccount(key)
		}
	}
	cookies, deviceID := s.cookieProfile(acc.CookieProfile)
	var prefetched []tiktok.Stream
	var prefetchedAt float64
	if automatic {
		prefetched = acc.Streams
		prefetchedAt = float64(acc.LastChecked)
	}
	title := ""
	if acc.Live { // an offline account still holds its previous live's title
		title = acc.Title
	}
	job := recorder.NewJob(&recorder.Job{
		Username:          acc.Username,
		RoomID:            acc.RoomID,
		Mode:              "manual",
		OutputDir:         outputFolder,
		FilenameTemplate:  settingStr(settingsSnap, "filename_template", ""),
		Title:             title,
		Proxy:             proxyStr,
		Bitrate:           settingStr(settingsSnap, "bitrate", ""),
		FFmpegPath:        settingOr(settingStr(settingsSnap, "ffmpeg_path", ""), "ffmpeg"),
		MinFreeGB:         minFreeGB,
		Encoder:           settingOr(settingStr(settingsSnap, "encoder", ""), "auto"),
		DurationSec:       int(maxInt64(0, toIntLoose(settingsSnap["max_recording_seconds"], 0))),
		PrefetchedStreams: prefetched,
		PrefetchedAt:      prefetchedAt,
		NewAPI: func(proxyOverride string) recorder.API {
			if s.recorderAPIOverride != nil {
				return s.recorderAPIOverride()
			}
			return tiktok.NewAPI(tiktok.Options{
				Proxy:           proxyOverride,
				Cookies:         cookies,
				DeviceID:        deviceID,
				UseTikrec:       useTikrec,
				Profile:         profile,
				Pacer:           pacer,
				DefaultTimeoutS: timeout,
			})
		},
	})
	job.OnEvent = func(kind string, payload map[string]any) {
		s.onJobEvent(key, kind, payload, job)
	}
	job.OnStats = func(stats recorder.Stats) {
		s.onJobStats(key, stats, job)
	}
	s.jobs[key] = job
	s.runningJobs[job] = struct{}{}
	go func() {
		<-job.Done()
		s.mu.Lock()
		delete(s.runningJobs, job)
		s.mu.Unlock()
	}()
	s.starting[key] = true
	username := acc.Username
	job.Start()
	delete(s.starting, key)
	s.mu.Unlock()

	if client := s.telemetryClient(); client != nil {
		client.RecordingStarted(automatic, s.runningJobCount(), s.AccountCount(), username)
	}
	s.Log("info", fmt.Sprintf("Recording started for @%s.", username))
	s.Broadcast("job", map[string]any{"username": username, "job": jobStatsMap(job.Stats())})
	s.broadcastAccounts()
	s.notify("Recording started", fmt.Sprintf("@%s is now recording.", username), "start", "notify_on_start")
	return s.PublicAccount(key)
}

func settingOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func diskFreeBytes(dir string) (uint64, error) {
	free, _ := paths.DiskUsageForNewPath(dir)
	return free, nil
}

// StopRecording mirrors stop_recording.
func (s *State) StopRecording(name string) {
	key := strings.ToLower(name)
	s.mu.Lock()
	job, hasJob := s.jobs[key]
	username := name
	if acc, ok := s.accounts[key]; ok {
		username = acc.Username
	}
	if !hasJob {
		s.mu.Unlock()
		s.broadcastAccounts()
		return
	}
	if !job.IsRunning() {
		delete(s.jobs, key)
		s.mu.Unlock()
		s.broadcastAccounts()
		return
	}
	s.manualStop[key] = true
	delete(s.resumePending, key)
	delete(s.offlineSince, key)
	s.mu.Unlock()
	job.RequestStop()
	s.Log("info", fmt.Sprintf("Stopping @%s…", username))
	s.Broadcast("job", map[string]any{"username": username, "job": jobStatsMap(job.Stats())})
	s.broadcastAccounts()
	go s.stopWatchdog(key, job, username)
}

func (s *State) stopWatchdog(key string, job *recorder.Job, username string) {
	select {
	case <-job.Done():
		return
	case <-time.After(12 * time.Second):
	}
	if !job.IsRunning() {
		return
	}
	if job.Stats().Status == "converting" {
		return
	}
	job.SetStatusMessage("stopped", "Stopped")
	s.mu.Lock()
	if s.jobs[key] == job {
		delete(s.jobs, key)
	}
	s.mu.Unlock()
	s.Log("warn", fmt.Sprintf("@%s did not stop cleanly — marked as stopped.", username))
	s.Save()
	s.Broadcast("job", map[string]any{"username": username, "job": jobStatsMap(job.Stats())})
	s.broadcastAccounts()
}

// StopAll mirrors stop_all.
func (s *State) StopAll() {
	s.mu.Lock()
	keys := make([]string, 0, len(s.jobs))
	mapped := make(map[*recorder.Job]bool, len(s.jobs))
	for k, j := range s.jobs {
		keys = append(keys, k)
		if j != nil {
			mapped[j] = true
		}
	}
	var orphans []*recorder.Job
	for _, j := range s.runningJobPointersLocked() {
		if !mapped[j] {
			orphans = append(orphans, j)
		}
	}
	s.mu.Unlock()
	for _, k := range keys {
		s.StopRecording(k)
	}
	for _, j := range orphans {
		j.RequestStop()
	}
}

func (s *State) onJobStats(key string, stats recorder.Stats, job *recorder.Job) {
	s.mu.Lock()
	superseded := job != nil && s.jobs[key] != job
	if !superseded {
		s.noteJobProgressLocked(key, job, stats)
		if stats.Status == "converting" {
			// The capture is over; the live flag may still be its tail.
			s.lastJobEnd[key] = epochNow()
		}
	}
	s.mu.Unlock()
	if job != nil {
		status := stats.Status
		if superseded {
			status = "stopped"
		}
		s.syncChat(key, job, status)
	}
	if superseded {
		return
	}
	username := key
	if pub := s.PublicAccount(key); pub != nil {
		if u, ok := pub["username"].(string); ok {
			username = u
		}
	}
	s.Broadcast("job", map[string]any{"username": username, "job": jobStatsMap(stats)})
}

func (s *State) onJobEvent(key, kind string, payload map[string]any, job *recorder.Job) {
	s.mu.Lock()
	acc, hasAcc := s.accounts[key]
	usernameForLog := key
	if hasAcc {
		usernameForLog = acc.Username
	}
	superseded := job != nil && s.jobs[key] != job
	s.mu.Unlock()

	switch kind {
	case "log":
		msg, _ := payload["message"].(string)
		s.Log("info", msg) // State.Log scrubs before storing/broadcasting/telemetry
	case "error":
		msg, _ := payload["message"].(string)
		s.Log("error", fmt.Sprintf("@%s: %s", usernameForLog, msg))
	case "finished", "session_saved":
		stats, _ := payload["stats"].(recorder.Stats)
		cleanMessage := s.scrubText(stats.Message)
		fileVal, _ := payload["file"].(string)
		_ = fileVal
		var session map[string]any
		accepts := false
		s.mu.Lock()
		if accRef, ok := s.accounts[key]; ok {
			if !superseded {
				s.lastJobEnd[key] = float64(time.Now().Unix())
				delete(s.jobProgress, key)
			}
			// A superseded job still made a recording: count it, but leave
			// the retry state to the job that replaced it.
			accepts = true
			recheck := !superseded
			if !superseded && stats.Status == "error" {
				kind, _, _ := telemetry.ClassifyError(cleanMessage, "recording")
				accRef.LastFailureKind = kind
				// Phase 1c: arm resume for a dropped live stream (not a
				// permanent failure such as ffmpeg missing or disk full).
				if kind == "stream_unavailable" || kind == "stream_stalled" {
					// A live that never delivers data must not be retried every
					// cycle: the first retry is free, then 2, 4, 8… up to 30 min.
					s.deadStreak[key]++
					if n := s.deadStreak[key]; n > 1 {
						s.deadRetryAt[key] = epochNow() + float64(min(60<<min(n-1, 5), 1800))
					}
					if accRef.AutoRecord {
						s.resumePending[key] = true
						s.offlineSince[key] = float64(time.Now().Unix())
					}
				} else {
					recheck = false // a bad folder or full disk would just fail again
				}
			} else if !superseded && stats.Status == "done" {
				accRef.LastFailureKind = ""
				delete(s.deadStreak, key)
				delete(s.deadRetryAt, key)
				delete(s.resumePending, key)
				delete(s.offlineSince, key)
			}
			if recheck {
				s.recheckSoonLocked(key)
			}
			st, ok := s.stats[key]
			if !ok {
				st = map[string]any{"samples": [][]int64{}, "sessions": int64(0), "seconds": 0.0}
				s.stats[key] = st
			}
			elapsed := stats.Elapsed
			if elapsed > 0 {
				st["sessions"] = safeNonnegativeInt(st["sessions"]) + 1
				st["seconds"] = safeNonnegativeFloat(st["seconds"]) + elapsed
				ended := float64(time.Now().Unix())
				started := stats.StartedAt
				if started == 0 {
					started = ended - elapsed
				}
				session = map[string]any{
					"username": usernameForLog,
					"start":    started,
					"end":      ended,
					"seconds":  round1(elapsed),
					"status":   stats.Status,
					"output":   stats.OutputFile,
				}
				s.sessionsLog = append(s.sessionsLog, session)
				if len(s.sessionsLog) > 200 {
					s.sessionsLog = s.sessionsLog[len(s.sessionsLog)-200:]
				}
			}
		}
		if accepts && stats.Status == "done" {
			s.telemCompleted++
		} else if accepts && stats.Status == "error" {
			s.telemFailed++
		}
		s.mu.Unlock()
		s.saveChat(job, stats)
		s.Save()
		if session != nil && (stats.Status == "done" || stats.Status == "stopped") && stats.OutputFile != "" {
			go s.createRecordingSidecar(stats.OutputFile, stats)
		}
		if accepts && stats.Status == "done" {
			if client := s.telemetryClient(); client != nil {
				client.RecordingCompleted(stats.Elapsed, stats.BytesWritten, stats.LiveURLIndex, stats.LiveURLTotal, usernameForLog)
			}
			s.Log("success", fmt.Sprintf("Saved recording for @%s.", usernameForLog))
			s.notify("Recording saved", fmt.Sprintf("@%s: %s", usernameForLog, filepath.Base(stats.OutputFile)), "done", "notify_on_finish")
		} else if accepts && stats.Status == "error" {
			if client := s.telemetryClient(); client != nil {
				kind, stage, detail := telemetry.ClassifyError(cleanMessage, "recording")
				client.RecordingFailed(stats.Elapsed, kind, stage, detail, stats.LiveURLIndex, stats.LiveURLTotal, usernameForLog)
			}
			s.notify("Recording failed", fmt.Sprintf("@%s: %s", usernameForLog, cleanMessage), "error", "notify_on_error")
		}
		s.Broadcast("recordings", map[string]any{})
		s.Broadcast("stats", map[string]any{"stats": s.StatsPublic()})
		if !superseded {
			s.broadcastAccounts()
		}
	case "job_ended":
		s.mu.Lock()
		if !superseded {
			s.lastJobEnd[key] = float64(time.Now().Unix())
			delete(s.jobProgress, key)
		}
		s.mu.Unlock()
		s.Save()
		s.broadcastAccounts()
		s.Broadcast("stats", map[string]any{"stats": s.StatsPublic()})
	}
}

// recheckSoonLocked brings the next check forward after a recording ends, to
// learn whether the LIVE is really over. Caller holds s.mu.
func (s *State) recheckSoonLocked(key string) {
	if soon := epochNow() + 10; !s.manualStop[key] && s.nextCheck[key] > soon {
		s.nextCheck[key] = soon
	}
}

// createRecordingSidecar mirrors create_recording_sidecar: metadata JSON +
// thumbnail beside a finished MP4. Runs on its own goroutine (Python thread).
func (s *State) createRecordingSidecar(filePath string, stats recorder.Stats) {
	defer func() {
		if r := recover(); r != nil {
			s.Log("warn", fmt.Sprintf("Could not save recording metadata: %v", r))
		}
	}()
	lib := s.recordingsLib
	if lib == nil {
		return
	}
	if st, err := os.Stat(filePath); err != nil || st.IsDir() || !strings.EqualFold(filepath.Ext(filePath), ".mp4") {
		return
	}
	if _, ok := lib.SafePath(filePath, true); !ok {
		return
	}
	if lib.IsPendingDelete(filePath) {
		return
	}
	// Account snapshot for sidecar fields.
	s.mu.Lock()
	var accTitle, accNickname, accRoom string
	var accViewers int64
	if acc, ok := s.accounts[strings.ToLower(stats.Username)]; ok {
		accTitle, accNickname, accRoom = acc.Title, acc.Nickname, acc.RoomID
		accViewers = acc.Viewers
	}
	s.mu.Unlock()
	username := stats.Username
	duration := lib.Metadata(filePath).Duration
	if duration == 0 {
		duration = stats.Elapsed
	}
	recordedAt := stats.StartedAt
	if recordedAt == 0 {
		recordedAt = epochNow()
	}
	size, _ := os.Stat(filePath)
	var sizeBytes int64
	if size != nil {
		sizeBytes = size.Size()
	}
	sidecar := recordings.Sidecar{
		Username:   username,
		Title:      accTitle,
		Nickname:   accNickname,
		RoomID:     accRoom,
		Viewers:    float64(accViewers),
		RecordedAt: recordedAt,
		Duration:   duration,
		Bytes:      sizeBytes,
		File:       filepath.Base(filePath),
	}
	if err := recordings.WriteSidecar(filePath, sidecar); err != nil {
		s.Log("warn", fmt.Sprintf("Could not save recording metadata: %s", err.Error()))
		return
	}
	_, _ = lib.ThumbnailJPEG(filePath)
	_, _ = lib.FilmstripJPEG(filePath)
	s.Log("info", fmt.Sprintf("Saved metadata and previews for %s.", filepath.Base(filePath)))
	s.Broadcast("recordings", map[string]any{})
}
