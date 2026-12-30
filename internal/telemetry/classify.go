package telemetry

import (
	"regexp"
	"strings"
)

// Error classification mirroring telemetry.py classify_error /
// _error_detail exactly: kind/stage priority, detail-slug extraction
// order, and the code-only guarantee (details are codes or fixed phrases,
// never substrings of the raw message).

var errorKinds = map[string]bool{
	"ffmpeg_missing": true, "network": true, "timeout": true,
	"disk_full": true, "stream_unavailable": true, "stream_stalled": true,
	"conversion_failed": true, "live_detection_failed": true,
	"storage_failed": true, "blocked_or_challenge": true,
	"rate_limited": true, "http_error": true, "file_in_use": true,
	"permission_denied": true, "cookie_failed": true,
	"invalid_response": true, "telegram_failed": true, "other": true,
}

var errorStages = map[string]bool{
	"startup": true, "recording": true, "conversion": true,
	"preview": true, "storage": true, "app": true,
}

var errorDetailRe = regexp.MustCompile(`^[a-z0-9_-]{1,48}$`)

type errorKeywordRule struct {
	kind    string
	needles []string
}

// Priority matters: the first kind whose needles match wins.
var errorKeywords = []errorKeywordRule{
	{"ffmpeg_missing", []string{"ffmpeg was not found", "ffmpeg not found", "no such file or directory", "filenotfounderror", "winerror 2"}},
	{"disk_full", []string{"no space left", "disk full", "gb free", "not enough free", "low disk space", "out of disk"}},
	{"file_in_use", []string{"winerror 32", "being used by another process", "in use by another", "sharing violation", "file is locked", "locked by another"}},
	{"permission_denied", []string{"permission denied", "access is denied", "winerror 5", "winerror 13", "errno 13"}},
	{"rate_limited", []string{"429", "rate limit", "rate-limit", "rate_limit", "too many requests"}},
	{"blocked_or_challenge", []string{"captcha", "blocked", "challenge", "403", "waf", "country"}},
	{"cookie_failed", []string{"cookie expired", "cookies expired", "invalid cookie", "cookie invalid", "cookie profile not found", "no cookie profile", "session expired", "sessionid", "cookies are needed"}},
	{"telegram_failed", []string{"telegram upload failed", "telegram failed", "telegram upload timed out"}},
	{"conversion_failed", []string{"conversion failed", "could not optimize", "could not repair", "ffmpeg failed", "returncode", "exit code", "invalid data found", "conversion", "convert"}},
	{"stream_stalled", []string{"stream ended with no data", "ended with no data", "no data for", "returned only", "no bytes received", "stream stalled", "stalled"}},
	{"storage_failed", []string{"could not persist", "could not be saved", "saved to disk", "backup failed", "state load failed", "database", "sqlite", "check storage"}},
	{"stream_unavailable", []string{"stream unavailable", "not live", "offline", "no stream", "no live stream", "live url", "room not found", "user not found", "account not found", "stream not found", "room"}},
	{"live_detection_failed", []string{"live check", "check failed", "could not check", "resolve", "could not resolve"}},
	{"invalid_response", []string{"invalid json", "jsondecode", "malformed", "decode error", "parse error", "invalid response", "unexpected response", "empty response", "no html"}},
	{"timeout", []string{"timed out", "timeout", "timedout"}},
	{"network", []string{"curlerror", "curl error", "failed to connect", "connection refused", "connection aborted", "connection", "network", "ssl", "tls", "reset by peer", "name or service", "unreachable", "dns", "eof occurred", "broken pipe"}},
	{"http_error", []string{"http error", "client error", "server error"}},
}

var (
	httpStatusRe   = regexp.MustCompile(`\bhttp(?: error)?[:\s]*([1-5]\d\d)\b|\bstatus(?: code)?[:\s]*([1-5]\d\d)\b|\b([1-5]\d\d)\s+(?:client error|server error|forbidden|not found|too many requests|bad gateway|service unavailable|gateway timeout|unauthorized)\b`)
	winerrorRe     = regexp.MustCompile(`winerror\s*(\d+)`)
	errnoRe        = regexp.MustCompile(`errno\s*(\d+)`)
	curlCodeRe     = regexp.MustCompile(`curl[:\s]*\((\d+)\)`)
	exitCodeRe     = regexp.MustCompile(`(?:returncode|exit code|exited with code)[:\s]*(-?\d+)`)
	genericExcepRe = regexp.MustCompile(`\b([a-z]{4,24}(?:error|exception))\b`)
	// mediaNameRe spans a media file name, which may carry a live title.
	mediaNameRe = regexp.MustCompile(`(?i)[^\\/:"<>|\r\n]*\.(?:mp4|flv|jpg|json)\b`)
)

