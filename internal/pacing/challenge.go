package pacing

import "strings"

const challengeInspectBytes = 64 * 1024

// Specific WAF / bot-challenge signatures. These are distinctive enough to be
// trusted even in a large HTML document.
var challengeStrongMarkers = []string{
	"just a moment...",
	"cf-browser-verification",
	"cf_chl_opt",
	"checking your browser before accessing",
	"attention required! | cloudflare",
	"verify you are human",
	"please complete the security check",
	"are you a robot",
	"slide to verify",
	"ddos-guard",
	"incapsula incident",
	"verify_center",
	"captcha-verify",
	"<title>captcha",
}

// Generic markers used only on small HTML documents (normal TikTok live pages
// embed "captcha"/"verify" strings in their JSON config, so a single word is
// not enough).
var challengeWeakMarkers = []string{
	"captcha", "challenge", "verify", "verification", "access denied",
	"blocked", "rate limit", "please wait", "security check",
}

// LooksLikeHTML reports whether a response body begins with an HTML document.
func LooksLikeHTML(body []byte) bool {
	trimmed := strings.TrimLeft(strings.ToLower(string(body[:min(len(body), 2048)])), " \t\r\n")
	return strings.HasPrefix(trimmed, "<!doctype html") ||
		strings.HasPrefix(trimmed, "<html") ||
		strings.HasPrefix(trimmed, "<head") ||
		strings.Contains(trimmed, "<html")
}

// IsChallengeBody detects WAF / captcha / bot-challenge HTML returned instead
// of a normal API response or live page. Conservative by design: it requires
// either a distinctive WAF signature or a short HTML document containing at
// least two generic challenge words.
func IsChallengeBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	head := body
	if len(head) > challengeInspectBytes {
		head = head[:challengeInspectBytes]
	}
	low := strings.ToLower(string(head))
	for _, marker := range challengeStrongMarkers {
		if strings.Contains(low, marker) {
			return true
		}
	}
	if !LooksLikeHTML(head) || len(body) > 32*1024 {
		return false
	}
	hits := 0
	for _, marker := range challengeWeakMarkers {
		if strings.Contains(low, marker) {
			hits++
			if hits >= 2 {
				return true
			}
		}
	}
	return false
}
