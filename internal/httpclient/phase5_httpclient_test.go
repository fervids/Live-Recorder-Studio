package httpclient

// Phase 5 ports from tests/test_http_humanize.py ClientHeaderTests,
// tests/test_fix_http.py (cookie scoping, redaction, close idempotence)
// and tests/test_tiktok_api.py TransportClassifierTests (Go-adapted).

import (
	cryptotls "crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
)

var phase5Cookies = []CookiePair{
	{Name: "sessionid", Value: "SECRET_SESSION"},
	{Name: "sessionid_ss", Value: "SECRET_SESSION_SS"},
	{Name: "msToken", Value: "SECRET_MS_TOKEN"},
}

const phase5DeviceID = "12345678901234567890"

func phase5TestClient(t *testing.T, cookies []CookiePair) *Client {
	t.Helper()
	c := NewClient("", cookies, phase5DeviceID, fingerprint.DefaultProfile(), pacing.NewDefaultPacer(), 10, 30)
	t.Cleanup(c.Close)
	return c
}

func phase5LowerBlob(headers map[string]string) string {
	parts := []string{}
	for k, v := range headers {
		parts = append(parts, strings.ToLower(k)+"="+strings.ToLower(v))
	}
	return strings.Join(parts, " ")
}

// test_third_party_headers_never_leak_cookies_hints_or_device
func TestPhase5ThirdPartyHeadersNoLeak(t *testing.T) {
	c := phase5TestClient(t, phase5Cookies)
	cases := []struct{ kind, url string }{
		{fingerprint.KindAPI, "https://tikrec.com/api/room?id=1"},
		{fingerprint.KindAPI, "https://tiktok.eulerstream.com/api/room?id=1"},
		{fingerprint.KindMedia, "https://v16-default.tiktokcdn.com/video.flv"},
	}
	for _, tc := range cases {
		blob := phase5LowerBlob(c.HeadersFor(tc.kind, tc.url, ""))
		for _, secret := range []string{"secret_session", "secret_session_ss", "secret_ms_token", phase5DeviceID} {
			if strings.Contains(blob, secret) {
				t.Errorf("%s %s leaked %q: %s", tc.kind, tc.url, secret, blob)
			}
		}
		for _, banned := range []string{"sec-ch-ua", "x-device-id"} {
			if strings.Contains(blob, banned) {
				t.Errorf("%s %s leaked %q: %s", tc.kind, tc.url, banned, blob)
			}
		}
	}
}

// test_tiktok_headers_keep_cookies_hints_and_device
// test_real_jar_cookies_are_scoped_to_tiktok + no_domainless_fallback_for_minimal_jars
func TestPhase5TikTokHeadersKeepHintsAndScopedCookies(t *testing.T) {
	c := phase5TestClient(t, phase5Cookies)
	const url = "https://www.tiktok.com/@creator/live"
	headers := c.HeadersFor(fingerprint.KindNav, url, "")
	blob := phase5LowerBlob(headers)
	if !strings.Contains(blob, "sec-ch-ua") {
		t.Errorf("tiktok nav headers missing client hints: %s", blob)
	}
	if got := headers["X-Device-Id"]; got != phase5DeviceID {
		t.Errorf("X-Device-Id = %q, want the device id on first-party nav", got)
	}

	req := httptest.NewRequest("GET", url, nil)
	c.ApplyCookies(req)
	if cookie := req.Header.Get("Cookie"); !strings.Contains(cookie, "sessionid=SECRET_SESSION") {
		t.Errorf("tiktok request Cookie = %q, want session cookie attached", cookie)
	}

	thirdParty := httptest.NewRequest("GET", "https://v16-default.tiktokcdn.com/video.flv", nil)
	c.ApplyCookies(thirdParty)
	if cookie := thirdParty.Header.Get("Cookie"); cookie != "" {
		t.Errorf("third-party request Cookie = %q, want no cookies scoped off TikTok", cookie)
	}

	// Minimal (empty) jar: nothing is invented for any host.
	empty := phase5TestClient(t, nil)
	req2 := httptest.NewRequest("GET", url, nil)
	empty.ApplyCookies(req2)
	if cookie := req2.Header.Get("Cookie"); cookie != "" {
		t.Errorf("empty-jar tiktok Cookie = %q, want none (no domainless fallback)", cookie)
	}
}

