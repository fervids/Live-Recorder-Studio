package kickplatform

import (
	"context"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/platform"
)

// KickProvider implements platform.Provider for Kick.com.
type KickProvider struct{}

func (KickProvider) ID() string          { return "kick" }
func (KickProvider) DisplayName() string { return "Kick" }
func (KickProvider) Referer() string     { return "https://kick.com/" }

func (KickProvider) ParseInput(raw string) (string, string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", "", false
	}
	// Bare username (kick slugs are alphanumeric-ish).
	if !strings.Contains(v, "/") && !strings.Contains(v, " ") && !strings.HasPrefix(strings.ToLower(v), "http") {
		if isKickSlug(v) {
			return v, "", true
		}
		// Accept any simple token as a kick username when prefixed? No—
		// only accept if it looks like a slug. Bare tokens default to tiktok.
		return "", "", false
	}
	// URL form.
	low := strings.ToLower(v)
	if strings.Contains(low, "kick.com/") {
		// extract slug
		idx := strings.Index(low, "kick.com/")
		rest := v[idx+len("kick.com/"):]
		rest = strings.SplitN(rest, "/", 2)[0]
		rest = strings.SplitN(rest, "?", 2)[0]
		rest = strings.SplitN(rest, "#", 2)[0]
		if isKickSlug(rest) {
			u := v
			if !strings.HasPrefix(strings.ToLower(u), "http") {
				u = "https://" + u
			}
			return rest, u, true
		}
	}
	return "", "", false
}

func isKickSlug(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !( (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' ) {
			return false
		}
	}
	return true
}

func (KickProvider) Resolve(rc platform.ResolveContext, username, liveURL, roomID string) (liveinfo.Info, error) {
	slug := username
	if slug == "" && liveURL != "" {
		provider := KickProvider{}
		if p, _, ok := provider.ParseInput(liveURL); ok && p != "" {
			slug = p
		}
	}
	if slug == "" {
		return liveinfo.Info{IsUnknown: true, Error: "could not resolve kick channel"}, nil
	}
	return FetchChannel(context.Background(), slug, rc.Proxy)
}

func (KickProvider) Warm(rc platform.ResolveContext) {}

func (KickProvider) CheckCookies(rc platform.ResolveContext) (string, error) { return "ok", nil }

func init() {
	platform.Register(KickProvider{})
}
