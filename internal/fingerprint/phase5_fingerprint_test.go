package fingerprint

// Phase 5 ports from tests/test_http_humanize.py FingerprintTests cases not
// already covered by fingerprint_test.go.

import (
	"regexp"
	"strings"
	"testing"
)

func phase5Lower(h map[string]string) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[strings.ToLower(k)] = v
	}
	return out
}

func phase5Blob(h map[string]string) string {
	parts := []string{}
	for k, v := range phase5Lower(h) {
		parts = append(parts, k+"="+v)
	}
	return strings.ToLower(strings.Join(parts, " "))
}

var phase5BrandRe = regexp.MustCompile(`"?([A-Za-z0-9_ .\-/]+?)"?\s*;\s*v="?(\d+)`)

// test_unsupported_chrome_majors_coerce_to_a_native_target
func TestPhase5UnsupportedMajorsCoerce(t *testing.T) {
	cases := []struct{ requested, wantVersion string }{
		{"chrome136", "136"},
		{"chrome152", "152"},
		{"chrome126", "136"},
		{"chrome133", "136"},
		{"chrome118", "136"},
		{"129", "136"},
		{"chrome135", "136"},
	}
	for _, tc := range cases {
		p := NewProfile(tc.requested, "en-US", "", true, "auto", "1")
		if p.Version != tc.wantVersion {
			t.Errorf("NewProfile(%q).Version = %s, want %s", tc.requested, p.Version, tc.wantVersion)
		}
		m := regexp.MustCompile(`Chrome/(\d+)\.`).FindStringSubmatch(p.UserAgent())
		if m == nil || m[1] != tc.wantVersion {
			t.Errorf("NewProfile(%q) UA major = %v, want %s (UA %q)", tc.requested, m, tc.wantVersion, p.UserAgent())
		}
		if want := "chrome" + tc.wantVersion; p.ImpersonateTarget() != want {
			t.Errorf("NewProfile(%q).ImpersonateTarget = %s, want %s", tc.requested, p.ImpersonateTarget(), want)
		}
	}
}

// test_pinned_impersonate_with_a_different_major_is_ignored
func TestPhase5PinnedImpersonateDifferentMajorIgnored(t *testing.T) {
	p := NewProfile("136", "en-US", "chrome118", true, "auto", "1")
	if p.Version != "136" {
		t.Fatalf("version = %s, want 136", p.Version)
	}
	if p.ImpersonateTarget() != "chrome136" {
		t.Errorf("impersonate = %s, want chrome136 (pinned chrome118 ignored)", p.ImpersonateTarget())
	}
	headers := p.FullHeaders(KindXHR, "https://www.tiktok.com/@creator/live", "")
	versions := map[string]bool{}
	for k, v := range phase5Lower(headers) {
		if !strings.HasPrefix(k, "sec-ch-ua") {
			continue
		}
		for _, m := range phase5BrandRe.FindAllStringSubmatch(v, -1) {
			// Python helper strips every non-alphanumeric char, so
			// "Not.A/Brand" normalises to the GREASE brand "notabrand".
			var brand strings.Builder
			for _, r := range strings.ToLower(m[1]) {
				if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
					brand.WriteRune(r)
				}
			}
			if brand.String() == "notabrand" {
				continue
			}
			versions[m[2]] = true
		}
	}
	if len(versions) != 1 || !versions["136"] {
		t.Errorf("client-hint versions = %v, want exactly {136}", versions)
	}
}

// test_ua_matches_its_target_os_and_client_hints (all supported majors)
func TestPhase5UAOSCoherenceAllMajors(t *testing.T) {
	for _, major := range SupportedVersions() {
		p := NewProfile(major, "en-US", "", true, "auto", "1")
		ua := p.UserAgent()
		if p.OSName == "macOS" {
			if !strings.Contains(ua, "Macintosh; Intel Mac OS X") {
				t.Errorf("major %s UA = %q, want macOS token", major, ua)
			}
			if p.PlatformHint != `"macOS"` {
				t.Errorf("major %s platform hint = %s, want macOS", major, p.PlatformHint)
			}
		} else {
			if !strings.Contains(ua, "Windows NT 10.0; Win64; x64") {
				t.Errorf("major %s UA = %q, want Windows token", major, ua)
			}
			if p.PlatformHint != `"Windows"` {
				t.Errorf("major %s platform hint = %s, want Windows", major, p.PlatformHint)
			}
		}
		full := p.FullHeaders(KindNav, "https://www.tiktok.com/@creator/live", "")
		if full["Sec-Ch-Ua-Platform"] != p.PlatformHint {
			t.Errorf("major %s full Sec-Ch-Ua-Platform = %q, want %q", major, full["Sec-Ch-Ua-Platform"], p.PlatformHint)
		}
	}
}

