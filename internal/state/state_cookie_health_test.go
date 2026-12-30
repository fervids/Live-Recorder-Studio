package state

import (
	"os"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
)

func TestCookieSessionExpiryAlertsOnceAndClears(t *testing.T) {
	s := newTestState(t, nil)
	writeCookies := func(session string) {
		t.Helper()
		if err := os.WriteFile(s.cookiesPath, []byte(`{"name":"main","cookies":{"sessionid":"`+session+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	verdict, probes := "ok", 0
	s.cookieProbeOverride = func([]httpclient.CookiePair) string { probes++; return verdict }
	s.fetchOverride = func(username, _, _ string) liveinfo.Info { return liveinfo.Info{Username: username} }
	events := make(chan map[string]any, 100)
	s.mu.Lock()
	s.subscribers[events] = struct{}{}
	s.mu.Unlock()
	alerts := func() (n int) {
		for {
			select {
			case msg := <-events:
				if msg["type"] == "cookie_notification" {
					n++
				}
			default:
				return n
			}
		}
	}
	step := func(name string, now float64, wantProbes, wantAlerts int, wantExpired bool) {
		t.Helper()
		s.checkCookieSessions(now)
		got := s.PublicAccount("alice")["cookie_status"] == "expired"
		if a := alerts(); probes != wantProbes || a != wantAlerts || got != wantExpired {
			t.Fatalf("%s: probes=%d alerts=%d expired=%v, want %d %d %v", name, probes, a, got, wantProbes, wantAlerts, wantExpired)
		}
	}
	s.AddAccount("alice")
	writeCookies("one")

	step("healthy", 1000, 1, 0, false)
	verdict = "expired"
	step("not due yet", 1060, 1, 0, false)
	step("expired", 1000+cookieRecheckS, 2, 1, true)

	// An offline result without an error must not mark dead cookies as fine.
	if _, err := s.CheckAccount("alice", false); err != nil {
		t.Fatal(err)
	}
	step("still expired, no second alert", 1000+2*cookieRecheckS, 3, 0, true)
	verdict = "blocked"
	step("blocked probe keeps the verdict", 1000+3*cookieRecheckS, 4, 0, true)

	verdict = "ok"
	writeCookies("two")
	step("new login is probed at once", 1001+3*cookieRecheckS, 5, 0, false)
	verdict = "unknown"
	writeCookies("three")
	step("failed probe never alerts", 1002+3*cookieRecheckS, 6, 0, false)
}
