package tiktok

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
)

func TestProbeCookiesVerdicts(t *testing.T) {
	cases := []struct {
		name, body, want string
		status           int
	}{
		{"signed in", `{"data":{"user_id":1},"message":"success"}`, "ok", 200},
		{"signed out", `{"data":{"error_code":13,"name":"session_expired"},"message":"error"}`, "expired", 200},
		{"other error", `{"data":{"name":"system_error"},"message":"error"}`, "unknown", 200},
		{"not json", `oops`, "unknown", 200},
		{"refused", `{}`, "blocked", 403},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			defer srv.Close()
			prev := accountInfoURL
			accountInfoURL = srv.URL
			defer func() { accountInfoURL = prev }()
			api := parityTestAPI(t)
			api.cookies = httpclient.CookiesFromAny(map[string]any{"sessionid": "x"})
			got, err := api.ProbeCookies(context.Background())
			if err != nil || got != c.want {
				t.Fatalf("ProbeCookies = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}
