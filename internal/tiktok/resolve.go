package tiktok

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
)

// lookupError marks a lookup that got no answer, which is not the same as
// "no room": callers report the account as unknown rather than offline.
type lookupError struct{}

func (lookupError) Error() string { return "TikTok lookup failed (network or server error)" }
func (lookupError) Unwrap() error { return httpclient.ErrTransientResponse }

// errUserNotFound is TikTok's answer for an account that has never been live.
var errUserNotFound = errors.New("user_not_found")

// --- room-id resolution chain (mirror get_room_id_from_user) ---------------

func (a *API) getRoomIDFromTikTokAPI(ctx context.Context, user string) (roomID string, ended bool, err error) {
	metrics.Bump("room_lookup_tiktok", 1)
	identity := a.BrowserIdentity()
	params := url.Values{}
	params.Set("aid", "1988")
	params.Set("app_language", identity["locale"])
	params.Set("app_name", "tiktok_web")
	params.Set("browser_language", identity["locale"])
	params.Set("browser_name", "Mozilla")
	params.Set("browser_online", "true")
	params.Set("browser_platform", identity["platform"])
	params.Set("browser_version", identity["ua"])
	params.Set("channel", "tiktok_web")
	params.Set("cookie_enabled", "true")
	params.Set("device_id", identity["device_id"])
	params.Set("device_platform", "web_pc")
	params.Set("focus_state", "true")
	params.Set("from_page", "user")
	params.Set("history_len", a.historyLen)
	params.Set("is_fullscreen", "false")
	params.Set("is_page_visible", "true")
	params.Set("os", identity["os"])
	params.Set("priority_region", identity["region"])
	params.Set("region", identity["region"])
	login := "false"
	if a.hasCookies() {
		login = "true"
	}
	params.Set("user_is_login", login)
	params.Set("webcast_language", identity["language"])
	params.Set("uniqueId", user)
	params.Set("sourceType", "54")

	endpoints := []string{APIURL, WebcastURL + "/webcast/user/room/"}
	answered, failed, notFound := false, false, false
	for _, endpoint := range endpoints {
		resp, err := a.getBrowser(ctx, endpoint, fingerprint.KindXHR, BaseURL+"/@"+user, params, true, true)
		if err != nil {
			var rl *RateLimitedError
			if errors.As(err, &rl) {
				return "", false, err
			}
			failed = true
			continue
		}
		if resp.Status != 200 {
			failed = failed || resp.Status >= 500
			continue
		}
		data, jerr := resp.JSONMap()
		if jerr != nil || data == nil {
			failed = true
			continue
		}
		if code, _ := data["statusCode"].(float64); code != 0 {
			if data["message"] == errUserNotFound.Error() {
				notFound = true
			} else {
				failed = true
			}
			continue
		}
		answered = true
		room := asMap(data["room"])
		if room == nil {
			room = asMap(data["data"])
		}
		if room == nil {
			continue
		}
		roomInfo := asMap(room["room_info"])
		roomUser := asMap(room["user"])
		roomID := firstAnyString(room["room_id"], room["roomId"])
		if roomID == "" && roomInfo != nil {
			roomID = firstAnyString(roomInfo["id"], roomInfo["room_id"])
		}
		if roomID == "" && roomUser != nil {
			roomID = firstAnyString(roomUser["roomId"], roomUser["room_id"])
		}
		if roomID != "" {
			// 4 is the room status for a finished LIVE.
			return roomID, asMap(room["user"])["status"] == float64(4), nil
		}
	}
	if notFound {
		return "", false, errUserNotFound
	}
	if failed && !answered {
		return "", false, lookupError{}
	}
	return "", false, nil
}

func firstAnyString(vals ...any) string {
	for _, v := range vals {
		switch t := v.(type) {
		case string:
			if t != "" {
				return t
			}
		case float64:
			// Longer IDs are already rounded, and a wrong room reads as offline.
			if t < 1<<53 {
				return strconv.FormatInt(int64(t), 10)
			}
		}
	}
	return ""
}

var roomIDPatterns = []*regexp.Regexp{
	regexp.MustCompile(`"roomId"\s*:\s*"(\d+)"`),
	regexp.MustCompile(`"room_id"\s*:\s*"(\d+)"`),
	regexp.MustCompile(`"roomId"\s*:\s*(\d+)`),
	regexp.MustCompile(`"room_id"\s*:\s*(\d+)`),
}

