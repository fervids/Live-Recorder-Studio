// Package tiktok is the Go counterpart of src/core/tiktok_api.py:
// polite paced browser/API requests, room resolution, stream parsing and
// CDN download. Error message strings match utils/enums.TikTokError where
// they surface in the UI/logs.
package tiktok

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
)

// Error strings (mirror TikTokError enum values).
const (
	MsgCountryBlacklisted   = "Captcha required or country blocked. Use a VPN, room_id, or authenticate with cookies.\nHow to set cookies: https://github.com/Michele0303/tiktok-live-recorder/blob/main/docs/GUIDE.md#how-to-set-cookies\nHow to get room_id: https://github.com/Michele0303/TikTok-Live-Recorder/blob/main/docs/GUIDE.md#how-to-get-room_id\n"
	MsgAccountPrivate       = "Account is private, login required. Please add your cookies to cookies.json https://github.com/Michele0303/tiktok-live-recorder/blob/main/docs/GUIDE.md#how-to-set-cookies"
	MsgAccountPrivateFollow = "This account is private. Follow the creator to access their LIVE."
	MsgLiveRestriction      = "Live is private, login required. Please add your cookies to cookies.jsonhttps://github.com/Michele0303/tiktok-live-recorder/blob/main/docs/GUIDE.md#how-to-set-cookies"
	MsgUsernameError        = "Username / RoomID not found or the user has never been in live."
	MsgRoomIDError          = "Error extracting RoomID"
	MsgUserNeverBeenLive    = "The user has never hosted a live stream on TikTok."
	MsgNotCurrentlyLive     = "The user is not hosting a live stream at the moment."
	MsgInvalidLiveURL       = "The provided URL is not a valid TikTok live stream."
)

type RecorderError struct{ Msg string }

func (e *RecorderError) Error() string { return e.Msg }

type UserLiveError struct{ Msg string }

func (e *UserLiveError) Error() string { return e.Msg }

type LiveNotFoundError struct{ Msg string }

func (e *LiveNotFoundError) Error() string { return e.Msg }

type InvalidRedirectError struct{ Msg string }

func (e *InvalidRedirectError) Error() string { return e.Msg }

type TikRecUnavailableError struct{ Msg string }

func (e *TikRecUnavailableError) Error() string { return e.Msg }

type RateLimitedError struct {
	Msg        string
	Status     int
	RetryAfter string
}

func (e *RateLimitedError) Error() string { return e.Msg }

// HTTPStatusError is returned by the streaming download on non-200 (mirror
// of requests' raise_for_status HTTPError carrying the status code).
type HTTPStatusError struct {
	Code int
	URL  string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("%d Client Error: %s for url: %s", e.Code, http.StatusText(e.Code), truncate(e.URL, 120))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

const (
	BaseURL  = "https://www.tiktok.com"
	APIURL   = "https://www.tiktok.com/api-live/user/room/"
	EulerAPI = "https://tiktok.eulerstream.com"
)

// Endpoints kept as vars so room-check and TikRec retry tests can use loopback.
var (
	WebcastURL = "https://webcast.tiktok.com"
	TikrecAPI  = "https://tikrec.com"
)

var retryStatuses = map[int]bool{403: true, 429: true, 503: true}
var redirectStatuses = map[int]bool{300: true, 301: true, 302: true, 303: true, 307: true, 308: true}

const (
	downloadTLSRetries = 2
	downloadRetryBaseS = 0.1
	downloadRetryMaxS  = 0.5
	downloadChunkSize  = 16 * 1024
	defaultVerifyFP    = "verify_mh4yf0uq_rdjp1Xwt_OoTk_4Jrf_AS8H_sp31opbnJFre"
)

var regionTZ = map[string]string{
	"US": "America/New_York", "IT": "Europe/Rome", "GB": "Europe/London",
	"DE": "Europe/Berlin", "FR": "Europe/Paris", "ES": "Europe/Madrid",
	"JP": "Asia/Tokyo", "CH": "Europe/Zurich",
}

// Options mirrors TikTokAPI.__init__ kwargs.
type Options struct {
	Proxy           string
	Cookies         []httpclient.CookiePair
	DeviceID        string
	UseTikrec       bool
	Profile         *fingerprint.Profile
	Pacer           *pacing.Pacer
	DefaultTimeoutS float64 // request_timeout_s; 0 = (10,30) defaults
	SharedClient    *httpclient.Client
	RNG             *rand.Rand
}

// API mirrors TikTokAPI.
type API struct {
	client      *httpclient.Client
	ownsClient  bool
	profile     *fingerprint.Profile
	pacer       *pacing.Pacer
	deviceID    string
	cookies     []httpclient.CookiePair
	useTikrec   bool
	historyLen  string
	connectS    float64
	readS       float64
	streamReadS float64

	shutdownCh   chan struct{}
	shutdownOnce sync.Once
	sleepFn      func(float64) // test seam; nil uses real interruptible sleep

	mu     sync.Mutex
	odinID string
	rng    *rand.Rand
}

func normaliseTimeout(v float64) (connect, read float64) {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 10, 30
	}
	return math.Min(v, 300), math.Min(v, 3600)
}