// test_locale_and_no_obsolete_grease_brand
func TestPhase5LocaleAndNoObsoleteGrease(t *testing.T) {
	p := DefaultProfile()
	if got := p.FullHeaders(KindNav, "", "")["Accept-Language"]; got != "en-US,en;q=0.9" {
		t.Errorf("nav Accept-Language = %q, want en-US,en;q=0.9", got)
	}
	if got := p.FullHeaders(KindXHR, "", "")["Accept-Language"]; got != "en-US,en;q=0.9" {
		t.Errorf("xhr Accept-Language = %q, want en-US,en;q=0.9", got)
	}
	for _, kind := range []string{KindNav, KindXHR, KindMedia, KindAPI} {
		for _, headers := range []map[string]string{
			p.HeadersFor(kind, "https://www.tiktok.com/@creator/live", ""),
			p.FullHeaders(kind, "https://www.tiktok.com/@creator/live", ""),
		} {
			if strings.Contains(phase5Blob(headers), "not/a)brand") {
				t.Errorf("kind %s headers carry the obsolete grease brand: %v", kind, headers)
			}
		}
	}
}

// test_none_fetch_site_never_travels_with_a_referer
func TestPhase5NoneFetchSiteNeverWithReferer(t *testing.T) {
	p := NewProfile("136", "en-US", "", true, "auto", "12345678901234567890")
	for _, kind := range []string{KindNav, KindXHR, KindMedia, KindAPI} {
		for _, headers := range []map[string]string{
			p.HeadersFor(kind, "https://www.tiktok.com/@creator/live", "https://www.tiktok.com/"),
			p.FullHeaders(kind, "https://www.tiktok.com/@creator/live", "https://www.tiktok.com/"),
		} {
			low := phase5Lower(headers)
			if low["sec-fetch-site"] == "none" {
				if _, hasRef := low["referer"]; hasRef {
					t.Errorf("kind %s: Sec-Fetch-Site none travelled with a Referer: %v", kind, headers)
				}
			}
		}
	}
}

// test_xhr_headers_request_cors_without_navigation_fields
func TestPhase5XHRHeadersNoNavigationFields(t *testing.T) {
	p := DefaultProfile()
	nav := p.FullHeaders(KindNav, "https://www.tiktok.com/@creator/live", "")
	effective := map[string]string{}
	for k, v := range nav {
		effective[k] = v
	}
	for k, v := range p.HeadersFor(KindXHR, "https://www.tiktok.com/@creator/live", "") {
		effective[k] = v
	}
	for _, headers := range []map[string]string{
		p.FullHeaders(KindXHR, "https://www.tiktok.com/@creator/live", ""),
		effective,
	} {
		low := phase5Lower(headers)
		if low["sec-fetch-mode"] != "cors" {
			t.Errorf("xhr sec-fetch-mode = %q, want cors", low["sec-fetch-mode"])
		}
		if low["sec-fetch-dest"] != "empty" {
			t.Errorf("xhr sec-fetch-dest = %q, want empty", low["sec-fetch-dest"])
		}
		if _, ok := low["upgrade-insecure-requests"]; ok {
			t.Error("xhr headers carry Upgrade-Insecure-Requests (navigation field)")
		}
		if _, ok := low["sec-fetch-user"]; ok {
			t.Error("xhr headers carry Sec-Fetch-User (navigation field)")
		}
	}
}

// test_third_party_headers_still_have_no_browser_metadata
func TestPhase5ThirdPartyNoBrowserMetadata(t *testing.T) {
	p := NewProfile("136", "en-US", "", true, "auto", "12345678901234567890")
	for _, headers := range []map[string]string{
		p.HeadersFor(KindAPI, "https://cdn.example/flv", ""),
		p.FullHeaders(KindAPI, "https://cdn.example/flv", ""),
	} {
		low := phase5Lower(headers)
		for k := range low {
			if strings.HasPrefix(k, "sec-fetch-") || strings.HasPrefix(k, "sec-ch-ua") || k == "origin" || k == "x-device-id" {
				t.Errorf("third-party headers leak browser metadata %q: %v", k, headers)
			}
		}
	}
}