// livePage fetches /@user/live. A refusal or no answer is an error; any other
// non-200 is an empty page.
func (a *API) livePage(ctx context.Context, user string) (string, error) {
	resp, err := a.getBrowser(ctx, BaseURL+"/@"+user+"/live", fingerprint.KindNav, "", nil, true, false)
	if err != nil {
		var rl *RateLimitedError
		if errors.As(err, &rl) {
			return "", err
		}
		return "", lookupError{}
	}
	switch {
	case resp.Status == http.StatusTooManyRequests || resp.Status == http.StatusForbidden:
		return "", &RateLimitedError{Msg: "TikTok is throttling the live page.", Status: resp.Status}
	case resp.Status >= 500:
		return "", lookupError{}
	case resp.Status != 200:
		return "", nil
	case isChallengeResponse(resp.Status, fingerprint.KindNav, resp.Body):
		return "", &RateLimitedError{Msg: "TikTok asked for a bot check on the live page.", Status: http.StatusForbidden}
	}
	return resp.Text(), nil
}

func (a *API) getRoomIDFromLivePage(ctx context.Context, user string) (string, error) {
	metrics.Bump("room_lookup_page", 1)
	content, err := a.livePage(ctx, user)
	for _, pattern := range roomIDPatterns {
		if m := pattern.FindStringSubmatch(content); m != nil {
			return m[1], nil
		}
	}
	return "", err
}

const (
	tikrecMaxAttempts  = 3
	tikrecBackoffBaseS = 1.0
)

func (a *API) tikrecSignedURL(ctx context.Context, user string) (string, error) {
	metrics.Bump("tikrec", 1)
	var lastErr error
	for attempt := 1; attempt <= tikrecMaxAttempts; attempt++ {
		signed, err := a.tikrecSignedURLOnce(ctx, user)
		if err == nil {
			return signed, nil
		}
		var rl *RateLimitedError
		if errors.As(err, &rl) || errors.Is(err, context.Canceled) || a.isShutdown() {
			return "", err
		}
		lastErr = err
		if attempt == tikrecMaxAttempts {
			break
		}
		delay := tikrecBackoffBaseS * float64(int(1)<<uint(attempt-1))
		log.Printf("[!] TikRec request failed (%d/%d). Retrying in %.0fs.", attempt, tikrecMaxAttempts, delay)
		a.sleep(delay)
	}
	return "", lastErr
}

func (a *API) tikrecSignedURLOnce(ctx context.Context, user string) (string, error) {
	params := url.Values{}
	params.Set("unique_id", user)
	resp, err := a.getThirdParty(ctx, TikrecAPI+"/tiktok/room/api/sign", nil, params, 10)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return "", err
		}
		var rl *RateLimitedError
		if errors.As(err, &rl) {
			return "", err
		}
		return "", &TikRecUnavailableError{Msg: "tikrec signing service is unreachable: " + err.Error()}
	}
	if resp.Status != 200 {
		if resp.Status == http.StatusTooManyRequests || resp.Status == http.StatusForbidden {
			return "", &RateLimitedError{Msg: "tikrec signing service is throttling requests.", Status: resp.Status}
		}
		return "", &TikRecUnavailableError{Msg: "tikrec signing service is unreachable: HTTP " + strconv.Itoa(resp.Status)}
	}
	data, jerr := resp.JSONMap()
	if jerr != nil || data == nil {
		return "", &TikRecUnavailableError{Msg: "tikrec signing service returned an invalid response (expected JSON, got something else — the service may be down)."}
	}
	signedPath := asString(data["signed_path"])
	if signedPath == "" {
		return "", &TikRecUnavailableError{Msg: "tikrec signing service did not return a signed_path (the service may be down or overloaded)."}
	}
	return BaseURL + signedPath, nil
}

func (a *API) oldGetRoomIDFromUser(ctx context.Context, user string) (string, error) {
	metrics.Bump("room_lookup_legacy", 1)
	params := url.Values{}
	params.Set("uniqueId", user)
	params.Set("giftInfo", "false")
	resp, err := a.getThirdParty(ctx, EulerAPI+"/webcast/room_info", map[string]string{"x-api-key": ""}, params, 0)
	if err != nil {
		var rl *RateLimitedError
		if errors.As(err, &rl) {
			return "", err
		}
		return "", &UserLiveError{Msg: MsgRoomIDError}
	}
	if resp.Status != 200 {
		if resp.Status == http.StatusTooManyRequests || resp.Status == http.StatusForbidden {
			return "", &RateLimitedError{Msg: "Euler room lookup is throttling requests.", Status: resp.Status}
		}
		return "", &UserLiveError{Msg: MsgRoomIDError}
	}
	data, jerr := resp.JSONMap()
	if jerr != nil || data == nil {
		return "", &UserLiveError{Msg: MsgRoomIDError}
	}
	inner := asMap(data["data"])
	var roomInfo map[string]any
	if inner != nil {
		roomInfo = asMap(inner["room_info"])
	}
	roomID := ""
	if roomInfo != nil {
		roomID = firstAnyString(roomInfo["id"])
	}
	if roomID == "" {
		return "", &UserLiveError{Msg: MsgRoomIDError}
	}
	return roomID, nil
}

