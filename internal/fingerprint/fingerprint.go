// Package fingerprint is the Go counterpart of src/http_utils/fingerprint.py:
// one coherent Chrome identity (UA, client hints, TLS target) per profile.
package fingerprint

import (
	"crypto/rand"
	"math/big"
	neturl "net/url"
	"sort"
	"strings"
)

const (
	KindNav   = "web_navigation"
	KindXHR   = "web_xhr"
	KindMedia = "web_media"
	KindAPI   = "third_party_api"
)

const DefaultVersion = "136"

var chromeBuilds = map[string]string{
	"152": "152.0.0.0",
	"151": "151.0.0.0",
	"150": "150.0.0.0",
	"146": "146.0.7680.80",
	"145": "145.0.7632.117",
	"142": "142.0.7444.175",
	"136": "136.0.7103.92",
	"135": "135.0.7049.115",
	"126": "126.0.6478.127",
}

// NativeMajors are the Chrome majors with a verified uTLS spec (see
// internal/httpclient's spec builder; JA4-verified against curl_cffi).
var NativeMajors = map[string]bool{
	"136": true, "142": true, "145": true, "146": true,
	"150": true, "151": true, "152": true,
}

// SupportedVersions mirrors BrowserProfile.supported_versions() for the
// curl_cffi range this app pins (newest last).
func SupportedVersions() []string {
	out := []string{}
	for m := range NativeMajors {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return majorNum(out[i]) < majorNum(out[j]) })
	return out
}

func majorNum(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// chromeOS is the OS of the native impersonation fingerprint per major
// (136..150 macOS builds, 151/152 Windows builds in curl_cffi's specs).
var chromeOS = map[string]string{
	"136": "macOS", "142": "macOS", "145": "macOS", "146": "macOS",
	"150": "macOS", "151": "Windows", "152": "Windows",
}

var uaOSTokens = map[string]string{
	"Windows": "Windows NT 10.0; Win64; x64",
	"macOS":   "Macintosh; Intel Mac OS X 10_15_7",
	"Linux":   "X11; Linux x86_64",
}

var hintPlatformValues = map[string]string{
	"Windows": `"Windows"`,
	"macOS":   `"macOS"`,
	"Linux":   `"Linux"`,
}

const navAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"
const jsonAccept = "application/json, text/plain, */*"

var twoLabelSuffixes = map[string]bool{
	"co.uk": true, "com.au": true, "co.jp": true, "com.br": true, "co.nz": true, "co.in": true,
}

func NewDeviceID() string {
	limit := big.NewInt(9_000_000_000_000_000_000)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return "1000000000000000000"
	}
	n.Add(n, big.NewInt(1_000_000_000_000_000_000))
	return n.String()
}

func versionParts(version string) (major, build string) {
	raw := strings.TrimSpace(version)
	if raw == "" {
		raw = "136"
	}
	lowered := strings.ToLower(raw)
	if strings.HasPrefix(lowered, "chrome/") {
		raw = raw[7:]
	} else if strings.HasPrefix(lowered, "chrome") {
		raw = raw[6:]
	}
	raw = strings.TrimSpace(raw)
	parts := strings.Split(raw, ".")
	major = parts[0]
	if major == "" {
		major = "136"
	}
	if len(parts) > 1 {
		build = raw
	} else if b, ok := chromeBuilds[major]; ok {
		build = b
	} else {
		build = major + ".0.0.0"
	}
	return major, build
}

func targetMajor(impersonate string) string {
	t := strings.ToLower(strings.TrimSpace(impersonate))
	if !strings.HasPrefix(t, "chrome") {
		return ""
	}
	t = t[6:]
	t = strings.SplitN(t, ".", 2)[0]
	t = strings.SplitN(t, "_", 2)[0]
	for _, c := range t {
		if c < '0' || c > '9' {
			return ""
		}
	}
	if t == "" {
		return ""
	}
	return t
}

// Profile is one coherent Chrome identity.
type Profile struct {
	Version      string
	Build        string
	Locale       string
	OSName       string
	PlatformHint string
	Impersonate  string
	HTTP2Enabled bool
	TLSVersion   string
	DeviceID     string
}