// NewAPI constructs an API client (probes proxy via the shared HttpClient
// construction when it owns the client, like Python).
func NewAPI(opts Options) *API {
	connectS, readS := normaliseTimeout(opts.DefaultTimeoutS)
	profile := opts.Profile
	if profile == nil {
		profile = fingerprint.DefaultProfile()
	}
	deviceID := opts.DeviceID
	if deviceID != "" && profile.DeviceID != deviceID {
		cp := *profile
		cp.DeviceID = deviceID
		profile = &cp
	}
	if deviceID == "" {
		deviceID = profile.DeviceID
	}
	pacer := opts.Pacer
	if pacer == nil {
		pacer = pacing.NewDefaultPacer()
	}
	// One pacer is the single source of truth for AIMD: bind its hook to the
	// metrics registry once (idempotent-ish: later binds replace, same hook).
	pacer.SetOutcomeHook(func(kind string, status int, latencyMs float64) {
		// metrics.RecordOutcome also feeds the legacy engine; the pacer hook
		// path must not double-count into the app pacer (metrics engine is
		// separate), matching Python's wiring.
		metrics.RecordOutcome(kind, status, latencyMs, nil)
	})
	metrics.BindFactorProvider(pacer.AdaptiveFactor)

	client := opts.SharedClient
	owns := false
	if client == nil {
		client = httpclient.NewClient(opts.Proxy, opts.Cookies, deviceID, profile, pacer, connectS, readS)
		owns = true
	}
	rng := opts.RNG
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	return &API{
		client:      client,
		ownsClient:  owns,
		profile:     profile,
		pacer:       pacer,
		deviceID:    deviceID,
		cookies:     opts.Cookies,
		useTikrec:   opts.UseTikrec,
		historyLen:  strconv.Itoa(2 + rng.Intn(8)), // randint(2,9) inclusive
		connectS:    connectS,
		readS:       readS,
		streamReadS: math.Max(30, readS),
		shutdownCh:  make(chan struct{}),
		rng:         rng,
	}
}

// Shutdown interrupts pacing/backoff waits.
func (a *API) Shutdown() {
	a.shutdownOnce.Do(func() { close(a.shutdownCh) })
}

// Close stops waits and releases owned sessions.
func (a *API) Close() {
	a.Shutdown()
	if a.ownsClient && a.client != nil {
		a.client.Close()
	}
}

// Client exposes the shared HTTP client (recorder session refresh).
func (a *API) Client() *httpclient.Client { return a.client }

// RefreshSessions rebuilds pooled connections (mirror _refresh_http_sessions).
func (a *API) RefreshSessions() {
	if a.client != nil {
		a.client.InvalidateSessions()
	}
}

func (a *API) sleep(seconds float64) {
	if seconds <= 0 {
		return
	}
	if a.sleepFn != nil {
		a.sleepFn(seconds)
		return
	}
	select {
	case <-a.shutdownCh:
	case <-time.After(time.Duration(seconds * float64(time.Second))):
	}
}

func (a *API) isShutdown() bool {
	select {
	case <-a.shutdownCh:
		return true
	default:
		return false
	}
}