func (a *API) legacyRoomID(ctx context.Context, user string) (string, error) {
	roomID, pageErr := a.getRoomIDFromLivePage(ctx, user)
	if roomID != "" {
		return roomID, nil
	}
	roomID, err := a.oldGetRoomIDFromUser(ctx, user)
	var rl *RateLimitedError
	if err != nil && pageErr != nil && !errors.As(err, &rl) {
		return "", pageErr
	}
	return roomID, err
}

// GetRoomIDFromUser mirrors get_room_id_from_user.
func (a *API) GetRoomIDFromUser(ctx context.Context, user string) (string, error) {
	roomID, _, err := a.LookupRoom(ctx, user)
	return roomID, err
}

// LookupRoom returns the user's latest room. ended is true only when TikTok
// said that room is finished; false means live or not known.
func (a *API) LookupRoom(ctx context.Context, user string) (roomID string, ended bool, err error) {
	roomID, ended, err = a.getRoomIDFromTikTokAPI(ctx, user)
	if roomID != "" {
		return roomID, ended, nil
	}
	apiErr := err
	roomID, err = a.roomIDFallback(ctx, user, apiErr)
	var rl *RateLimitedError
	if err != nil && errors.Is(apiErr, httpclient.ErrTransientResponse) && !errors.As(err, &rl) {
		err = apiErr // the fallbacks finding nothing does not make it "offline"
	}
	return roomID, false, err
}

func (a *API) roomIDFallback(ctx context.Context, user string, err error) (string, error) {
	var rl *RateLimitedError
	if errors.As(err, &rl) {
		return "", err
	}
	// The live page usually answers with a bot check, which pauses every
	// creator's checks, so skip it once TikTok has said there is no room.
	notFound := errors.Is(err, errUserNotFound)
	legacy := func() (string, error) {
		if notFound {
			return "", &UserLiveError{Msg: MsgRoomIDError}
		}
		return a.legacyRoomID(ctx, user)
	}
	if a.useTikrec {
		signedURL, err := a.tikrecSignedURL(ctx, user)
		if err != nil {
			if errors.As(err, &rl) {
				return "", err
			}
			return legacy()
		}
		resp, gerr := a.getBrowser(ctx, signedURL, fingerprint.KindXHR, "", nil, true, true)
		if gerr != nil {
			if errors.As(gerr, &rl) {
				return "", gerr
			}
			return legacy()
		}
		content := resp.Text()
		if content == "" || strings.Contains(content, "Please wait") {
			return legacy()
		}
		data, jerr := resp.JSONMap()
		if jerr != nil {
			return legacy()
		}
		var roomID string
		if data != nil {
			if signedData := asMap(data["data"]); signedData != nil {
				if signedUser := asMap(signedData["user"]); signedUser != nil {
					roomID = firstAnyString(signedUser["roomId"])
				}
			}
		}
		if roomID != "" {
			return roomID, nil
		}
	}
	return legacy()
}

// GetUserFromRoomID mirrors get_user_from_room_id.
func (a *API) GetUserFromRoomID(ctx context.Context, roomID string) (string, error) {
	resp, err := a.getBrowser(ctx, WebcastURL+"/webcast/room/info/?aid=1988&room_id="+roomID, fingerprint.KindXHR, "", nil, true, true)
	if err != nil {
		return "", err
	}
	data, jerr := resp.JSON()
	if jerr != nil {
		return "", jerr
	}
	dumped, _ := json.Marshal(data)
	if strings.Contains(string(dumped), "Follow the creator to watch their LIVE") {
		return "", &UserLiveError{Msg: MsgAccountPrivateFollow}
	}
	if strings.Contains(string(dumped), "This account is private") {
		return "", &UserLiveError{Msg: MsgAccountPrivate}
	}
	dataMap := asMap(data)
	var owner map[string]any
	if dataMap != nil {
		if inner := asMap(dataMap["data"]); inner != nil {
			owner = asMap(inner["owner"])
		}
	}
	displayID := ""
	if owner != nil {
		displayID = asString(owner["display_id"])
	}
	if displayID == "" {
		return "", &RecorderError{Msg: MsgUsernameError}
	}
	return displayID, nil
}

var gateSegments = map[string]bool{
	"login": true, "passport": true, "signup": true, "signin": true,
	"sign-in": true, "auth": true, "authenticate": true, "challenge": true,
	"captcha": true, "verify": true, "verification": true, "region": true,
	"restricted": true, "blocked": true, "unavailable": true,
}

var gateQueryMarkers = []string{
	"login", "challenge", "captcha", "verify", "region_block",
	"country_block", "access_denied",
}

