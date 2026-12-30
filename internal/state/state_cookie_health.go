package state

import (
	"context"
	"fmt"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/platform"
)

const (
	cookieRecheckS = 6 * 3600.0 // after a clear answer
	cookieRetryS   = 1800.0     // after a blocked or failed probe
)

type cookieVerdict struct {
	status string // "ok", "expired", or "" while no probe has been conclusive
	nextAt float64
}

func (p CookieProfile) loginSession() string {
	if sid := p.SessionID(); sid != "" {
		return sid
	}
	sid, _ := p.Cookies["sessionid_ss"].(string)
	return sid
}

// cookieHealthLoop finds logins TikTok has ended. Live checks cannot: with a
// dead session TikTok just reports creators as offline.
func (s *State) cookieHealthLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-s.shutdownCh:
			return
		case <-ticker.C:
			func() {
				defer func() { _ = recover() }()
				s.checkCookieSessions(epochNow())
			}()
		}
	}
}

// checkCookieSessions probes each login in use when it is due, alerts once
// when one has expired, and updates the badge on its accounts. Verdicts are
// keyed by session, so changed cookies are probed on the next pass.
func (s *State) checkCookieSessions(now float64) {
	profiles := ReadCookieProfiles(s.cookiesPath)
	byAccount := map[string]int{}
	if len(profiles) > 0 {
		s.mu.Lock()
		for key, acc := range s.accounts {
			idx := int64(0)
			if acc.CookieProfile != nil && *acc.CookieProfile > 0 {
				idx = *acc.CookieProfile % int64(len(profiles))
			}
			byAccount[key] = int(idx)
		}
		s.mu.Unlock()
	}

	status := map[int]string{}
	for _, idx := range byAccount {
		if _, done := status[idx]; done {
			continue
		}
		p := profiles[idx]
		session := p.loginSession()
		if session == "" {
			status[idx] = ""
			continue
		}
		s.mu.Lock()
		verdict := s.cookieHealth[session]
		s.mu.Unlock()
		if now >= verdict.nextAt {
			probed, _ := s.probeCookies(platform.Get("tiktok"), httpclient.CookiesFromAny(p.Cookies), p.DeviceID)
			var newlyExpired bool
			verdict, newlyExpired = s.noteCookieVerdict(session, probed, now)
			if newlyExpired {
				s.alertCookiesExpired(p.Name)
			}
		}
		status[idx] = verdict.status
	}

	changed := false
	s.mu.Lock()
	for key, acc := range s.accounts {
		want := ""
		if idx, ok := byAccount[key]; ok {
			want = status[idx]
		}
		if (want == "expired") != (acc.CookieStatus == "expired") {
			acc.CookieStatus = want
			acc.CookieCheckedAt = now
			changed = true
		}
	}
	s.mu.Unlock()
	if changed {
		s.broadcastAccounts()
	}
}

func (s *State) probeCookies(provider platform.Provider, cookies []httpclient.CookiePair, deviceID string) (string, error) {
	if s.cookieProbeOverride != nil {
		return s.cookieProbeOverride(cookies), nil
	}
	return provider.CheckCookies(platform.ResolveContext{
		Ctx:      context.Background(),
		Cookies:  cookies,
		DeviceID: deviceID,
		Proxy:    s.SettingString("proxy"),
		TimeoutS: s.requestTimeoutS(),
	})
}

// noteCookieVerdict stores a probe result. An inconclusive probe keeps the
// last clear answer. newlyExpired is true only on the change to expired.
func (s *State) noteCookieVerdict(session, probed string, now float64) (v cookieVerdict, newlyExpired bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v = s.cookieHealth[session]
	if probed == "ok" || probed == "expired" {
		newlyExpired = probed == "expired" && v.status != "expired"
		v = cookieVerdict{status: probed, nextAt: now + cookieRecheckS}
	} else {
		v.nextAt = now + cookieRetryS
	}
	s.cookieHealth[session] = v
	return v, newlyExpired
}

func (s *State) alertCookiesExpired(profileName string) {
	const title = "TikTok login expired"
	message := fmt.Sprintf("Cookie profile %q is signed out. Live creators may look offline until you log in again on the Cookies page.", profileName)
	s.Log("warn", message)
	s.notify(title, message, "error", "notify_on_error")
	s.Broadcast("cookie_notification", map[string]any{"title": title, "message": message})
}
