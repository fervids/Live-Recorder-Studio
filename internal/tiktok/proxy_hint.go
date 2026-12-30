package tiktok

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
)

// Fixed, data-free tip prefixed to the first qualifying error so it survives
// the recorder's short log truncation. No URLs, credentials or API data.
const proxyHintPrefix = "Tip: TikTok blocking your IP? Set Settings → Proxy URL. "

const proxyHintTransportThreshold = 3

var (
	proxyHintOnce           sync.Once
	tiktokTransportFailures atomic.Int64
)

// maybeProxyHint prefixes a one-per-session proxy hint to TikTok blocks and
// repeated transport failures when no proxy is configured. It never includes
// response bodies, URLs, cookies or credentials.
func (a *API) maybeProxyHint(err error) error {
	if err == nil || a.client == nil || strings.TrimSpace(a.client.Proxy) != "" {
		return err
	}
	blocked := false
	var rl *RateLimitedError
	if errors.As(err, &rl) && strings.HasPrefix(rl.Msg, "TikTok ") {
		blocked = true
	}
	if !blocked && httpclient.IsTransientTransportError(err) &&
		tiktokTransportFailures.Add(1) >= proxyHintTransportThreshold {
		blocked = true
	}
	if !blocked {
		return err
	}
	first := false
	proxyHintOnce.Do(func() { first = true })
	if !first {
		return err
	}
	return fmt.Errorf("%s%w", proxyHintPrefix, err)
}