type exceptionSlug struct {
	name string
	slug string
	re   *regexp.Regexp
}

var exceptionSlugs = []exceptionSlug{}

func init() {
	for _, p := range [][2]string{
		{"permissionerror", "permission_error"},
		{"filenotfounderror", "file_not_found"},
		{"timeouterror", "timeout"},
		{"connectionerror", "connection_error"},
		{"connectionreseterror", "connection_reset"},
		{"brokenpipeerror", "broken_pipe"},
		{"httperror", "http_error"},
		{"curlerror", "curl_error"},
		{"requestserror", "requests_error"},
		{"jsondecodeerror", "json_decode_error"},
		{"calledprocesserror", "process_failed"},
		{"socketerror", "socket_error"},
		{"sslerror", "ssl_error"},
		{"gaierror", "dns_error"},
		{"oserror", "os_error"},
		{"runtimeerror", "runtime_error"},
		{"valueerror", "value_error"},
		{"keyerror", "key_error"},
		{"websocketerror", "websocket_error"},
		{"connecttimeout", "connect_timeout"},
		{"readtimeout", "read_timeout"},
	} {
		exceptionSlugs = append(exceptionSlugs, exceptionSlug{
			name: p[0], slug: p[1],
			re: regexp.MustCompile(`\b` + regexp.QuoteMeta(p[0]) + `\b`),
		})
	}
}

var errorDetailPhrases = [][2]string{
	{"stream ended with no data", "stream_ended_no_data"},
	{"ended with no data", "stream_ended_no_data"},
	{"no data for", "no_data_stall"},
	{"returned only", "short_stream"},
	{"could not optimize", "optimize_failed"},
	{"could not repair", "repair_failed"},
	{"backup failed", "backup_failed"},
	{"could not be saved", "save_failed"},
	{"telegram upload failed", "telegram_upload_failed"},
	{"conversion failed", "conversion_failed"},
	{"reset by peer", "connection_reset"},
	{"connection refused", "connection_refused"},
	{"name or service not known", "dns_lookup_failed"},
	{"could not resolve", "dns_lookup_failed"},
	{"no space left", "no_space_left"},
	{"timed out", "timed_out"},
	{"check failed", "live_check_failed"},
	{"live check", "live_check_failed"},
}

func errorDetail(text, kind string) string {
	if m := winerrorRe.FindStringSubmatch(text); m != nil {
		return "winerror_" + m[1]
	}
	if m := httpStatusRe.FindStringSubmatch(text); m != nil {
		for _, g := range m[1:] {
			if g != "" {
				return "http_" + g
			}
		}
	}
	if m := curlCodeRe.FindStringSubmatch(text); m != nil {
		return "curl_" + m[1]
	}
	if m := exitCodeRe.FindStringSubmatch(text); m != nil {
		code := m[1]
		if strings.HasPrefix(code, "-") {
			return "exit_neg" + code[1:]
		}
		return "exit_" + code
	}
	for _, s := range exceptionSlugs {
		if s.re.MatchString(text) {
			return s.slug
		}
	}
	if m := errnoRe.FindStringSubmatch(text); m != nil {
		return "errno_" + m[1]
	}
	if m := genericExcepRe.FindStringSubmatch(mediaNameRe.ReplaceAllString(text, " ")); m != nil {
		return m[1]
	}
	for _, p := range errorDetailPhrases {
		if strings.Contains(text, p[0]) {
			return p[1]
		}
	}
	if kind != "other" {
		return kind
	}
	return "unclassified"
}

// ClassifyError maps free text to a (kind, stage, detail) triple, mirroring
// Python's classify_error. The detail is a short code slug only — never a
// substring of the raw message — so usernames, URLs and paths cannot leak.
// An unknown stage falls back to "app".
func ClassifyError(text, stage string) (kind, stageOut, detail string) {
	if !errorStages[stage] {
		stage = "app"
	}
	lower := strings.ToLower(text)
	for _, rule := range errorKeywords {
		for _, needle := range rule.needles {
			if strings.Contains(lower, needle) {
				return rule.kind, stage, errorDetail(lower, rule.kind)
			}
		}
	}
	kind = "other"
	if httpStatusRe.MatchString(lower) {
		kind = "http_error"
	}
	return kind, stage, errorDetail(lower, kind)
}