// test_proxy_credentials_are_never_logged / test_cookie_values_are_never_logged (redact seam)
func TestPhase5RedactStripsCredentials(t *testing.T) {
	raw := "failed http://proxy-user:harbor-secret@proxy.local:8080/p?x=1 token=abc"
	out := Redact(raw)
	if strings.Contains(out, "harbor-secret") || strings.Contains(out, "proxy-user") {
		t.Errorf("Redact leaked proxy credentials: %q", out)
	}
	if !strings.Contains(out, "***@") {
		t.Errorf("Redact output = %q, want ***@ masking", out)
	}
	bare := Redact("connect user:bare-secret@10.0.0.1 failed")
	if strings.Contains(bare, "bare-secret") {
		t.Errorf("Redact leaked bare userinfo: %q", bare)
	}
}

// test_close_is_idempotent_and_does_not_double_close_aliases (Go shape)
func TestPhase5CloseIdempotent(t *testing.T) {
	c := NewClient("", nil, phase5DeviceID, fingerprint.DefaultProfile(), pacing.NewDefaultPacer(), 10, 30)
	c.Close()
	c.Close() // must not panic or double-close
}

type phase5TimeoutError struct{}

func (phase5TimeoutError) Error() string   { return "i/o timeout" }
func (phase5TimeoutError) Timeout() bool   { return true }
func (phase5TimeoutError) Temporary() bool { return true }

type phase5WrapErr struct{ err error }

func (w phase5WrapErr) Error() string { return "wrapped: " + w.err.Error() }
func (w phase5WrapErr) Unwrap() error { return w.err }

// test_classifies_tls_transport_errors_and_chained_causes /
// test_does_not_classify_disk_or_configuration_errors (Go adaptation:
// genuine crypto/tls types, net.Error timeouts, EOF, ECONNRESET chains;
// plain disk/config errors stay non-transient).
func TestPhase5IsTransientTransportErrorTable(t *testing.T) {
	transient := map[string]error{
		"tls record header":   &cryptotls.RecordHeaderError{},
		"wrapped tls record":  phase5WrapErr{err: &cryptotls.RecordHeaderError{}},
		"timeout net error":   phase5TimeoutError{},
		"eof":                 io.EOF,
		"wrapped unexpected":  fmt.Errorf("read: %w", io.ErrUnexpectedEOF),
		"connection reset":    &net.OpError{Op: "dial", Err: errors.New("connection reset by peer")},
		"url error reset":     &url.Error{Op: "Get", URL: "https://cdn/x.flv", Err: errors.New("connection reset by peer")},
		"wrapped url timeout": &url.Error{Op: "Get", URL: "https://cdn/x.flv", Err: phase5TimeoutError{}},
	}
	for name, err := range transient {
		if !IsTransientTransportError(err) {
			t.Errorf("%s: IsTransientTransportError = false, want true (%v)", name, err)
		}
	}
	nonTransient := map[string]error{
		"disk full":   errors.New("no space left on device"),
		"bad config":  errors.New("bad"),
		"invalid url": errors.New("nope"),
		"plain text":  errors.New("connection reset by peer"), // text alone, no net/url wrapper
	}
	for name, err := range nonTransient {
		if IsTransientTransportError(err) {
			t.Errorf("%s: IsTransientTransportError = true, want false (%v)", name, err)
		}
	}
	if IsTransientTransportError(nil) {
		t.Error("nil error classified transient")
	}
}

var _ = http.MethodGet