// NewProfile mirrors BrowserProfile.__init__ (coercion to a natively
// impersonable major; device id generated when not supplied).
func NewProfile(version, locale, impersonate string, http2Enabled bool, tlsVersion, deviceID string) *Profile {
	if locale == "" {
		locale = "en-US"
	}
	locale = strings.ReplaceAll(locale, "_", "-")
	requestedMajor, _ := versionParts(version)
	coerced := requestedMajor
	if !NativeMajors[requestedMajor] {
		coerced = DefaultVersion
	}
	major, build := versionParts(coerced)
	osName := chromeOS[major]
	if osName == "" {
		osName = "Windows"
	}
	hint := hintPlatformValues[osName]
	if hint == "" {
		hint = `"Windows"`
	}
	imp := "chrome" + major
	if targetMajor(impersonate) == major && impersonate != "" {
		imp = impersonate
	}
	if deviceID == "" {
		deviceID = NewDeviceID()
	}
	tls := strings.ToLower(strings.TrimSpace(tlsVersion))
	if tls == "" {
		tls = "auto"
	}
	return &Profile{
		Version:      major,
		Build:        build,
		Locale:       locale,
		OSName:       osName,
		PlatformHint: hint,
		Impersonate:  imp,
		HTTP2Enabled: http2Enabled,
		TLSVersion:   tls,
		DeviceID:     deviceID,
	}
}

// DefaultProfile mirrors BrowserProfile() (136, en-US, h2, auto TLS).
func DefaultProfile() *Profile {
	return NewProfile("136", "en-US", "chrome136", true, "auto", "")
}

func (p *Profile) UserAgent() string {
	platform := uaOSTokens[p.OSName]
	if platform == "" {
		platform = uaOSTokens["Windows"]
	}
	return "Mozilla/5.0 (" + platform + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + p.Build + " Safari/537.36"
}

func (p *Profile) ImpersonateTarget() string { return p.Impersonate }

func (p *Profile) language() string {
	loc := p.Locale
	if loc == "" {
		loc = "en-US"
	}
	base := strings.SplitN(loc, "-", 2)[0]
	if base == loc {
		return loc
	}
	return loc + "," + base + ";q=0.9"
}

func (p *Profile) brands() string {
	v := p.Version
	return `"Chromium";v="` + v + `", "Google Chrome";v="` + v + `", "Not.A/Brand";v="99"`
}

func (p *Profile) fullVersions() string {
	b := p.Build
	return `"Chromium";v="` + b + `", "Google Chrome";v="` + b + `", "Not.A/Brand";v="99.0.0.0"`
}

func (p *Profile) baseHeaders(withHints bool) map[string]string {
	headers := map[string]string{
		"User-Agent":      p.UserAgent(),
		"Accept-Language": p.language(),
	}
	if withHints {
		headers["Sec-Ch-Ua"] = p.brands()
		headers["Sec-Ch-Ua-Mobile"] = "?0"
		headers["Sec-Ch-Ua-Platform"] = p.PlatformHint
	}
	return headers
}

// HeadersFor mirrors headers_for (per-request overrides).
func (p *Profile) HeadersFor(kind, url, referer string) map[string]string {
	switch kind {
	case KindAPI:
		return map[string]string{
			"User-Agent":      p.UserAgent(),
			"Accept":          jsonAccept,
			"Accept-Language": p.language(),
		}
	case KindMedia:
		site := "cross-site"
		if IsTikTokHost(url) {
			site = "same-site"
		}
		headers := map[string]string{
			"User-Agent":      p.UserAgent(),
			"Accept":          "*/*",
			"Accept-Language": p.language(),
			"Sec-Fetch-Dest":  "video",
			"Sec-Fetch-Mode":  "no-cors",
			"Sec-Fetch-Site":  site,
		}
		ref := referer
		if ref == "" {
			ref = "https://www.tiktok.com/"
		}
		if origin := Origin(ref); origin != "" {
			headers["Referer"] = origin + "/"
		}
		return headers
	case KindXHR:
		headers := p.baseHeaders(true)
		headers["Accept"] = jsonAccept
		headers["Sec-Fetch-Mode"] = "cors"
		headers["Sec-Fetch-Dest"] = "empty"
		ref := referer
		if ref == "" {
			ref = DefaultReferer(url)
		}
		site := SiteRelation(url, ref)
		if site == "none" || site == "cross-site" {
			ref = DefaultReferer(url)
			site = SiteRelation(url, ref)
		}
		if site == "same-origin" {
			headers["Sec-Fetch-Site"] = "same-origin"
		} else {
			headers["Sec-Fetch-Site"] = "same-site"
		}
		if ref != "" {
			headers["Referer"] = ref
		}
		if origin := Origin(ref); origin != "" {
			headers["Origin"] = origin
		}
		return headers
	default: // navigation
		headers := p.baseHeaders(true)
		headers["Accept"] = navAccept
		headers["Priority"] = "u=0, i"
		headers["Sec-Fetch-Mode"] = "navigate"
		headers["Sec-Fetch-Dest"] = "document"
		site := SiteRelation(url, referer)
		headers["Sec-Fetch-Site"] = site
		if (site == "same-origin" || site == "same-site") && referer != "" {
			headers["Referer"] = referer
			headers["Upgrade-Insecure-Requests"] = "1"
			headers["Sec-Fetch-User"] = "?1"
		}
		return headers
	}
}

