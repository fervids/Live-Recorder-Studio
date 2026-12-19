// Package platform defines the seam that lets Live-Recorder-Studio support
// more than one live-streaming platform. Each platform implements Provider;
// the TikTok implementation lives in internal/platforms/tiktok and is the
// reference. Capture/recording/storage remain platform-agnostic.
package platform

import (
	"context"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
)

// ResolveContext carries the per-account runtime inputs a provider needs to
// resolve liveness + streams. It mirrors what State.checkoutAPI builds.
type ResolveContext struct {
	Ctx      context.Context
	Cookies  []httpclient.CookiePair
	DeviceID string
	Proxy    string
	TimeoutS float64
}

// Provider is implemented by every supported live platform.
type Provider interface {
	// ID is the stable, lowercase platform key stored on accounts
	// (for example "tiktok").
	ID() string
	// DisplayName is the human-facing label.
	DisplayName() string
	// ParseInput turns a user-typed handle/URL into a canonical
	// (username, liveURL). Returns ok=false if it does not recognise input.
	ParseInput(raw string) (username, liveURL string, ok bool)
	// Resolve returns liveness + stream URLs for one account.
	Resolve(rc ResolveContext, username, liveURL, roomID string) (liveinfo.Info, error)
	// Referer is the platform origin used for avatar/media requests.
	Referer() string
	// Warm performs any one-time warm-up (no-op for platforms that need none).
	Warm(rc ResolveContext)
	// CheckCookies actively probes the stored session. Returns one of
	// "ok", "expired", "blocked", or "unknown".
	CheckCookies(rc ResolveContext) (string, error)
}

var registry = map[string]Provider{}

// Register adds a provider to the global registry. Safe to call from init().
func Register(p Provider) {
	if p == nil {
		return
	}
	registry[p.ID()] = p
}

// Get returns the provider for id, or nil if unknown.
func Get(id string) Provider {
	if id == "" {
		id = "tiktok"
	}
	if p, ok := registry[id]; ok {
		return p
	}
	return registry["tiktok"]
}

// All returns all registered providers (stable-ish: tiktok first).
func All() []Provider {
	out := make([]Provider, 0, len(registry))
	if p, ok := registry["tiktok"]; ok {
		out = append(out, p)
	}
	for id, p := range registry {
		if id == "tiktok" {
			continue
		}
		out = append(out, p)
	}
	return out
}

// Detect picks the provider that recognises raw input and parses it.
// Specific providers are tried before the tiktok default so that a
// tiktok-shaped bare username does not shadow a recognised URL.
func Detect(raw string) (Provider, string, string, bool) {
	for _, p := range All() {
		if p.ID() == "tiktok" {
			continue
		}
		if u, l, ok := p.ParseInput(raw); ok {
			return p, u, l, true
		}
	}
	if p := Get("tiktok"); p != nil {
		if u, l, ok := p.ParseInput(raw); ok {
			return p, u, l, true
		}
	}
	return Get("tiktok"), "", "", false
}