func redirectIsGate(target string) bool {
	u, err := url.Parse(target)
	if err != nil {
		return false
	}
	hostParts := regexp.MustCompile(`[.\-_]`).Split(strings.ToLower(u.Hostname()), -1)
	pathParts := regexp.MustCompile(`[/.\-_]+`).Split(strings.ToLower(u.Path), -1)
	filtered := []string{}
	for _, part := range pathParts {
		if part != "" && !strings.HasPrefix(part, "@") {
			filtered = append(filtered, part)
		}
	}
	for _, part := range append(hostParts, filtered...) {
		if gateSegments[part] {
			return true
		}
	}
	query := strings.ToLower(u.RawQuery)
	for _, marker := range gateQueryMarkers {
		if strings.Contains(query, marker) {
			return true
		}
	}
	return false
}

func trustedTikTokHostname(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "tiktok.com" || strings.HasSuffix(host, ".tiktok.com") {
		return host
	}
	return ""
}

func validTikTokURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if u.Host == "" || u.User != nil {
		return false
	}
	if ps := u.Port(); ps != "" {
		n, err := strconv.Atoi(ps)
		if err != nil || (n != 80 && n != 443) {
			return false
		}
	}
	return trustedTikTokHostname(rawURL) != ""
}

var atUserRe = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.|vm\.|vt\.)?tiktok\.com/@([^/?#\s\"'<>]+)`)

// GetRoomAndUserFromURL mirrors get_room_and_user_from_url.
func (a *API) GetRoomAndUserFromURL(ctx context.Context, liveURL string) (string, string, error) {
	return a.getRoomAndUserFromURL(ctx, liveURL, 0)
}

func (a *API) getRoomAndUserFromURL(ctx context.Context, liveURL string, depth int) (string, string, error) {
	if strings.TrimSpace(liveURL) == "" || !validTikTokURL(liveURL) {
		return "", "", &InvalidRedirectError{Msg: MsgInvalidLiveURL}
	}
	resp, err := a.getBrowser(ctx, liveURL, fingerprint.KindNav, "", nil, false, true)
	if err != nil {
		return "", "", err
	}
	status := resp.Status
	location := resp.Header.Get("Location")
	if isRedirectStatus(status) {
		if location == "" {
			return "", "", &InvalidRedirectError{Msg: MsgInvalidLiveURL}
		}
		target := resolveAgainst(liveURL, location)
		if redirectIsGate(target) {
			a.reportGate()
			return "", "", &InvalidRedirectError{Msg: MsgInvalidLiveURL}
		}
		if !validTikTokURL(target) || depth >= 5 || strings.TrimSuffix(target, "/") == strings.TrimSuffix(liveURL, "/") {
			return "", "", &InvalidRedirectError{Msg: MsgInvalidLiveURL}
		}
		return a.getRoomAndUserFromURL(ctx, target, depth+1)
	}
	user := ""
	for _, source := range []string{liveURL, resp.Text()} {
		if m := atUserRe.FindStringSubmatch(source); m != nil {
			user = strings.Trim(m[1], "/")
			break
		}
	}
	if user == "" {
		return "", "", &LiveNotFoundError{Msg: MsgInvalidLiveURL}
	}
	roomID, err := a.GetRoomIDFromUser(ctx, user)
	if err != nil {
		// Python propagates the resolver's error (get_room_id_from_user
		// raises via legacy path); mirror by returning it.
		return user, "", err
	}
	if roomID == "" {
		// Mirror: Python returns (user, None) here from get_room_id_from_user
		// returning None only via legacy None paths; treat empty as not found.
		return user, "", &LiveNotFoundError{Msg: MsgInvalidLiveURL}
	}
	return user, roomID, nil
}

func resolveAgainst(baseStr, ref string) string {
	base, err := url.Parse(baseStr)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return base.ResolveReference(r).String()
}

var (
	flvURLRe = regexp.MustCompile(`https?://[^\s\"'<>]+\.flv[^\s\"'<>]*`)
	hlsURLRe = regexp.MustCompile(`https?://[^\s\"'<>]+\.m3u8[^\s\"'<>]*`)
)

func (a *API) getStreamURLFromPage(ctx context.Context, user string) (string, error) {
	content, err := a.livePage(ctx, user)
	if err != nil {
		return "", err
	}
	if matches := flvURLRe.FindAllString(content, -1); len(matches) > 0 {
		for _, m := range matches {
			u := html.UnescapeString(strings.TrimRight(m, "\\"))
			if strings.Contains(u, "_or4") || strings.Contains(u, "_sd") {
				return u, nil
			}
		}
		return html.UnescapeString(strings.TrimRight(matches[0], "\\")), nil
	}
	if matches := hlsURLRe.FindAllString(content, -1); len(matches) > 0 {
		return html.UnescapeString(strings.TrimRight(matches[0], "\\")), nil
	}
	return "", nil
}