func (a *API) waitForGap(context string) bool {
	delay := a.client.Pause(context)
	// Commit immediately after claiming (Python commits after sleeping so the
	// timestamp anchors at send time; net effect identical for spacing).
	if delay > 0 {
		a.sleep(delay)
	}
	// If another caller observed a throttle while we slept, wait out the
	// extension (bounded so a long cooldown never turns into a multi-minute
	// stall); when it is still active, skip sending instead of walking into it.
	ok := a.waitOutSharedGuard()
	a.client.Commit(context)
	return ok
}

// waitOutSharedGuard keeps a caller from firing inside a process-wide
// cooldown that was extended or started while it was sleeping. The wait is
// bounded (two <=15s extensions) so a long cooldown never becomes a
// multi-minute stall; false means the caller must not send yet.
func (a *API) waitOutSharedGuard() bool {
	for i := 0; i < 2 && !a.isShutdown(); i++ {
		extra := a.client.ThrottleRemaining()
		if extra <= 0 {
			return true
		}
		if extra > 15 {
			extra = 15
		}
		a.sleep(extra)
	}
	if a.isShutdown() {
		return false
	}
	return a.client.ThrottleRemaining() <= 0
}

func (a *API) randomFloat() float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rng == nil {
		return 0.5
	}
	return a.rng.Float64()
}

// reportGate cools down all outbound callers when a redirect lands on a
// login/challenge/captcha/region gate instead of a live room.
func (a *API) reportGate() {
	adaptive := 1.0
	capS := 1800.0
	guard := pacing.GlobalGuard()
	if a.pacer != nil {
		adaptive = a.pacer.AdaptiveFactor()
		capS = a.pacer.Policy.RetryAfterCapS
		guard = a.pacer.Guard()
	}
	guard.ReportThrottle(http.StatusForbidden, nil, false, capS, adaptive)
}

func (a *API) recordOutcome(kind string, status int, latencySec float64, headers http.Header) {
	var retryAfter any
	if headers != nil {
		if v := headers.Get("Retry-After"); v != "" {
			retryAfter = v
		}
	}
	if a.pacer != nil {
		a.pacer.RecordOutcome(kind, status, latencySec*1000, retryAfter)
	}
}

// Response is a buffered browser response.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r *Response) Text() string { return string(r.Body) }

func (r *Response) JSON() (any, error) {
	var v any
	if err := json.Unmarshal(r.Body, &v); err != nil {
		return nil, err
	}
	return v, nil
}

func (r *Response) JSONMap() (map[string]any, error) {
	v, err := r.JSON()
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	return m, nil
}

func isRedirectStatus(status int) bool {
	return redirectStatuses[status] || (status >= 300 && status < 400 && status != 304)
}

func (a *API) newBrowserClient(allowRedirects bool) *http.Client {
	base := a.client.Browser()
	if allowRedirects {
		return base
	}
	cp := *base
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cp
}

const challengeInspectLimit = 256 * 1024

// isChallengeResponse detects WAF/captcha/challenge bodies, including HTML
// served with HTTP 200 in place of the expected XHR JSON payload.
func isChallengeResponse(status int, kind string, body []byte) bool {
	if pacing.IsChallengeBody(body) {
		return true
	}
	if status >= 200 && status < 300 && kind != fingerprint.KindNav && pacing.LooksLikeHTML(body) {
		return true
	}
	return false
}

// observeResponse feeds AIMD and the process-wide throttle guard in one pass
// and returns the backoff delay for throttled responses (0 when clean).
func (a *API) observeResponse(kind string, status int, latency float64, headers http.Header, body []byte, challenge bool) float64 {
	effective := status
	if challenge && status < 400 {
		effective = http.StatusForbidden
	}
	var retryAfter any
	if headers != nil {
		if v := headers.Get("Retry-After"); v != "" {
			retryAfter = v
		}
	}
	if a.pacer != nil {
		a.pacer.RecordOutcome(kind, effective, latency*1000, retryAfter)
	}
	if !pacing.IsThrottleStatus(effective) && !challenge && retryAfter == nil {
		return 0
	}
	return a.retryDelay(effective, headers, 0)
}

