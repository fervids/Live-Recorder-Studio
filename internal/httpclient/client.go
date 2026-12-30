// Package httpclient is the Go counterpart of src/http_utils/http_client.py:
// one impersonated (uTLS) session for TikTok traffic, one plain session for
// CDN/media bytes, one cookie-free session for third-party APIs. Cookies are
// scoped to *.tiktok.com and never leak to CDN or third-party hosts.
package httpclient

import (
	"bufio"
	"context"
	cryptotls "crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
	"golang.org/x/net/proxy"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
)

// CookiePair is one ordered cookie name/value.
type CookiePair struct {
	Name  string
	Value string
}

// CookiesFromAny converts a cookies map (profile JSON shape) to ordered
// pairs sorted by name for deterministic headers. Values are stringified
// like Python's str() for scalars; composite values are skipped.
func CookiesFromAny(cookies map[string]any) []CookiePair {
	if len(cookies) == 0 {
		return nil
	}
	names := make([]string, 0, len(cookies))
	for k := range cookies {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]CookiePair, 0, len(names))
	for _, name := range names {
		switch v := cookies[name].(type) {
		case string:
			out = append(out, CookiePair{name, v})
		case float64:
			if v == float64(int64(v)) {
				out = append(out, CookiePair{name, strconv.FormatInt(int64(v), 10)})
			} else {
				out = append(out, CookiePair{name, strconv.FormatFloat(v, 'g', -1, 64)})
			}
		case bool:
			if v {
				out = append(out, CookiePair{name, "True"})
			} else {
				out = append(out, CookiePair{name, "False"})
			}
		}
	}
	return out
}

