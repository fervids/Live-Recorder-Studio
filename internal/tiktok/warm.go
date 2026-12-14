package tiktok

import (
	"context"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
)

// WarmForYou lands one navigation like a browser first visit (best-effort,
// mirrors _PacedLiveInfoFetcher._create_api warming).
func (a *API) WarmForYou(ctx context.Context) {
	_, _ = a.getBrowser(ctx, BaseURL+"/foryou", fingerprint.KindNav, "", nil, true, false)
}