// getBrowser mirrors _get_browser (paced, measured, one bounded retry).
func (a *API) getBrowser(ctx context.Context, rawURL, kind, referer string, params url.Values, allowRedirects, retry bool) (resp *Response, err error) {
	defer func() { err = a.maybeProxyHint(err) }()
	if params != nil && len(params) > 0 {
		sep := "?"
		if strings.Contains(rawURL, "?") {
			sep = "&"
		}
		rawURL = rawURL + sep + params.Encode()
	}
	headers := a.client.HeadersFor(kind, rawURL, referer)
	if !a.waitForGap("api") {
		return nil, &RateLimitedError{
			Msg:    "TikTok rate-limit cooldown is still active.",
			Status: http.StatusTooManyRequests,
		}
	}
	client := a.newBrowserClient(allowRedirects)
	attempt := 0
	for {
		started := time.Now()
		// Per-attempt bound mirroring requests' (connect, read) timeout pair;
		// without it a stalled TikTok response hangs the check indefinitely
		// (the h2 transport has no header-read timeout knob).
		reqCtx := ctx
		var cancel context.CancelFunc
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			reqCtx, cancel = context.WithTimeout(ctx, time.Duration((a.connectS+a.readS)*float64(time.Second)))
		}
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
		if err != nil {
			if cancel != nil {
				cancel()
			}
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		a.client.ApplyCookies(req)
		resp, err := client.Do(req)
		latency := time.Since(started).Seconds()
		if err != nil {
			a.recordOutcome(kind, 0, latency, nil)
			log.Printf("[!] %s request failed after %.1fs: %v", kind, latency, truncate(err.Error(), 200))
			if httpclient.IsTransientTransportError(err) {
				a.RefreshSessions()
			}
			if cancel != nil {
				cancel()
			}
			return nil, err
		}
		status := resp.StatusCode
		// Bound reads on throttle statuses while still capturing enough body
		// to recognise a WAF/captcha/challenge page.
		var body []byte
		if retryStatuses[status] {
			body, err = io.ReadAll(io.LimitReader(resp.Body, challengeInspectLimit))
		} else {
			body, err = io.ReadAll(resp.Body)
		}
		resp.Body.Close()
		if cancel != nil {
			cancel()
		}
		challenge := isChallengeResponse(status, kind, body)
		delay := a.observeResponse(kind, status, latency, resp.Header, body, challenge)
		if err != nil {
			return nil, err
		}
		if status >= 400 {
			log.Printf("[!] %s request returned HTTP %d: %s", kind, status, truncate(rawURL, 120))
		}
		throttled := retryStatuses[status] || challenge
		if throttled && retry {
			effective := status
			if challenge && status < 400 {
				effective = http.StatusForbidden
			}
			// 403/WAF/challenge is a deliberate block: never retry it blindly
			// (that feeds the challenge and amplifies the cooldown). Only
			// transient 429/503 get one bounded retry after the shared cooldown.
			if (status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable) && attempt == 0 {
				log.Printf("[!] retrying after HTTP %d in %.1fs (Retry-After: %q)", status, delay, resp.Header.Get("Retry-After"))
				if delay > 0 {
					a.sleep(delay)
				}
				// Escalated shared-guard cooldowns (or a second caller's
				// throttle) can outlast our local delay; do not undercut them.
				// If the cooldown is still too long after bounded waiting,
				// surface RateLimitedError instead of joining a stampede.
				if !a.waitOutSharedGuard() {
					return nil, &RateLimitedError{
						Msg:        fmt.Sprintf("TikTok refused the request (HTTP %d).", status),
						Status:     status,
						RetryAfter: resp.Header.Get("Retry-After"),
					}
				}
				attempt++
				continue
			}
			return nil, &RateLimitedError{
				Msg:        fmt.Sprintf("TikTok refused the request (HTTP %d).", effective),
				Status:     effective,
				RetryAfter: resp.Header.Get("Retry-After"),
			}
		}
		return &Response{Status: status, Header: resp.Header, Body: body}, nil
	}
}

func (a *API) retryDelay(status int, headers http.Header, attempt int) float64 {
	if a.pacer == nil {
		return 0
	}
	d := a.pacer.RetryDelay(status, headers, attempt)
	if d <= 0 {
		return 0
	}
	if headers != nil && headers.Get("Retry-After") != "" {
		if _, ok := pacing.RetryAfterSeconds(headers.Get("Retry-After"), float64(time.Now().Unix())); ok {
			// Never shorten an explicit Retry-After with jitter.
			return d
		}
	}
	// Upward-only jitter so concurrent callers spread out without ever
	// undercutting the cooldown claimed in the pacer/guard.
	return d * (1.0 + 0.25*a.randomFloat())
}

