package tiktok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
)

// Stream is one quality-labelled candidate (mirror of parse_room_streams dicts).
type Stream struct {
	Label  string `json:"label"`
	URL    string `json:"url"`
	Format string `json:"format"`
	Level  int    `json:"level"`
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// activeRoomStatus mirrors upstream ACTIVE_ROOM_STATUSES = {"2", "3"};
// the ".0" forms cover Python's str(float) on numeric JSON statuses.
func activeRoomStatus(v any) bool {
	switch fmt.Sprint(v) {
	case "2", "2.0", "3", "3.0":
		return true
	}
	return false
}

func safeLevel(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case string:
		n, err := strconv.Atoi(t)
		if err != nil {
			return 0
		}
		return n
	case bool:
		if t {
			return 1
		}
	}
	return 0
}

func isOnlyAudioURL(raw string) bool {
	if raw == "" {
		return false
	}
	lowered := strings.ReplaceAll(strings.ToLower(raw), "%3d", "=")
	return strings.Contains(lowered, "only_audio=1")
}

func streamFormatForURL(rawURL, def string) string {
	if rawURL == "" {
		return def
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return def
	}
	p := strings.ToLower(u.Path)
	if strings.HasSuffix(p, ".flv") {
		return "flv"
	}
	if strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".m3u") {
		return "hls"
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "rtmp" || scheme == "rtmps" {
		return "rtmp"
	}
	return def
}

// ParseRoomStreams mirrors parse_room_streams (pure).
func ParseRoomStreams(data map[string]any) []Stream {
	out := []Stream{}
	seen := map[string]bool{}
	add := func(label, urlStr, format string, level int) {
		if urlStr == "" || seen[urlStr] {
			return
		}
		if isOnlyAudioURL(urlStr) {
			return
		}
		seen[urlStr] = true
		if label == "" {
			label = "Stream"
		}
		out = append(out, Stream{Label: label, URL: urlStr, Format: format, Level: level})
	}

	room := asMap(data["data"])
	if room == nil {
		room = map[string]any{}
	}
	streamURL := asMap(room["stream_url"])
	if streamURL == nil {
		streamURL = map[string]any{}
	}
	liveCore := asMap(streamURL["live_core_sdk_data"])
	var sdk, options map[string]any
	var qualities []any
	if liveCore != nil {
		sdk = asMap(liveCore["pull_data"])
	}
	if sdk != nil {
		options = asMap(sdk["options"])
	}
	if options != nil {
		if q, ok := options["qualities"].([]any); ok {
			qualities = q
		}
	}
	levelMap := map[string]map[string]any{}
	for _, qv := range qualities {
		if q := asMap(qv); q != nil {
			levelMap[asString(q["sdk_key"])] = q
		}
	}

	var rawSDK string
	if sdk != nil {
		rawSDK, _ = sdk["stream_data"].(string)
	}
	if rawSDK != "" {
		var sdRoot map[string]any
		if err := json.Unmarshal([]byte(rawSDK), &sdRoot); err == nil && sdRoot != nil {
			sd := asMap(sdRoot["data"])
			if sd == nil {
				sd = map[string]any{}
			}
			keys := make([]string, 0, len(sd))
			for k := range sd {
				keys = append(keys, k)
			}
			// Sort by level descending (mirrors sorted(..., reverse=True);
			// Python's sort is stable over insertion order for ties — Go's
			// JSON map order is random, so ties are order-insensitive here
			// because the final sort below re-orders by format/level).
			sortByLevelDesc(keys, func(k string) int {
				if meta := levelMap[k]; meta != nil {
					return safeLevel(meta["level"])
				}
				return -1
			})
			for _, key := range keys {
				meta := levelMap[key]
				if meta == nil {
					meta = map[string]any{}
				}
				entry := asMap(sd[key])
				if entry == nil {
					continue
				}
				main := asMap(entry["main"])
				if main == nil {
					continue
				}
				if strings.ToLower(key) == "ao" {
					continue
				}
				label := asString(meta["name"])
				if label == "" {
					label = asString(meta["sdk_key"])
				}
				if label == "" {
					label = key
				}
				lvl := safeLevel(meta["level"])
				flvURL := asString(main["flv"])
				add(label, flvURL, streamFormatForURL(flvURL, "flv"), lvl)
				hlsURL := asString(main["hls"])
				if hlsURL == "" {
					hlsURL = asString(main["m3u8"])
				}
				add(label, hlsURL, streamFormatForURL(hlsURL, "hls"), lvl)
			}
		}
	}

	flvPull := streamURL["flv_pull_url"]
	if m := asMap(flvPull); m != nil {
		for key, u := range m {
			s := asString(u)
			add(key, s, streamFormatForURL(s, "flv"), 0)
		}
	} else if s, ok := flvPull.(string); ok {
		add("FLV", s, streamFormatForURL(s, "flv"), 0)
	}
	for _, field := range []string{"hls_pull_url", "hls_pull_url_map"} {
		hlsPull := streamURL[field]
		if m := asMap(hlsPull); m != nil {
			for key, u := range m {
				s := asString(u)
				add(key, s, streamFormatForURL(s, "hls"), 0)
			}
		} else if s, ok := hlsPull.(string); ok {
			label := "HLS"
			if field != "hls_pull_url" {
				label = field
			}
			add(label, s, streamFormatForURL(s, "hls"), 0)
		}
	}
	rtmpPull := streamURL["rtmp_pull_url"]
	if m := asMap(rtmpPull); m != nil {
		for key, u := range m {
			s := asString(u)
			add(key, s, streamFormatForURL(s, "rtmp"), 0)
		}
	} else if s, ok := rtmpPull.(string); ok {
		add("RTMP", s, streamFormatForURL(s, "rtmp"), 0)
	}

	// Stable sort: FLV first, then higher level first (mirrors Python sort key).
	sortStreamsStable(out)
	return out
}