var (
	userinfoRe     = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@\s]+@`)
	bareUserinfoRe = regexp.MustCompile(`(^|[^/\w])[\w.-]+:[\w.-]+@`)
)

// Redact strips proxy credentials from a string (mirror of _redact).
func Redact(text string) string {
	text = userinfoRe.ReplaceAllString(text, "$1***@")
	return bareUserinfoRe.ReplaceAllString(text, "$1***@")
}

// --- proxy probe cache (mirror _PROXY_RESULTS single-flight) ---------------

const proxyTTL = 300 * time.Second

type proxyCacheT struct {
	mu       sync.Mutex
	results  map[string]proxyResult
	inflight map[string]chan struct{}
}

type proxyResult struct {
	usable   bool
	probedAt time.Time
}

var proxyCache = &proxyCacheT{
	results:  map[string]proxyResult{},
	inflight: map[string]chan struct{}{},
}

// ResetProxyCache forgets memoised proxy probes.
func ResetProxyCache() {
	proxyCache.mu.Lock()
	proxyCache.results = map[string]proxyResult{}
	proxyCache.inflight = map[string]chan struct{}{}
	proxyCache.mu.Unlock()
}

func probeProxy(key string) bool {
	log.Printf("Testing %s...", Redact(key))
	usable := false
	proxyURL, err := url.Parse(key)
	if err == nil {
		tr := &http.Transport{
			Proxy:               http.ProxyURL(proxyURL),
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
		}
		client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
		resp, err := client.Get("https://ifconfig.me/ip")
		if err != nil {
			log.Printf("Proxy test failed (%s); continuing without proxy.", Redact(err.Error()))
		} else {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			usable = resp.StatusCode == 200
			if !usable {
				log.Printf("Proxy test returned HTTP %d; continuing without proxy.", resp.StatusCode)
			}
		}
	}
	return usable
}

// checkProxyUsable mirrors check_proxy (memoised, single-flight).
func checkProxyUsable(key string) bool {
	proxyCache.mu.Lock()
	cached, ok := proxyCache.results[key]
	fresh := ok && time.Since(cached.probedAt) < proxyTTL
	if fresh {
		proxyCache.mu.Unlock()
		return cached.usable
	}
	if done, flying := proxyCache.inflight[key]; flying {
		proxyCache.mu.Unlock()
		<-done
		proxyCache.mu.Lock()
		res := proxyCache.results[key].usable
		proxyCache.mu.Unlock()
		return res
	}
	done := make(chan struct{})
	proxyCache.inflight[key] = done
	proxyCache.mu.Unlock()

	usable := probeProxy(key)

	proxyCache.mu.Lock()
	proxyCache.results[key] = proxyResult{usable: usable, probedAt: time.Now()}
	delete(proxyCache.inflight, key)
	proxyCache.mu.Unlock()
	close(done)
	return usable
}

func cachedProxyUsable(key string) bool {
	proxyCache.mu.Lock()
	defer proxyCache.mu.Unlock()
	res, ok := proxyCache.results[key]
	return ok && res.usable && time.Since(res.probedAt) < proxyTTL
}

// --- dialing (direct / HTTP CONNECT / SOCKS5, then optional uTLS) -----------

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

type dialer struct {
	proxy *url.URL // nil = direct
}

func (d *dialer) dialTCP(ctx context.Context, network, addr string) (net.Conn, error) {
	direct := &net.Dialer{Timeout: 10 * time.Second}
	if d.proxy == nil {
		return direct.DialContext(ctx, network, addr)
	}
	switch strings.ToLower(d.proxy.Scheme) {
	case "socks5", "socks5h":
		var auth *proxy.Auth
		if d.proxy.User != nil {
			pw, _ := d.proxy.User.Password()
			auth = &proxy.Auth{User: d.proxy.User.Username(), Password: pw}
		}
		socksDialer, err := proxy.SOCKS5("tcp", d.proxy.Host, auth, proxy.Direct)
		if err != nil {
			return nil, err
		}
		if cd2, ok := socksDialer.(proxy.ContextDialer); ok {
			return cd2.DialContext(ctx, network, addr)
		}
		return socksDialer.Dial(network, addr)
	default: // http/https CONNECT
		proxyAddr := d.proxy.Host
		if !strings.Contains(proxyAddr, ":") {
			if strings.EqualFold(d.proxy.Scheme, "https") {
				proxyAddr += ":443"
			} else {
				proxyAddr += ":80"
			}
		}
		conn, err := direct.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, err
		}
		if strings.EqualFold(d.proxy.Scheme, "https") {
			host := d.proxy.Hostname()
			tconn := cryptotls.Client(conn, &cryptotls.Config{ServerName: host})
			if err := tconn.HandshakeContext(ctx); err != nil {
				conn.Close()
				return nil, err
			}
			conn = tconn
		}
		var req strings.Builder
		req.WriteString("CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n")
		if d.proxy.User != nil {
			pw, _ := d.proxy.User.Password()
			cred := base64.StdEncoding.EncodeToString([]byte(d.proxy.User.Username() + ":" + pw))
			req.WriteString("Proxy-Authorization: Basic " + cred + "\r\n")
		}
		req.WriteString("\r\n")
		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
		if _, err := io.WriteString(conn, req.String()); err != nil {
			conn.Close()
			return nil, err
		}
		br := bufio.NewReader(conn)
		statusLine, err := br.ReadString('\n')
		if err != nil {
			conn.Close()
			return nil, err
		}
		// Drain headers.
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				conn.Close()
				return nil, err
			}
			if line == "\r\n" || line == "\n" {
				break
			}
		}
		if !strings.Contains(statusLine, " 200") {
			conn.Close()
			return nil, fmt.Errorf("proxy CONNECT failed: %s", strings.TrimSpace(statusLine))
		}
		_ = conn.SetDeadline(time.Time{})
		if br.Buffered() > 0 {
			return &bufferedConn{Conn: conn, r: br}, nil
		}
		return conn, nil
	}
}

func (d *dialer) dialTLS(ctx context.Context, network, addr string, specFor func(host string) *utls.ClientHelloSpec) (net.Conn, error) {
	raw, err := d.dialTCP(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	host, _, _ := net.SplitHostPort(addr)
	uconn := utls.UClient(raw, &utls.Config{ServerName: host}, utls.HelloCustom)
	if err := uconn.ApplyPreset(specFor(host)); err != nil {
		raw.Close()
		return nil, err
	}
	if err := uconn.BuildHandshakeState(); err != nil {
		raw.Close()
		return nil, err
	}
	if err := uconn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return uconn, nil
}

// --- Client -------------------------------------------------------------------

// Client owns the three sessions (browser/plain/third-party).
type Client struct {
	Profile         *fingerprint.Profile
	Pacer           *pacing.Pacer
	DeviceID        string
	Cookies         []CookiePair
	Proxy           string
	ConnectTimeoutS float64
	ReadTimeoutS    float64

	proxyURL *url.URL // effective (only when probed usable)

	browserMu sync.Mutex
	browser   *http.Client
	plain     *http.Client
	third     *http.Client
	closed    bool

	// Session invalidation is single-flighted and debounced so a wave of
	// transient errors cannot rebuild every transport concurrently.
	refreshMu   sync.Mutex
	refreshing  chan struct{}
	lastRefresh time.Time
}

// NewClient mirrors HttpClient.__init__ (probes the proxy eagerly).
func NewClient(proxyStr string, cookies []CookiePair, deviceID string, profile *fingerprint.Profile, pacer *pacing.Pacer, connectTimeoutS, readTimeoutS float64) *Client {
	if profile == nil {
		profile = fingerprint.DefaultProfile()
		if deviceID != "" {
			profile.DeviceID = deviceID
		}
	} else if deviceID != "" && profile.DeviceID != deviceID {
		cp := *profile
		cp.DeviceID = deviceID
		profile = &cp
	}
	if pacer == nil {
		pacer = pacing.NewDefaultPacer()
	}
	if connectTimeoutS <= 0 {
		connectTimeoutS = 10
	}
	if readTimeoutS <= 0 {
		readTimeoutS = 30
	}
	c := &Client{
		Profile:         profile,
		Pacer:           pacer,
		DeviceID:        deviceID,
		Cookies:         cookies,
		Proxy:           proxyStr,
		ConnectTimeoutS: connectTimeoutS,
		ReadTimeoutS:    readTimeoutS,
	}
	if c.DeviceID == "" {
		c.DeviceID = profile.DeviceID
	}
	c.configureSession(true)
	return c
}

func (c *Client) tlsVersions() (uint16, uint16) {
	switch strings.ToLower(c.Profile.TLSVersion) {
	case "1.2":
		return utls.VersionTLS12, utls.VersionTLS12
	case "1.3":
		return utls.VersionTLS13, utls.VersionTLS13
	}
	return 0, 0
}

func (c *Client) effectiveProxyURL(reprobe bool) *url.URL {
	if c.Proxy == "" {
		return nil
	}
	usable := false
	if reprobe {
		usable = checkProxyUsable(c.Proxy)
	} else {
		usable = cachedProxyUsable(c.Proxy)
	}
	if !usable {
		return nil
	}
	u, err := url.Parse(c.Proxy)
	if err != nil {
		return nil
	}
	return u
}

func (c *Client) configureSession(reprobe bool) {
	c.browserMu.Lock()
	defer c.browserMu.Unlock()
	c.configureSessionLocked(reprobe)
}

// configureSessionLocked requires browserMu to be held.
func (c *Client) configureSessionLocked(reprobe bool) {
	c.closed = false
	c.proxyURL = c.effectiveProxyURL(reprobe)
	d := &dialer{proxy: c.proxyURL}
	connectTimeout := time.Duration(c.ConnectTimeoutS * float64(time.Second))
	readTimeout := time.Duration(c.ReadTimeoutS * float64(time.Second))

	tlsMin, tlsMax := c.tlsVersions()
	// Fresh spec per connection: utls extension objects (notably the ECH
	// GREASE extension, whose payload is generated once) are single-use —
	// reusing one spec across dials malforms later handshakes (observed as
	// TikTok edge "tls: internal error" on the second distinct host).
	specFor := func(host string) *utls.ClientHelloSpec {
		return chromeSpec(c.Profile.Version, c.Profile.HTTP2Enabled, tlsMin, tlsMax)
	}

	if c.Profile.HTTP2Enabled {
		c.browser = &http.Client{
			Transport: &http2.Transport{
				DialTLSContext: func(ctx context.Context, network, addr string, cfg *cryptotls.Config) (net.Conn, error) {
					return d.dialTLS(ctx, network, addr, specFor)
				},
				IdleConnTimeout: 90 * time.Second,
			},
		}
	} else {
		c.browser = &http.Client{
			Transport: &http.Transport{
				DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					return d.dialTLS(ctx, network, addr, specFor)
				},
				ForceAttemptHTTP2:     false,
				MaxIdleConns:          16,
				MaxIdleConnsPerHost:   4,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   connectTimeout,
				ResponseHeaderTimeout: readTimeout,
				ExpectContinueTimeout: 1 * time.Second,
			},
		}
	}

	plainTransport := func() *http.Transport {
		tr := &http.Transport{
			Proxy:                 nil, // dialer handles proxy uniformly
			DialContext:           d.dialTCP,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   connectTimeout,
			ResponseHeaderTimeout: readTimeout,
			ExpectContinueTimeout: 1 * time.Second,
		}
		return tr
	}
	c.plain = &http.Client{Transport: plainTransport()}
	c.third = &http.Client{Transport: plainTransport()}
}

func (c *Client) Browser() *http.Client {
	c.browserMu.Lock()
	defer c.browserMu.Unlock()
	return c.browser
}

func (c *Client) Plain() *http.Client {
	c.browserMu.Lock()
	defer c.browserMu.Unlock()
	return c.plain
}

func (c *Client) ThirdParty() *http.Client {
	c.browserMu.Lock()
	defer c.browserMu.Unlock()
	return c.third
}

const sessionRefreshDebounce = 2 * time.Second

// InvalidateSessions rebuilds transports keeping identity/cookies/proxy
// decision (mirror invalidate_sessions; no re-probe, no pacing slot spent).
// Concurrent callers share one rebuild and closely spaced calls are debounced
// so a wave of transient errors cannot trigger a RefreshSessions storm.
func (c *Client) InvalidateSessions() {
	c.refreshMu.Lock()
	if c.refreshing != nil {
		done := c.refreshing
		c.refreshMu.Unlock()
		<-done
		return
	}
	if !c.lastRefresh.IsZero() && time.Since(c.lastRefresh) < sessionRefreshDebounce {
		c.refreshMu.Unlock()
		return
	}
	done := make(chan struct{})
	c.refreshing = done
	c.refreshMu.Unlock()

	c.browserMu.Lock()
	if c.closed {
		c.browserMu.Unlock()
		c.refreshMu.Lock()
		c.refreshing = nil
		c.refreshMu.Unlock()
		close(done)
		return
	}
	oldBrowser, oldPlain, oldThird := c.browser, c.plain, c.third
	c.configureSessionLocked(false)
	c.browserMu.Unlock()
	closeIdle(oldBrowser)
	closeIdle(oldPlain)
	closeIdle(oldThird)

	c.refreshMu.Lock()
	c.lastRefresh = time.Now()
	c.refreshing = nil
	c.refreshMu.Unlock()
	close(done)
}

func closeIdle(cl *http.Client) {
	if cl == nil {
		return
	}
	if tr, ok := cl.Transport.(interface{ CloseIdleConnections() }); ok {
		tr.CloseIdleConnections()
	}
}

// Close releases all sessions once.
func (c *Client) Close() {
	c.browserMu.Lock()
	if c.closed {
		c.browserMu.Unlock()
		return
	}
	c.closed = true
	b, p, t := c.browser, c.plain, c.third
	c.browserMu.Unlock()
	closeIdle(b)
	closeIdle(p)
	closeIdle(t)
}

// HeadersFor mirrors HttpClient.headers_for (+ X-Device-Id for first-party).
func (c *Client) HeadersFor(kind, rawURL, referer string) map[string]string {
	headers := c.Profile.HeadersFor(kind, rawURL, referer)
	if (kind == fingerprint.KindNav || kind == fingerprint.KindXHR) && fingerprint.IsTikTokHost(rawURL) {
		headers["X-Device-Id"] = c.DeviceID
	}
	return headers
}

// HasCookies mirrors _has_cookies.
func (c *Client) HasCookies() bool { return len(c.Cookies) > 0 }

// ApplyCookies attaches profile cookies to a request only for TikTok hosts.
func (c *Client) ApplyCookies(req *http.Request) {
	if len(c.Cookies) == 0 {
		return
	}
	if !fingerprint.IsTikTokHost(req.URL.String()) {
		return
	}
	parts := make([]string, 0, len(c.Cookies))
	for _, cp := range c.Cookies {
		parts = append(parts, cp.Name+"="+cp.Value)
	}
	req.Header.Set("Cookie", strings.Join(parts, "; "))
}

// Pause claims the next pacing slot (mirror pause()) and layers in the
// process-wide throttle guard. Taking the max (rather than summing) avoids
// double-sleeping when both the local pacer and the shared guard were tripped
// by the same 429/403/503/challenge response; staggered guard delays prevent
// concurrent callers from waking in lockstep.
func (c *Client) Pause(context string) float64 {
	if c.Pacer == nil {
		return 0
	}
	d := c.Pacer.Reserve(context)
	if guardDelay := c.Pacer.ClaimGuardDelay(); guardDelay > d {
		d = guardDelay
	}
	if d < 0 {
		return 0
	}
	return d
}

// ThrottleRemaining returns the raw shared guard cooldown still remaining
// (0 when none is active). It must not claim a staggered slot: callers poll
// this to decide whether a cooldown has cleared, and claiming jitter on every
// poll would keep it looking active forever.
func (c *Client) ThrottleRemaining() float64 {
	if c.Pacer == nil {
		return 0
	}
	d := c.Pacer.Guard().Remaining().Seconds()
	if d < 0 {
		return 0
	}
	return d
}

// Commit re-anchors the slot (mirror commit()).
func (c *Client) Commit(context string) {
	if c.Pacer != nil {
		c.Pacer.Commit(context)
	}
}

// WSAETIMEDOUT (10060) is not syscall.ETIMEDOUT on Windows, and errno 10060
// does not satisfy syscall.Errno.Timeout() there, so net.Error.Timeout() misses it.
const windowsWSAETIMEDOUT = syscall.Errno(10060)

// ErrTransientResponse marks a malformed/empty/truncated API response that
// must be treated as transient rather than a definitive answer from TikTok.
var ErrTransientResponse = errors.New("transient non-JSON API response")

// IsTransientTransportError mirrors is_transient_transport_error.
func IsTransientTransportError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, ErrTransientResponse) {
		return true
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if isTransientLeaf(e) {
			return true
		}
	}
	return false
}

func isTransientLeaf(err error) bool {
	var tlsRec *cryptotls.RecordHeaderError
	if errors.As(err, &tlsRec) {
		return true
	}
	var alertErr cryptotls.AlertError
	if errors.As(err, &alertErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	for _, target := range []error{
		syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.ECONNABORTED,
		syscall.EPIPE, syscall.ETIMEDOUT, windowsWSAETIMEDOUT,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	msg := err.Error()
	for _, marker := range []string{
		"connection reset by peer", "connection refused", "broken pipe",
		"connection aborted", "network is unreachable", "host is unreachable",
		"wsarecv", "connection timed out", "i/o timeout",
	} {
		if strings.Contains(strings.ToLower(msg), marker) {
			// Text fallback only for OSError-like leaves; url.Error wrappers
			// also end here but their chains already matched above when real.
			var opErr *net.OpError
			if errors.As(err, &opErr) {
				return true
			}
			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				return true
			}
		}
	}
	return false
}