// test_media_headers_look_like_a_browser_subresource_fetch
func TestPhase5MediaFullHeadersShape(t *testing.T) {
	p := NewProfile("136", "en-US", "", true, "auto", "12345678901234567890")
	for _, u := range []string{
		"https://v16-default.tiktokcdn.com/video.flv",
		"https://www.tiktok.com/webcast/room/info/",
	} {
		low := phase5Lower(p.FullHeaders(KindMedia, u, ""))
		if low["sec-fetch-dest"] != "video" {
			t.Errorf("%s dest = %q, want video", u, low["sec-fetch-dest"])
		}
		if low["sec-fetch-mode"] != "no-cors" {
			t.Errorf("%s mode = %q, want no-cors", u, low["sec-fetch-mode"])
		}
		for _, banned := range []string{"sec-ch-ua", "x-device-id", "origin"} {
			if _, ok := low[banned]; ok {
				t.Errorf("%s media headers carry %q: %v", u, banned, low)
			}
		}
		ref := low["referer"]
		parts := strings.Split(ref, "/")
		if len(parts) < 3 || parts[2] != "www.tiktok.com" || !strings.HasSuffix(ref, "/") {
			t.Errorf("%s media referer = %q, want origin-only www.tiktok.com root", u, ref)
		}
		if low["user-agent"] != p.UserAgent() {
			t.Errorf("%s UA = %q, want the profile identity UA", u, low["user-agent"])
		}
	}
}

// test_full_headers_are_a_coherent_complete_set
func TestPhase5FullNavHeadersCoherent(t *testing.T) {
	p := DefaultProfile()
	low := phase5Lower(p.FullHeaders(KindNav, "https://www.tiktok.com/@creator/live", "https://www.tiktok.com/"))
	for _, key := range []string{"user-agent", "accept", "accept-language", "sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest", "upgrade-insecure-requests"} {
		if _, ok := low[key]; !ok {
			t.Errorf("full nav headers missing %q: %v", key, low)
		}
	}
	if low["user-agent"] != p.UserAgent() {
		t.Error("full nav UA differs from profile UA")
	}
	if low["accept-language"] != "en-US,en;q=0.9" {
		t.Errorf("accept-language = %q", low["accept-language"])
	}
	if low["sec-fetch-mode"] != "navigate" || low["sec-fetch-dest"] != "document" {
		t.Errorf("nav fetch metadata = %q/%q, want navigate/document", low["sec-fetch-mode"], low["sec-fetch-dest"])
	}
	if low["sec-fetch-site"] == "none" {
		t.Error("nav with a referer must not claim sec-fetch-site none")
	}
	if low["referer"] != "https://www.tiktok.com/" {
		t.Errorf("nav referer = %q, want it preserved", low["referer"])
	}
	for _, kind := range []string{KindNav, KindXHR, KindMedia, KindAPI} {
		l := phase5Lower(p.FullHeaders(kind, "", ""))
		if l["user-agent"] != p.UserAgent() {
			t.Errorf("kind %s full UA mismatch", kind)
		}
		if _, ok := l["accept"]; !ok {
			t.Errorf("kind %s full headers missing Accept", kind)
		}
		if _, ok := l["accept-language"]; !ok {
			t.Errorf("kind %s full headers missing Accept-Language", kind)
		}
		if strings.Contains(phase5Blob(l), "not/a)brand") {
			t.Errorf("kind %s full headers carry obsolete grease brand", kind)
		}
	}
}

// test_is_tiktok_host
func TestPhase5IsTikTokHost(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://www.tiktok.com/@creator/live", true},
		{"https://tiktok.com/", true},
		{"https://tikrec.com/api/room", false},
		{"https://tiktok.eulerstream.com/api/room", false},
		{"https://v16-default.tiktokcdn.com/video.flv", false},
	}
	for _, tc := range cases {
		if got := IsTikTokHost(tc.url); got != tc.want {
			t.Errorf("IsTikTokHost(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}