func sortByLevelDesc(keys []string, levelOf func(string) int) {
	// Insertion-stable descending sort (small N).
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && levelOf(keys[j]) > levelOf(keys[j-1]); j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
}

func sortStreamsStable(out []Stream) {
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			a, b := out[j-1], out[j]
			// b should come before a?
			bFirst := false
			aFlv := a.Format == "flv"
			bFlv := b.Format == "flv"
			if bFlv && !aFlv {
				bFirst = true
			} else if aFlv == bFlv && b.Level > a.Level {
				bFirst = true
			}
			if !bFirst {
				break
			}
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
}

// RoomInfoPayload fetches webcast/room/info once (mirror _room_info_payload).
func (a *API) RoomInfoPayload(ctx context.Context, roomID, referer string) (map[string]any, error) {
	metrics.Bump("room_info", 1)
	resp, err := a.getBrowser(ctx, WebcastURL+"/webcast/room/info/?aid=1988&room_id="+roomID, fingerprint.KindXHR, referer, nil, true, true)
	if err != nil {
		return nil, err
	}
	data, err := resp.JSONMap()
	if err == nil && data == nil {
		err = errors.New("expected a JSON object")
	}
	if err != nil {
		return nil, &decodeError{err: err}
	}
	return data, nil
}

type decodeError struct{ err error }

func (e *decodeError) Error() string { return e.err.Error() }
func (e *decodeError) Unwrap() error { return errors.Join(e.err, httpclient.ErrTransientResponse) }

// RoomCheckIsUnknown mirrors _room_check_is_unknown.
func RoomCheckIsUnknown(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var rl *RateLimitedError
	if errors.As(err, &rl) {
		return true
	}
	if httpclient.IsTransientTransportError(err) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var decErr *decodeError
	if errors.As(err, &decErr) {
		return true
	}
	text := strings.ToLower(err.Error())
	for _, marker := range []string{"captcha", "challenge", "rate limit", "rate-limit", "429", "403", "503", "waf"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	// Python's non-unknown branch (verified offline) is reachable only for
	// typed application errors; transport/parse failures are unknown.
	return true
}

// ResolveStream mirrors resolve_stream.
func (a *API) ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []Stream, error) {
	if roomID == "" {
		return false, map[string]any{}, nil, nil
	}
	referer := ""
	if user != "" {
		referer = BaseURL + "/@" + user + "/live"
	}
	payload, err := a.RoomInfoPayload(ctx, roomID, referer)
	if err != nil {
		var rl *RateLimitedError
		if errors.As(err, &rl) {
			return false, nil, nil, err
		}
		if RoomCheckIsUnknown(err) {
			return false, nil, nil, err
		}
		return false, map[string]any{}, nil, nil
	}
	if payload == nil {
		return false, map[string]any{}, nil, nil
	}
	statusCode := 0
	if v, ok := payload["status_code"].(float64); ok {
		statusCode = int(v)
	}
	if statusCode != 0 {
		metrics.Bump("room_status_"+strconv.Itoa(statusCode), 1)
	}
	streams := ParseRoomStreams(payload)
	roomData := asMap(payload["data"])
	if roomData == nil {
		roomData = map[string]any{}
	}
	owner := asMap(roomData["owner"])
	if owner == nil {
		owner = map[string]any{}
	}

	if statusCode == 4003110 {
		if len(streams) > 0 && a.hasPlayableStreamFromPage(ctx, payload) {
			return true, payload, streams, nil
		}
		pageUser := asString(owner["display_id"])
		if pageUser == "" {
			pageUser = asString(owner["unique_id"])
		}
		if pageUser == "" {
			pageUser = user
		}
		if len(streams) == 0 {
			if pageUser == "" {
				return false, payload, nil, nil
			}
			fallback, ferr := a.getStreamURLFromPage(ctx, pageUser)
			if ferr != nil {
				return false, nil, nil, ferr
			}
			if fallback == "" {
				return false, payload, nil, nil
			}
			format := "flv"
			if strings.Contains(strings.ToLower(fallback), ".m3u8") {
				format = "hls"
			}
			return true, payload, []Stream{{Label: "Live page", URL: fallback, Format: format}}, nil
		}
		pageRoomID := ""
		if pageUser != "" {
			found, perr := a.getRoomIDFromLivePage(ctx, pageUser)
			if perr != nil {
				return false, nil, nil, perr
			}
			pageRoomID = found
		}
		return pageRoomID != "" && pageRoomID == roomID, payload, streams, nil
	}

	if statusCode != 0 {
		return false, payload, nil, nil
	}
	if st, present := roomData["status"]; present && st != nil {
		if !activeRoomStatus(st) {
			return false, payload, nil, nil
		}
	}
	if len(streams) == 0 {
		return false, payload, nil, nil
	}
	return true, payload, streams, nil
}

