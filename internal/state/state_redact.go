package state

import (
	"regexp"
	"sort"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
)

// urlTokenRe matches scheme-bearing URLs (including signed CDN URLs and their
// query strings) so they can be replaced wholesale before logging or notifying.
var urlTokenRe = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://[^\s<>"']+`)

// scrubText removes secrets and signed URLs from recorder error/log text before
// it reaches State.Log, notifications, or telemetry. Callers must not hold s.mu
// (settings snapshot is taken here).
func (s *State) scrubText(text string) string {
	if text == "" {
		return text
	}
	secrets := s.CookieSecrets()
	if snap := s.SettingsSnapshot(); snap != nil {
		for _, k := range []string{"proxy", "webhook_url", "euler_api_key"} {
			if v, ok := snap[k].(string); ok && v != "" {
				secrets = append(secrets, v)
			}
		}
	}
	seen := map[string]bool{}
	uniq := secrets[:0]
	for _, sec := range secrets {
		if sec != "" && !seen[sec] {
			seen[sec] = true
			uniq = append(uniq, sec)
		}
	}
	sort.Slice(uniq, func(i, j int) bool { return len(uniq[i]) > len(uniq[j]) })
	for _, sec := range uniq {
		text = strings.ReplaceAll(text, sec, "<redacted>")
	}
	return urlTokenRe.ReplaceAllString(httpclient.Redact(text), "<url>")
}