// FullHeaders mirrors full_headers (complete set for plain sessions).
func (p *Profile) FullHeaders(kind, url, referer string) map[string]string {
	headers := map[string]string{}
	for k, v := range p.HeadersFor(kind, url, referer) {
		if v != "" {
			headers[k] = v
		}
	}
	if _, ok := headers["User-Agent"]; !ok {
		headers["User-Agent"] = p.UserAgent()
	}
	if _, ok := headers["Accept-Language"]; !ok {
		headers["Accept-Language"] = p.language()
	}
	switch kind {
	case KindNav:
		if _, ok := headers["Sec-Fetch-Site"]; !ok {
			headers["Sec-Fetch-Site"] = "none"
		}
		if headers["Sec-Fetch-Site"] == "none" {
			delete(headers, "Referer")
		}
		if _, ok := headers["Accept"]; !ok {
			headers["Accept"] = navAccept
		}
	case KindXHR:
		delete(headers, "Upgrade-Insecure-Requests")
		delete(headers, "Sec-Fetch-User")
		if _, ok := headers["Accept"]; !ok {
			headers["Accept"] = jsonAccept
		}
	case KindMedia:
		if _, ok := headers["Accept"]; !ok {
			headers["Accept"] = "*/*"
		}
	case KindAPI:
		if _, ok := headers["Accept"]; !ok {
			headers["Accept"] = jsonAccept
		}
	}
	if kind == KindAPI {
		for key := range headers {
			lk := strings.ToLower(key)
			if strings.HasPrefix(lk, "sec-fetch-") || strings.HasPrefix(lk, "sec-ch-ua") ||
				lk == "origin" || lk == "x-device-id" || lk == "cookie" {
				delete(headers, key)
			}
		}
	}
	return headers
}

// ---------------------------------------------------------------------------
// URL helpers (mirror _host/_origin/_registrable/_site_relation)
// ---------------------------------------------------------------------------

func Host(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	text := strings.TrimSpace(rawURL)
	if !strings.Contains(text, "://") {
		text = "https://" + text
	}
	u, err := neturl.Parse(text)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}

func Origin(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	text := rawURL
	if !strings.Contains(text, "://") {
		text = "https://" + text
	}
	u, err := neturl.Parse(text)
	if err != nil || u.Scheme == "" {
		return ""
	}
	hostname := u.Hostname()
	if hostname == "" {
		return ""
	}
	// Malformed ports surface via u.Port() emptiness with a non-numeric
	// authority tail; validate manually.
	if portStr := portPart(u); portStr != "" {
		n := 0
		for _, c := range portStr {
			if c < '0' || c > '9' {
				return ""
			}
			n = n*10 + int(c-'0')
		}
		_ = n
	}
	host := strings.ToLower(strings.TrimSuffix(hostname, "."))
	scheme := strings.ToLower(u.Scheme)
	if ps := u.Port(); ps != "" {
		port := 0
		for _, c := range ps {
			port = port*10 + int(c-'0')
		}
		if !((scheme == "https" && port == 443) || (scheme == "http" && port == 80)) {
			host = host + ":" + ps
		}
	}
	return scheme + "://" + host
}

func portPart(u *neturl.URL) string {
	// Extract raw port substring for validation (u.Port() drops bad ports).
	h := u.Host
	// Strip userinfo.
	if at := strings.LastIndex(h, "@"); at >= 0 {
		h = h[at+1:]
	}
	if strings.HasPrefix(h, "[") {
		end := strings.Index(h, "]")
		if end >= 0 && len(h) > end+1 && h[end+1] == ':' {
			return h[end+2:]
		}
		return ""
	}
	if idx := strings.LastIndex(h, ":"); idx >= 0 {
		return h[idx+1:]
	}
	return ""
}

func Registrable(host string) string {
	parts := []string{}
	for _, p := range strings.Split(host, ".") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) <= 2 {
		return host
	}
	if twoLabelSuffixes[strings.Join(parts[len(parts)-2:], ".")] && len(parts) >= 3 {
		return strings.Join(parts[len(parts)-3:], ".")
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

func SiteRelation(rawURL, referer string) string {
	if referer == "" {
		return "none"
	}
	if Origin(rawURL) == Origin(referer) && Origin(rawURL) != "" {
		return "same-origin"
	}
	target, source := Host(rawURL), Host(referer)
	if target != "" && source != "" && Registrable(target) == Registrable(source) {
		return "same-site"
	}
	return "cross-site"
}

func DefaultReferer(rawURL string) string {
	if IsTikTokHost(rawURL) {
		return "https://www.tiktok.com/"
	}
	if origin := Origin(rawURL); origin != "" {
		return origin + "/"
	}
	return ""
}

// IsTikTokHost mirrors is_tiktok_host.
func IsTikTokHost(rawURL string) bool {
	host := Host(rawURL)
	return host == "tiktok.com" || strings.HasSuffix(host, ".tiktok.com")
}