func (a *API) hasPlayableStreamFromPage(ctx context.Context, roomInfo map[string]any) bool {
	roomData := asMap(roomInfo["data"])
	if roomData == nil {
		return false
	}
	streamURL := asMap(roomData["stream_url"])
	if streamURL == nil {
		return false
	}
	var sdkData string
	if lc := asMap(streamURL["live_core_sdk_data"]); lc != nil {
		if pd := asMap(lc["pull_data"]); pd != nil {
			sdkData, _ = pd["stream_data"].(string)
		}
	}
	return a.hasPlayableStreamFromRoomData(ctx, streamURL, sdkData)
}

func (a *API) hasPlayableStreamFromRoomData(ctx context.Context, streamURL map[string]any, sdkStreamData string) bool {
	metrics.Bump("cdn_probe", 1)
	candidates := []string{}
	if sdkStreamData != "" {
		var sdRoot map[string]any
		if err := json.Unmarshal([]byte(sdkStreamData), &sdRoot); err == nil && sdRoot != nil {
			if sd := asMap(sdRoot["data"]); sd != nil {
				for key, ev := range sd {
					if strings.ToLower(key) == "ao" {
						continue
					}
					entry := asMap(ev)
					if entry == nil {
						continue
					}
					main := asMap(entry["main"])
					if main == nil {
						continue
					}
					u := asString(main["flv"])
					if u == "" {
						u = asString(main["hls"])
					}
					if u != "" {
						candidates = append(candidates, u)
					}
				}
			}
		}
	}
	if m := asMap(streamURL["flv_pull_url"]); m != nil {
		for _, u := range m {
			if s := asString(u); s != "" {
				candidates = append(candidates, s)
			}
		}
	}
	for _, key := range []string{"hls_pull_url", "rtmp_pull_url"} {
		if s := asString(streamURL[key]); s != "" {
			candidates = append(candidates, s)
		}
	}
	for _, rawURL := range candidates {
		if isOnlyAudioURL(rawURL) {
			continue
		}
		if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, rawURL, nil)
		if err != nil {
			cancel()
			continue
		}
		for k, v := range a.client.HeadersFor(fingerprint.KindMedia, rawURL, "") {
			req.Header.Set(k, v)
		}
		resp, err := a.client.Plain().Do(req)
		if err != nil {
			cancel()
			continue
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			cancel()
			continue
		}
		buf := make([]byte, 1)
		_, readErr := io.ReadFull(resp.Body, buf)
		resp.Body.Close()
		cancel()
		if readErr == nil {
			return true
		}
	}
	return false
}

