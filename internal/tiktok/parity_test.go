package tiktok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
)

func roomStatusJSON(status any) string {
	b, _ := json.Marshal(map[string]any{
		"status_code": 0,
		"data": map[string]any{
			"status": status,
			"stream_url": map[string]any{
				"flv_pull_url": map[string]any{"FULL_HD1": "https://cdn.example/live.flv"},
			},
		},
	})
	return string(b)
}

func parityTestAPI(t *testing.T) *API {
	t.Helper()
	pacing.ResetGlobalGuardForTest()
	return rateLimitTestAPI(t, nil, nil)
}

func withWebcastServer(t *testing.T, body string) *API {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	prev := WebcastURL
	WebcastURL = srv.URL
	t.Cleanup(func() { WebcastURL = prev })
	return parityTestAPI(t)
}

func TestActiveRoomStatus(t *testing.T) {
	for _, v := range []any{"2", "2.0", float64(2), "3", "3.0", float64(3), 3} {
		if !activeRoomStatus(v) {
			t.Errorf("activeRoomStatus(%v (%T)) = false, want true", v, v)
		}
	}
	for _, v := range []any{"4", "4.0", float64(4), "1", float64(0), "", nil} {
		if activeRoomStatus(v) {
			t.Errorf("activeRoomStatus(%v (%T)) = true, want false", v, v)
		}
	}
}

func TestResolveStreamAndGetLiveURLsPausedStatus(t *testing.T) {
	cases := []struct {
		status any
		alive  bool
	}{
		{"2", true},
		{2.0, true},
		{"3", true},
		{3.0, true},
		{"4", false},
		{4.0, false},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			api := withWebcastServer(t, roomStatusJSON(tc.status))
			alive, _, streams, err := api.ResolveStream(context.Background(), "12345", "creator")
			if err != nil {
				t.Fatalf("ResolveStream: %v", err)
			}
			if alive != tc.alive {
				t.Errorf("alive = %v, want %v", alive, tc.alive)
			}
			if tc.alive && len(streams) == 0 {
				t.Errorf("streams = empty for active status %v", tc.status)
			}
			if !tc.alive && len(streams) != 0 {
				t.Errorf("streams = %+v for inactive status %v, want none", streams, tc.status)
			}
			urls, err := api.GetLiveURLs(context.Background(), "12345", "creator")
			if tc.alive {
				if err != nil || len(urls) == 0 {
					t.Errorf("GetLiveURLs = %v, %v; want stream URLs", urls, err)
				}
			} else {
				var ule *UserLiveError
				if !errors.As(err, &ule) || ule.Msg != MsgNotCurrentlyLive {
					t.Errorf("GetLiveURLs err = %v, want %q", err, MsgNotCurrentlyLive)
				}
			}
		})
	}
}

func TestRoomCheckNonJSON200IsTransient(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		challenge bool
	}{
		{"plain non-JSON", "not-json", false},
		{"empty", "", false},
		{"truncated JSON", `{"status_code":0,"data":`, false},
		{"JSON array", `[]`, false},
		{"HTML captcha", `<html><body>captcha please wait</body></html>`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := withWebcastServer(t, tc.body)
			_, _, _, err := api.ResolveStream(context.Background(), "12345", "creator")
			if err == nil {
				t.Fatal("ResolveStream err = nil, want an error")
			}
			if !RoomCheckIsUnknown(err) {
				t.Errorf("RoomCheckIsUnknown(%v) = false, want true", err)
			}
			var decErr *decodeError
			var rl *RateLimitedError
			if tc.challenge {
				if !errors.As(err, &rl) {
					t.Errorf("HTML/captcha err = %T (%v), want RateLimitedError", err, err)
				}
				if errors.As(err, &decErr) {
					t.Errorf("HTML/captcha was misclassified as decodeError")
				}
				if httpclient.IsTransientTransportError(err) {
					t.Errorf("challenge must not be a transient transport error")
				}
			} else {
				if !errors.As(err, &decErr) {
					t.Errorf("non-JSON err = %T (%v), want decodeError", err, err)
				}
				if !httpclient.IsTransientTransportError(err) {
					t.Errorf("decodeError must be transient for room-check callers")
				}
			}
		})
	}
}

func TestTikrecSignedURLRetriesTransientThenSucceeds(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "upstream down")
			return
		}
		_, _ = io.WriteString(w, `{"signed_path":"/@creator/live/?signed=1"}`)
	}))
	defer srv.Close()
	prev := TikrecAPI
	TikrecAPI = srv.URL
	defer func() { TikrecAPI = prev }()

	api := parityTestAPI(t)
	var sleeps []float64
	api.sleepFn = func(s float64) { sleeps = append(sleeps, s) }
	got, err := api.tikrecSignedURL(context.Background(), "creator")
	if err != nil {
		t.Fatalf("tikrecSignedURL: %v, want retry then success", err)
	}
	if want := BaseURL + "/@creator/live/?signed=1"; got != want {
		t.Errorf("signed URL = %q, want %q", got, want)
	}
	if requests != 3 {
		t.Errorf("TikRec requests = %d, want 3", requests)
	}
	has := func(v float64) bool {
		for _, s := range sleeps {
			if s == v {
				return true
			}
		}
		return false
	}
	if !has(1) || !has(2) {
		t.Errorf("backoff sleeps = %v, want 1s and 2s", sleeps)
	}
}

