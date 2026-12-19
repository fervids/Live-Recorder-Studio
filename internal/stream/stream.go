// Package stream is the Go port of src/gui/webapp/stream.py: same-origin
// live-preview proxying (FLV pipe, HLS playlist rewrite, HLS asset pipe)
// with the Python SSRF guards, TLS retry policy and direct-retry fallback.
//
// Python checks a requests.Session out of a pool per request; Go's
// http.Client is safe for concurrent use, so the pooled unit here is one
// cached Fetcher per (cookies, device, proxy) key instead.
package stream

import (
	"context"
	"crypto/sha256"
	cryptotls "crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Policy constants mirroring stream.py lines 100-115.
const (
	maxRedirects        = 3 // _MAX_REDIRECTS
	defaultMaxFailures  = 3 // _TLS_MAX_FAILURES / max_failures defaults
	flvChunkSize        = 16 * 1024
	assetChunkSize      = 32 * 1024
	playlistTimeout     = 15 * time.Second // _PLAYLIST_TIMEOUT
	flvRetryDelay       = 100 * time.Millisecond
	playlistRetryDelay  = 200 * time.Millisecond
	tlsRetryDelay       = 200 * time.Millisecond // _TLS_RETRY_DELAY
	tlsMaxDelay         = 2 * time.Second        // _TLS_MAX_DELAY
	mediaConnectTimeout = 10.0                   // _FLV_TIMEOUT[0]
	mediaReadTimeout    = 30.0                   // _FLV_TIMEOUT[1]
)

var (
	errTooManyRedirects   = errors.New("stream: too many media redirects")
	errDisallowedURL      = errors.New("stream: media URL is not an allowed CDN endpoint")
	errDisallowedRedirect = errors.New("stream: media redirect points outside the CDN allowlist")
	errCancelled          = errors.New("stream: fetch cancelled")
)

// ---------------------------------------------------------------------------
// Shutdown registry (mirror signal_shutdown/reset_shutdown/is_shutting_down,
// stream.py:161-189). Preview pipes poll this so app shutdown stops them
// promptly even when the HTTP handler never signals its own stop callback.
// ---------------------------------------------------------------------------

var shuttingDown atomic.Bool

// SignalShutdown asks all active preview streams/proxies to stop promptly.
func SignalShutdown() { shuttingDown.Store(true) }

// ResetShutdown clears the shutdown flag (call when starting a server).
func ResetShutdown() { shuttingDown.Store(false) }

// IsShuttingDown reports whether SignalShutdown has been called since the
// last ResetShutdown.
func IsShuttingDown() bool { return shuttingDown.Load() }

func safeShouldStop(shouldStop func() bool) bool {
	if shouldStop == nil {
		return false
	}
	// Mirror _stopped: a raising stop callback is treated as "stop".
	defer func() { _ = recover() }()
	return shouldStop()
}

func isStopped(ctx context.Context, shouldStop func() bool) bool {
	if IsShuttingDown() {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	return safeShouldStop(shouldStop)
}

// waitForRetry is the cancellable backoff of _wait_for_retry (stream.py:192).
// It returns false when the caller stopped waiting.
func waitForRetry(ctx context.Context, shouldStop func() bool, delay time.Duration) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(delay)
	for {
		if isStopped(ctx, shouldStop) {
			return false
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return !isStopped(ctx, shouldStop)
		}
		slice := remaining
		if slice > 100*time.Millisecond {
			slice = 100 * time.Millisecond
		}
		timer := time.NewTimer(slice)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

// retryDelayFor mirrors _retry_delay_for (stream.py:203): exponential
// backoff starting at _TLS_RETRY_DELAY, capped at _TLS_MAX_DELAY.
func retryDelayFor(failure int) time.Duration {
	if failure < 1 {
		failure = 1
	}
	delay := tlsRetryDelay
	for i := 1; i < failure && delay < tlsMaxDelay; i++ {
		delay *= 2
	}
	if delay > tlsMaxDelay {
		delay = tlsMaxDelay
	}
	return delay
}

// cappedBackoff mirrors min(base * 2**(failures-1), _TLS_MAX_DELAY).
func cappedBackoff(base time.Duration, failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	delay := base
	for i := 1; i < failures && delay < tlsMaxDelay; i++ {
		delay *= 2
	}
	if delay > tlsMaxDelay {
		delay = tlsMaxDelay
	}
	return delay
}

// startStopWatcher cancels the attempt context as soon as shouldStop (or
// the package shutdown flag) fires, so a blocked body Read returns promptly
// instead of waiting for the next chunk boundary (Python only checks
// between chunks; this is the Go equivalent made prompt by cancellation).
// The returned func must be called when the attempt ends.
func startStopWatcher(parent context.Context, cancel context.CancelFunc, shouldStop func() bool) func() {
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-parent.Done():
				return
			case <-ticker.C:
				if IsShuttingDown() || safeShouldStop(shouldStop) {
					cancel()
					return
				}
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}

// ---------------------------------------------------------------------------
// TLS-failure classification (mirror _is_ssl_error, stream.py:135-158).
// TLS failures are retryable upstream errors, never client hangups.
// ---------------------------------------------------------------------------

var tlsMarkers = []string{
	"ssl:", "tls", "decryption failed or bad record mac", "bad record mac",
	"certificate verify failed", "handshake failure", "unknown protocol",
	"sslv3 alert", "tlsv1 alert", "ssl_connect", "curlerror(35",
	"curlerror(51", "curlerror(58", "curlerror(60", "curlerror(77",
	// Go-flavoured spellings of the same failures.
	"x509:", "certificate", "handshake",
}

func isTLSError(err error) bool {
	if err == nil {
		return false
	}
	var recErr *cryptotls.RecordHeaderError
	if errors.As(err, &recErr) {
		return true
	}
	var alertErr cryptotls.AlertError
	if errors.As(err, &alertErr) {
		return true
	}
	var unknownAuth x509.UnknownAuthorityError
	if errors.As(err, &unknownAuth) {
		return true
	}
	var hostErr x509.HostnameError
	if errors.As(err, &hostErr) {
		return true
	}
	var certErr x509.CertificateInvalidError
	if errors.As(err, &certErr) {
		return true
	}
	text := strings.ToLower(err.Error())
	for _, marker := range tlsMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// statusError mirrors requests' raise_for_status (4xx/5xx only).
func statusError(status int, rawURL string) error {
	if status >= 400 {
		return &tiktok.HTTPStatusError{Code: status, URL: rawURL}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Fetcher: one cached plain media session per configuration key
// (mirror _session/_session_key/_new_media_session, stream.py:353-515).
// ---------------------------------------------------------------------------

// Fetcher is a pooled plain media client bound to one
// (cookies, deviceID, proxy) configuration. It is safe for concurrent use.
type Fetcher struct {
	cookies  []httpclient.CookiePair
	deviceID string
	proxy    string
	profile  *fingerprint.Profile
	referer  string // optional media Referer override for non-TikTok providers
	hc       *httpclient.Client

	mu            sync.Mutex
	plainOverride *http.Client // tests only: replaces hc.Plain()
	directHC      *httpclient.Client
	directPlain   *http.Client
	proxyDisabled bool
}

var (
	fetcherCacheMu sync.Mutex
	fetcherCache   = map[string]*Fetcher{}
)

// sessionKey mirrors _session_key/_cookie_items: (proxy, device, sorted
// cookie fingerprint). The fingerprint is hashed so the map key stays
// short and cannot collide across field boundaries.
func sessionKey(cookies []httpclient.CookiePair, deviceID, proxy string) string {
	return sessionKeyWithReferer(cookies, deviceID, proxy, "")
}

func sessionKeyWithReferer(cookies []httpclient.CookiePair, deviceID, proxy, referer string) string {
	sorted := append([]httpclient.CookiePair(nil), cookies...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Name != sorted[j].Name {
			return sorted[i].Name < sorted[j].Name
		}
		return sorted[i].Value < sorted[j].Value
	})
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(strconv.Itoa(len(s))))
		_, _ = h.Write([]byte{':'})
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{';'})
	}
	write(proxy)
	write(deviceID)
	write(referer)
	for _, cp := range sorted {
		write(cp.Name)
		write(cp.Value)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// NewFetcher returns the cached Fetcher for this configuration, building
// one (with httpclient.NewClient(proxy, cookies, deviceID, profile, nil,
// 10, 30).Plain() as the media client) on first use. Like Python's single
// _MEDIA_PROFILE, a cache hit ignores a differing profile argument; the
// first profile built for the key wins. Callers must use one coherent
// profile per cookies/device/proxy combination.
func NewFetcher(cookies []httpclient.CookiePair, deviceID, proxy string, profile *fingerprint.Profile) *Fetcher {
	return NewFetcherWithReferer(cookies, deviceID, proxy, profile, "")
}

// NewFetcherWithReferer is NewFetcher with an optional media Referer
// override. Non-TikTok providers (for example X) must not send TikTok's
// default Referer to their CDN. The referer is part of the cache key so a
// cached TikTok session can never be reused for another provider.
func NewFetcherWithReferer(cookies []httpclient.CookiePair, deviceID, proxy string, profile *fingerprint.Profile, referer string) *Fetcher {
	if profile == nil {
		profile = fingerprint.DefaultProfile()
	}
	effectiveDevice := deviceID
	if effectiveDevice == "" {
		effectiveDevice = profile.DeviceID
	}
	key := sessionKeyWithReferer(cookies, effectiveDevice, proxy, referer)

	fetcherCacheMu.Lock()
	defer fetcherCacheMu.Unlock()
	if existing, ok := fetcherCache[key]; ok {
		return existing
	}
	hc := httpclient.NewClient(proxy, cookies, effectiveDevice, profile, nil, mediaConnectTimeout, mediaReadTimeout)
	f := &Fetcher{
		cookies:  append([]httpclient.CookiePair(nil), cookies...),
		deviceID: effectiveDevice,
		proxy:    proxy,
		profile:  profile,
		referer:  referer,
		hc:       hc,
	}
	fetcherCache[key] = f
	return f
}

// Close releases this Fetcher's sessions and evicts it from the cache, so
// a later NewFetcher for the same key rebuilds fresh sessions.
func (f *Fetcher) Close() {
	fetcherCacheMu.Lock()
	key := sessionKeyWithReferer(f.cookies, f.deviceID, f.proxy, f.referer)
	if current, ok := fetcherCache[key]; ok && current == f {
		delete(fetcherCache, key)
	}
	fetcherCacheMu.Unlock()
	if f.hc != nil {
		f.hc.Close()
	}
	f.mu.Lock()
	direct := f.directHC
	f.mu.Unlock()
	if direct != nil {
		direct.Close()
	}
}

// CloseSessions closes every cached Fetcher (mirror close_sessions).
func CloseSessions() {
	fetcherCacheMu.Lock()
	all := make([]*Fetcher, 0, len(fetcherCache))
	for _, f := range fetcherCache {
		all = append(all, f)
	}
	fetcherCache = map[string]*Fetcher{}
	fetcherCacheMu.Unlock()
	for _, f := range all {
		// Already evicted above; close the underlying clients directly.
		if f.hc != nil {
			f.hc.Close()
		}
		f.mu.Lock()
		direct := f.directHC
		f.mu.Unlock()
		if direct != nil {
			direct.Close()
		}
	}
}

// Invalidate drops the cached Fetcher for one configuration and closes its
// sessions (mirror _invalidate_session), e.g. after a TLS failure.
func Invalidate(cookies []httpclient.CookiePair, deviceID, proxy string) {
	key := sessionKey(cookies, deviceID, proxy)
	fetcherCacheMu.Lock()
	f, ok := fetcherCache[key]
	if ok {
		delete(fetcherCache, key)
	}
	fetcherCacheMu.Unlock()
	if !ok {
		return
	}
	if f.hc != nil {
		f.hc.Close()
	}
	f.mu.Lock()
	direct := f.directHC
	f.mu.Unlock()
	if direct != nil {
		direct.Close()
	}
}

func (f *Fetcher) httpClient() *http.Client {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.plainOverride != nil {
		return f.plainOverride
	}
	if f.proxyDisabled && f.directPlain != nil {
		return f.directPlain
	}
	if f.hc != nil {
		return f.hc.Plain()
	}
	return http.DefaultClient
}

// clearProxyForDirectRetry mirrors _clear_proxy_for_direct_retry: on a
// transport failure through a configured proxy, drop the proxy for this
// Fetcher (sticky, like the Python session flag) so the caller can retry
// the same URL directly. Returns false when no proxy is configured or a
// direct retry was already taken.
func (f *Fetcher) clearProxyForDirectRetry() bool {
	if f.proxy == "" {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.proxyDisabled {
		return false
	}
	if f.directPlain == nil {
		profile := f.profile
		if profile == nil {
			profile = fingerprint.DefaultProfile()
		}
		f.directHC = httpclient.NewClient("", f.cookies, f.deviceID, profile, nil, mediaConnectTimeout, mediaReadTimeout)
		f.directPlain = f.directHC.Plain()
	}
	f.proxyDisabled = true
	return true
}

// invalidateSessions mirrors _release_session(discard=True) after a TLS
// failure: rebuilt transports for the next attempt. In-flight requests on
// other goroutines keep their old transport (Go http.Client semantics).
func (f *Fetcher) invalidateSessions() {
	if f.hc != nil {
		f.hc.InvalidateSessions()
	}
}

// requestHeaders mirrors _request_headers (stream.py:518): shared media
// profile headers, X-Device-Id only for TikTok hosts.
func (f *Fetcher) requestHeaders(rawURL string) map[string]string {
	profile := f.profile
	if profile == nil {
		profile = fingerprint.DefaultProfile()
	}
	headers := profile.HeadersFor(fingerprint.KindMedia, rawURL, f.referer)
	if f.deviceID != "" && fingerprint.IsTikTokHost(rawURL) {
		headers["X-Device-Id"] = f.deviceID
	}
	return headers
}

// applyCookies attaches the Fetcher cookies only to *.tiktok.com hosts,
// matching Python's domain-scoped (.tiktok.com) session jar.
func (f *Fetcher) applyCookies(req *http.Request) {
	if len(f.cookies) == 0 {
		return
	}
	if !fingerprint.IsTikTokHost(req.URL.String()) {
		return
	}
	if f.hc != nil && f.plainOverride == nil {
		f.hc.ApplyCookies(req)
		return
	}
	parts := make([]string, 0, len(f.cookies))
	for _, cp := range f.cookies {
		parts = append(parts, cp.Name+"="+cp.Value)
	}
	req.Header.Set("Cookie", strings.Join(parts, "; "))
}

// makeRequest builds one GET with media headers and scoped cookies.
func (f *Fetcher) makeRequest(ctx context.Context, rawURL string, headers map[string]string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	f.applyCookies(req)
	return req, nil
}

// doGet performs a single GET (no redirect following) on the current
// client. Redirect handling lives in safeGet so every hop is re-validated.
func (f *Fetcher) doGet(ctx context.Context, rawURL string, headers map[string]string) (*http.Response, error) {
	client := *f.httpClient()
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	req, err := f.makeRequest(ctx, rawURL, headers)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		// Python _safe_get: a transport failure through a configured
		// proxy is retried once directly.
		if f.clearProxyForDirectRetry() {
			retry := *f.httpClient()
			retry.CheckRedirect = func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			}
			req2, rerr := f.makeRequest(ctx, rawURL, headers)
			if rerr != nil {
				return nil, rerr
			}
			return retry.Do(req2)
		}
		return nil, err
	}
	return resp, nil
}

// safeGet mirrors _safe_get (stream.py:295): redirects are followed
// manually for at most _MAX_REDIRECTS hops, re-validating each hop with
// Allowed when validate is set. It returns the response and the final URL
// after redirects (relative playlist references resolve against it).
func (f *Fetcher) safeGet(ctx context.Context, rawURL string, validate bool, headers map[string]string) (*http.Response, string, error) {
	if validate && !allowedChecker(rawURL) {
		return nil, "", errDisallowedURL
	}
	current := rawURL
	for hop := 0; hop <= maxRedirects; hop++ {
		resp, err := f.doGet(ctx, current, headers)
		if err != nil {
			return nil, "", err
		}
		status := resp.StatusCode
		if status < 300 || status >= 400 {
			return resp, current, nil
		}
		location := resp.Header.Get("Location")
		if location == "" {
			return resp, current, nil
		}
		resp.Body.Close()
		if hop == maxRedirects {
			return nil, "", errTooManyRedirects
		}
		next := resolveURL(current, location)
		if validate && !allowedChecker(next) {
			return nil, "", errDisallowedRedirect
		}
		current = next
	}
	return nil, "", errTooManyRedirects
}

// resolveURL is urllib.parse.urljoin (RFC 3986 reference resolution).
func resolveURL(baseStr, ref string) string {
	base, err := url.Parse(baseStr)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return base.ResolveReference(r).String()
}