// CheckAliveBatch mirrors check_alive_batch.
func (a *API) CheckAliveBatch(ctx context.Context, roomIDs []string, chunkSize int) (map[string]bool, error) {
	if chunkSize <= 0 {
		chunkSize = 50
	}
	alive := map[string]bool{}
	identity := a.BrowserIdentity()
	region := identity["region"]
	login := "false"
	if a.hasCookies() {
		login = "true"
	}
	for start := 0; start < len(roomIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(roomIDs) {
			end = len(roomIDs)
		}
		chunk := roomIDs[start:end]
		metrics.Bump("check_alive_batch", 1)
		q := "aid=1988&region=" + region + "&room_ids=" + strings.Join(chunk, ",") + "&user_is_login=" + login
		resp, err := a.getBrowser(ctx, WebcastURL+"/webcast/room/check_alive/?"+q, fingerprint.KindXHR, "", nil, true, true)
		if err != nil {
			if RoomCheckIsUnknown(err) {
				return alive, err
			}
			continue
		}
		data, jerr := resp.JSONMap()
		if jerr != nil {
			if RoomCheckIsUnknown(jerr) {
				return alive, jerr
			}
			continue
		}
		entries, _ := data["data"].([]any)
		if entries == nil {
			return alive, errors.New("the live check returned no rooms")
		}
		for idx, ev := range entries {
			entry := asMap(ev)
			if entry == nil {
				continue
			}
			aliveFlag, _ := entry["alive"].(bool)
			if !aliveFlag {
				continue
			}
			// A numeric room_id is useless here: 19 digits don't fit a float64,
			// so it comes out rounded and matches no account.
			roomID := firstNonEmpty(asString(entry["room_id_str"]), asString(entry["room_id"]), asString(entry["roomId"]), asString(entry["id"]))
			if roomID == "" && len(entries) == len(chunk) && idx < len(chunk) {
				roomID = chunk[idx]
			}
			if roomID != "" {
				alive[roomID] = true
			}
		}
	}
	return alive, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// GetLiveURLs mirrors get_live_urls.
func (a *API) GetLiveURLs(ctx context.Context, roomID, user string) ([]string, error) {
	referer := ""
	if user != "" {
		referer = BaseURL + "/@" + user + "/live"
	}
	data, err := a.RoomInfoPayload(ctx, roomID, referer)
	if err != nil {
		data = map[string]any{}
	}
	if data == nil {
		data = map[string]any{}
	}
	dumped, _ := json.Marshal(data)
	if strings.Contains(string(dumped), "This account is private") {
		return nil, &UserLiveError{Msg: MsgAccountPrivate}
	}
	statusCode := 0
	if v, ok := data["status_code"].(float64); ok {
		statusCode = int(v)
	}
	if statusCode == 4003110 {
		if user != "" {
			fallback, _ := a.getStreamURLFromPage(ctx, user)
			if fallback != "" {
				return []string{fallback}, nil
			}
		}
		return nil, &UserLiveError{Msg: MsgLiveRestriction}
	}
	roomData := asMap(data["data"])
	if roomData == nil {
		roomData = map[string]any{}
	}
	if st, present := roomData["status"]; present && st != nil {
		if !activeRoomStatus(st) {
			return nil, &UserLiveError{Msg: MsgNotCurrentlyLive}
		}
	}
	streams := ParseRoomStreams(data)
	urls := []string{}
	for _, s := range streams {
		urls = append(urls, s.URL)
	}
	return urls, nil
}

// DownloadLiveStream mirrors download_live_stream: emit chunks via callback;
// retries only before the first byte (TLS failures), session refresh between.
func (a *API) DownloadLiveStream(ctx context.Context, liveURL string, emit func([]byte) bool) error {
	for attempt := 0; attempt <= downloadTLSRetries; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, liveURL, nil)
		if err != nil {
			return err
		}
		for k, v := range a.client.HeadersFor(fingerprint.KindMedia, liveURL, "") {
			req.Header.Set(k, v)
		}
		resp, err := a.client.Plain().Do(req)
		if err != nil {
			if isTransientDownloadErr(err, false, attempt) {
				a.RefreshSessions()
				a.sleepDownloadRetry(attempt)
				continue
			}
			return err
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return &HTTPStatusError{Code: resp.StatusCode, URL: liveURL}
		}
		yielded := false
		buf := make([]byte, downloadChunkSize)
		var readErr error
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				yielded = true
				chunk := append([]byte(nil), buf[:n]...)
				if !emit(chunk) {
					resp.Body.Close()
					return nil
				}
			}
			if rerr != nil {
				readErr = rerr
				break
			}
		}
		resp.Body.Close()
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			if isTransientDownloadErr(readErr, yielded, attempt) {
				a.RefreshSessions()
				a.sleepDownloadRetry(attempt)
				continue
			}
			return readErr
		}
		return nil
	}
	return nil
}

func isTransientDownloadErr(err error, yielded bool, attempt int) bool {
	if yielded || attempt >= downloadTLSRetries {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	return httpclient.IsTransientTransportError(err)
}

func (a *API) sleepDownloadRetry(attempt int) {
	delay := downloadRetryBaseS * float64(int(1)<<uint(attempt))
	if delay > downloadRetryMaxS {
		delay = downloadRetryMaxS
	}
	delay += a.randomFloat() * downloadRetryBaseS
	a.sleep(delay)
}