func TestTikrecSignedURLNoRetryOnNonTransient(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	prev := TikrecAPI
	TikrecAPI = srv.URL
	defer func() {
		TikrecAPI = prev
		pacing.ResetGlobalGuardForTest()
	}()

	api := parityTestAPI(t)
	var sleeps []float64
	api.sleepFn = func(s float64) { sleeps = append(sleeps, s) }
	_, err := api.tikrecSignedURL(context.Background(), "creator")
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("tikrecSignedURL err = %T (%v), want RateLimitedError", err, err)
	}
	if requests != 1 {
		t.Errorf("TikRec requests = %d, want 1 (no retry on 429)", requests)
	}
	for _, s := range sleeps {
		if s == 1 || s == 2 {
			t.Errorf("unexpected TikRec backoff sleep %v on 429", s)
		}
	}

	pacing.ResetGlobalGuardForTest()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, cerr := api.tikrecSignedURL(ctx, "creator")
	if !errors.Is(cerr, context.Canceled) {
		t.Errorf("canceled err = %v, want context.Canceled", cerr)
	}
	if requests != 1 {
		t.Errorf("canceled context triggered %d extra requests", requests-1)
	}
}

func TestProxyHintOnceAndRedactionSafe(t *testing.T) {
	proxyHintOnce = sync.Once{}
	tiktokTransportFailures.Store(0)
	api := &API{client: &httpclient.Client{Proxy: "http://user:secret@proxy.local:8080"}}
	blocked := &RateLimitedError{Msg: "TikTok refused the request (HTTP 403)."}
	if got := api.maybeProxyHint(blocked); got != blocked {
		t.Errorf("configured proxy must suppress hint, got %v", got)
	}

	noProxy := &API{client: &httpclient.Client{}}
	for i := 0; i < proxyHintTransportThreshold-1; i++ {
		transient := fmt.Errorf("wrap: %w", httpclient.ErrTransientResponse)
		if got := noProxy.maybeProxyHint(transient); got != transient {
			t.Errorf("hint shown after %d transport failures", i+1)
		}
	}
	tiktokErr := fmt.Errorf("Get: %w", httpclient.ErrTransientResponse)
	withHint := noProxy.maybeProxyHint(tiktokErr)
	if withHint == nil || !strings.Contains(withHint.Error(), "Settings → Proxy URL") {
		t.Fatalf("expected proxy hint, got %v", withHint)
	}
	if !errors.Is(withHint, httpclient.ErrTransientResponse) {
		t.Errorf("hint must preserve the wrapped error chain")
	}
	for _, leak := range []string{"secret", "proxy.local", "http://", "cookie", "token"} {
		if strings.Contains(withHint.Error(), leak) {
			t.Errorf("hint leaked sensitive text %q", leak)
		}
	}
	// Second qualifying error must not repeat the hint.
	if got := noProxy.maybeProxyHint(blocked); strings.Contains(got.Error(), "Settings → Proxy URL") {
		t.Errorf("proxy hint shown more than once")
	}
}

func TestProxyHintSkipsThirdPartyThrottle(t *testing.T) {
	proxyHintOnce = sync.Once{}
	tiktokTransportFailures.Store(0)
	api := &API{client: &httpclient.Client{}}
	err := &RateLimitedError{Msg: "tikrec signing service is throttling requests."}
	if got := api.maybeProxyHint(err); got != err {
		t.Errorf("third-party throttle should not emit proxy hint: %v", got)
	}
}

func TestProxyHintShownThroughGetBrowserOnTikTokBlock(t *testing.T) {
	proxyHintOnce = sync.Once{}
	tiktokTransportFailures.Store(0)
	api := withWebcastServer(t, `<html><body>captcha please wait</body></html>`)
	_, err := api.getBrowser(context.Background(), WebcastURL+"/webcast/room/info/?aid=1988", fingerprint.KindXHR, "", nil, true, true)
	if err == nil {
		t.Fatal("expected an error on captcha response")
	}
	if !strings.Contains(err.Error(), "Settings → Proxy URL") {
		t.Errorf("captcha error missing one-time proxy hint: %v", err)
	}
	// Recorder room-check logs truncate error text at 80 chars.
	logged := "Room check throttled (" + err.Error()
	if len(logged) > 80 {
		logged = logged[:80]
	}
	if !strings.Contains(logged, "Settings → Proxy URL") {
		t.Errorf("proxy hint lost in truncated room-check log: %q", logged)
	}
}
