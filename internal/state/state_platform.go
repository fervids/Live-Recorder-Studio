package state

import (
	"context"
	"fmt"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/platform"
)

// PlatformList returns the registered providers with live account counts for
// the chooser and the header switcher. It is the single data source for the
// UI — no provider list is hardcoded in the frontend.
func (s *State) PlatformList() []map[string]any {
	counts := map[string]int{}
	s.mu.Lock()
	for _, acc := range s.accounts {
		counts[acc.Platform]++
	}
	s.mu.Unlock()

	out := make([]map[string]any, 0, len(platform.All()))
	for _, p := range platform.All() {
		id := p.ID()
		out = append(out, map[string]any{
			"id":            id,
			"display_name":  p.DisplayName(),
			"description":   platformDescription(id),
			"account_count": counts[id],
			"capabilities": map[string]any{
				"preview": true,
				"record":  true,
				"cookies": id != "x",
			},
		})
	}
	return out
}

func platformDescription(id string) string {
	switch id {
	case "x":
		return "Record live X (Twitter) video broadcasts from a broadcast link."
	case "kick":
		return "Record live channels from Kick."
	default:
		return "Record TikTok LIVE from a creator handle or live link."
	}
}

// SetDefaultPlatform validates against the registry and persists the default.
func (s *State) SetDefaultPlatform(id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, p := range platform.All() {
		if p.ID() == id {
			s.ApplySettings(map[string]any{"default_platform": id})
			return true
		}
	}
	return false
}

// ResolveSource resolves a pasted input without creating or changing an
// account. The chooser uses it to show a live preview and state before the
// user decides what to do.
func (s *State) ResolveSource(ctx context.Context, input string) (platform.Provider, liveinfo.Info, error) {
	provider, username, liveURL, ok := platform.Detect(input)
	if provider == nil {
		provider = platform.Get("tiktok")
	}
	if (!ok || (username == "" && liveURL == "")) && provider.ID() == "tiktok" {
		username, liveURL = ParseInput(input)
	}
	if username == "" && liveURL == "" {
		return provider, liveinfo.Info{}, fmt.Errorf("unrecognised input")
	}
	if username != "" && !strings.Contains(username, "_") {
		// Do not rewrite provider-prefixed keys such as x_<id>.
		username = SanitizeUsername(username)
	}
	if username == "" && liveURL == "" {
		return provider, liveinfo.Info{}, fmt.Errorf("unrecognised input")
	}

	cookies, deviceID := s.cookieProfile(nil)
	timeout := toFloatLoose(s.Setting("request_timeout_s"), 20)
	if timeout <= 0 {
		timeout = 20
	}
	rc := platform.ResolveContext{
		Ctx:      ctx,
		Cookies:  cookies,
		DeviceID: deviceID,
		Proxy:    s.SettingString("proxy"),
		TimeoutS: timeout,
	}
	info, err := provider.Resolve(rc, username, liveURL, "")
	return provider, info, err
}