// getThirdParty mirrors _get_third_party (cookie-free paced GET).
func (a *API) getThirdParty(ctx context.Context, rawURL string, extraHeaders map[string]string, params url.Values, timeoutS float64) (*Response, error) {
	if params != nil && len(params) > 0 {
		sep := "?"
		if strings.Contains(rawURL, "?") {
			sep = "&"
		}
		rawURL = rawURL + sep + params.Encode()
	}
	headers := a.client.Profile.HeadersFor(fingerprint.KindAPI, rawURL, "")
	for key := range headers {
		lk := strings.ToLower(key)
		if lk == "x-device-id" || lk == "cookie" || lk == "set-cookie" {
			delete(headers, key)
		}
	}
	for k, v := range extraHeaders {
		headers[k] = v
	}
	if !a.waitForGap("api") {
		return nil, &RateLimitedError{
			Msg:    "TikTok rate-limit cooldown is still active.",
			Status: http.StatusTooManyRequests,
		}
	}
	if timeoutS <= 0 {
		timeoutS = a.connectS + a.readS
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutS*float64(time.Second)))
		defer cancel()
	}
	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := a.client.ThirdParty().Do(req)
	latency := time.Since(started).Seconds()
	if err != nil {
		a.recordOutcome(fingerprint.KindAPI, 0, latency, nil)
		if httpclient.IsTransientTransportError(err) {
			a.RefreshSessions()
		}
		return nil, err
	}
	defer resp.Body.Close()
	var body []byte
	if retryStatuses[resp.StatusCode] {
		body, err = io.ReadAll(io.LimitReader(resp.Body, challengeInspectLimit))
	} else {
		body, err = io.ReadAll(resp.Body)
	}
	if err != nil {
		return nil, err
	}
	a.observeResponse(fingerprint.KindAPI, resp.StatusCode, latency, resp.Header, body,
		isChallengeResponse(resp.StatusCode, fingerprint.KindAPI, body))
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: body}, nil
}

// BrowserIdentity mirrors browser_identity().
func (a *API) BrowserIdentity() map[string]string {
	ua := a.profile.UserAgent()
	version := a.profile.Version
	if !strings.Contains(version, ".") {
		version = a.profile.Build
	}
	locale := a.profile.Locale
	if locale == "" {
		locale = "en-US"
	}
	parts := strings.Split(strings.ReplaceAll(locale, "_", "-"), "-")
	language := "en"
	if len(parts) > 0 && parts[0] != "" {
		language = strings.ToLower(parts[0])
	}
	region := "US"
	if len(parts) > 1 && parts[len(parts)-1] != "" {
		region = strings.ToUpper(parts[len(parts)-1])
	}
	platform := "Win32"
	if strings.Contains(ua, "Windows") {
		platform = "Win32"
	} else if strings.Contains(ua, "Macintosh") {
		platform = "MacIntel"
	} else if strings.Contains(ua, "Linux") {
		platform = "Linux x86_64"
	}
	osMap := map[string]string{"Win32": "windows", "MacIntel": "mac", "Linux x86_64": "linux"}
	return map[string]string{
		"ua":        ua,
		"version":   version,
		"locale":    locale,
		"language":  language,
		"region":    region,
		"platform":  platform,
		"os":        osMap[platform],
		"device_id": a.deviceID,
	}
}

func (a *API) hasCookies() bool { return len(a.cookies) > 0 }

func (a *API) odinIDValue() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.odinID != "" {
		return a.odinID
	}
	a.odinID = fingerprint.NewDeviceID()
	return a.odinID
}

func (a *API) verifyFpValue() string {
	for _, cp := range a.cookies {
		name := strings.ToLower(strings.TrimSpace(cp.Name))
		if (name == "verifyfp" || name == "__ac_verifyfp") && cp.Value != "" {
			return cp.Value
		}
	}
	return defaultVerifyFP
}

var (
	_ = bytes.MinRead
	_ = errors.Is
	_ = regexp.MustCompile
)
