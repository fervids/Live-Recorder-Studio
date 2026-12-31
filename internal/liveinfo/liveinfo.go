// Package liveinfo is the Go counterpart of src/gui/live_info.py.
package liveinfo

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Info mirrors the LiveInfo dataclass.
type Info struct {
	IsLive    bool
	IsUnknown bool
	RoomID    string
	Username  string
	Nickname  string
	Title     string
	Viewers   int64
	Shares    int64
	CoverURL  string
	AvatarURL string
	LiveURL   string
	LiveURLs  []string
	Streams   []tiktok.Stream
	Error     string
	RawStatus string
	// Unchanged means the cached room is still the latest one and has ended;
	// the profile fields are not filled in.
	Unchanged bool
	// StartedAt is when the room was created (epoch seconds), 0 if not given.
	StartedAt int64
	// RoomEnded comes with IsUnknown: the known room is over, but looking up a
	// newer one failed.
	RoomEnded bool
}

func pickStr(vals ...any) string {
	for _, v := range vals {
		if v == nil {
			continue
		}
		s, _ := v.(string)
		fs := fmt.Sprint(v)
		_ = fs
		if s != "" {
			return s
		}
		if fv, ok := v.(float64); ok && fv != 0 {
			return strconv.FormatInt(int64(fv), 10)
		}
	}
	return ""
}

func pickNum(vals ...any) any {
	for _, v := range vals {
		if v != nil && v != "" {
			return v
		}
	}
	return nil
}

func avatarURL(v any) string {
	if m, ok := v.(map[string]any); ok {
		if list, ok := m["url_list"].([]any); ok {
			for _, u := range list {
				if s, ok := u.(string); ok && strings.TrimSpace(s) != "" {
					return s
				}
			}
		}
		if s, ok := m["url"].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func parseInt(v any) int64 {
	switch t := v.(type) {
	case nil:
		return 0
	case bool:
		if t {
			return 1
		}
		return 0
	case float64:
		return int64(t)
	case string:
		s := strings.TrimSpace(strings.ReplaceAll(t, ",", ""))
		if s == "" {
			return 0
		}
		if strings.HasSuffix(s, "K") || strings.HasSuffix(s, "k") {
			f, err := strconv.ParseFloat(s[:len(s)-1], 64)
			if err != nil {
				return 0
			}
			return int64(f * 1000)
		}
		if strings.HasSuffix(s, "M") || strings.HasSuffix(s, "m") {
			f, err := strconv.ParseFloat(s[:len(s)-1], 64)
			if err != nil {
				return 0
			}
			return int64(f * 1_000_000)
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0
		}
		return int64(f)
	}
	return 0
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// ParseRoomPayload mirrors parse_room_payload.
func ParseRoomPayload(data map[string]any, roomID string) Info {
	info := Info{RoomID: roomID}
	if data == nil {
		return info
	}
	room := asMap(data["data"])
	if room == nil {
		return info
	}
	owner := asMap(room["owner"])
	if owner == nil {
		owner = map[string]any{}
	}
	stats := asMap(room["stats"])
	if stats == nil {
		stats = asMap(room["room_stats"])
	}
	if stats == nil {
		stats = map[string]any{}
	}
	info.Username = pickStr(owner["display_id"], owner["unique_id"], room["owner_display_id"])
	info.Nickname = pickStr(owner["nickname"], owner["display_id"])
	info.Title = pickStr(room["title"], room["live_title"], room["desc"])
	info.Viewers = parseInt(pickNum(stats["user_count"], stats["viewer_count"], room["user_count"], room["viewer_count"], room["audience_count"]))
	info.AvatarURL = pickStr(
		avatarURL(owner["avatar_large"]),
		avatarURL(owner["avatar_medium"]),
		avatarURL(owner["avatar_thumb"]),
		asStr(owner["avatar_url"]),
	)
	cover := room["cover"]
	if cover == nil {
		cover = room["cover_url"]
	}
	if m := asMap(cover); m != nil {
		if lst, ok := m["url_list"].([]any); ok && len(lst) > 0 {
			info.CoverURL = asStr(lst[0])
		}
		if info.CoverURL == "" {
			info.CoverURL = asStr(m["url"])
		}
	} else if s, ok := cover.(string); ok {
		info.CoverURL = s
	}
	if info.CoverURL == "" {
		if stream := asMap(room["stream_url"]); stream != nil {
			if c2 := asMap(stream["cover"]); c2 != nil {
				if lst, ok := c2["url_list"].([]any); ok && len(lst) > 0 {
					info.CoverURL = asStr(lst[0])
				}
			}
		}
	}
	if v, ok := room["create_time"].(float64); ok {
		info.StartedAt = int64(v)
	}
	if room["status"] != nil {
		info.RawStatus = fmt.Sprint(room["status"])
	}
	return info
}

// API is the subset of tiktok.API the fetcher needs (test seam).
type API interface {
	GetRoomAndUserFromURL(ctx context.Context, url string) (string, string, error)
	GetUserFromRoomID(ctx context.Context, roomID string) (string, error)
	LookupRoom(ctx context.Context, user string) (roomID string, ended bool, err error)
	ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error)
	Close()
}

// Fetcher mirrors LiveInfoFetcher.fetch. NewAPI builds the API client
// (pooling/warming lives in the state layer's fetcher implementation).
type Fetcher struct {
	NewAPI func() API
	// LookupFirst suits accounts last seen offline: one username lookup is
	// enough when the cached room is still the latest one and has ended.
	LookupFirst bool
}

func restricted(payload map[string]any) bool {
	if code, _ := payload["status_code"].(float64); code == 4003110 {
		return true
	}
	data := asMap(payload["data"])
	return data != nil && data["status"] != nil && fmt.Sprint(data["status"]) == "2"
}

// roomNotFound reports a lookup that was answered: there is no room.
func roomNotFound(err error) bool {
	if errors.Is(err, httpclient.ErrTransientResponse) {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "error extracting roomid") ||
		(strings.Contains(msg, "room id") && strings.Contains(msg, "error")) ||
		strings.Contains(msg, "never") || strings.Contains(msg, "not found")
}

// Fetch mirrors fetch() (never panics; errors fold into Info).
func (f *Fetcher) Fetch(ctx context.Context, username, liveURL, roomID string) Info {
	var api API
	if f.NewAPI != nil {
		api = f.NewAPI()
	}
	if api == nil {
		return Info{IsUnknown: true, Error: "no API client available"}
	}
	defer api.Close()

	info := Info{}
	defer func() {
		// Mirror fetch()'s finally-release (close handled above).
	}()

	resolvedUser := username
	resolvedRoom := roomID

	if liveURL != "" && resolvedUser == "" && resolvedRoom == "" {
		user, room, err := api.GetRoomAndUserFromURL(ctx, liveURL)
		if err != nil {
			info.IsUnknown = true
			info.Error = err.Error()
			return info
		}
		resolvedUser, resolvedRoom = user, room
	}
	if resolvedUser == "" && resolvedRoom != "" {
		if user, err := api.GetUserFromRoomID(ctx, resolvedRoom); err == nil {
			resolvedUser = user
		} else {
			resolvedUser = username
		}
	}
	// lookErr is a room lookup that got no answer: a cached room that has ended
	// then proves nothing.
	var lookErr error
	lookedUp := f.LookupFirst && roomID != "" && username != ""
	if lookedUp {
		room, ended, err := api.LookupRoom(ctx, username)
		var limited *tiktok.RateLimitedError
		if errors.As(err, &limited) {
			return Info{Username: username, IsUnknown: true, Error: err.Error()}
		}
		if ended && room == roomID {
			return Info{Username: username, RoomID: roomID, Unchanged: true}
		}
		if err != nil && !roomNotFound(err) {
			lookErr = err
		}
		if err == nil && room != "" {
			resolvedRoom = room
		}
	}
	if resolvedRoom == "" && resolvedUser != "" {
		room, _, err := api.LookupRoom(ctx, resolvedUser)
		if err != nil || room == "" {
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			roomLookupOffline := err != nil && roomNotFound(err)
			info.Username = resolvedUser
			info.IsUnknown = !roomLookupOffline
			if !roomLookupOffline {
				info.Error = msg
			}
			return info
		}
		resolvedRoom = room
	}
	if resolvedRoom == "" {
		info.Username = resolvedUser
		info.Error = "Could not resolve room. User may have never been live."
		return info
	}

	alive, payload, streams, err := api.ResolveStream(ctx, resolvedRoom, resolvedUser)
	if err != nil {
		info.IsUnknown = true
		info.Error = err.Error()
		return info
	}

	// Stale caller-supplied room re-resolution branch.
	if !alive && !lookedUp && roomID != "" && resolvedUser != "" {
		freshRoom, _, ferr := api.LookupRoom(ctx, resolvedUser)
		if ferr != nil && !roomNotFound(ferr) {
			lookErr = ferr
		}
		if ferr == nil && freshRoom != "" && freshRoom != resolvedRoom {
			resolvedRoom = freshRoom
			alive2, payload2, streams2, err2 := api.ResolveStream(ctx, resolvedRoom, resolvedUser)
			if err2 != nil {
				info.IsUnknown = true
				info.Error = err2.Error()
				return info
			}
			alive, payload, streams = alive2, payload2, streams2
		}
	}

	if !alive && lookErr != nil {
		return Info{Username: resolvedUser, IsUnknown: true, RoomEnded: true, Error: lookErr.Error()}
	}

	info.IsLive = alive
	info.Username = resolvedUser
	info.RoomID = resolvedRoom
	info.Streams = streams
	if streams != nil {
		for _, s := range streams {
			if s.URL != "" {
				info.LiveURLs = append(info.LiveURLs, s.URL)
			}
		}
	}
	if payload != nil {
		parsed := ParseRoomPayload(payload, resolvedRoom)
		if parsed.Username != "" {
			info.Username = parsed.Username
		}
		if parsed.Nickname != "" {
			info.Nickname = parsed.Nickname
		}
		info.Title = parsed.Title
		info.Viewers = parsed.Viewers
		info.CoverURL = parsed.CoverURL
		info.AvatarURL = parsed.AvatarURL
		info.RawStatus = parsed.RawStatus
		info.StartedAt = parsed.StartedAt
	}
	// Live according to TikTok but no stream for us: say so instead of a
	// silent "offline".
	if !alive && restricted(payload) {
		info.Error = "LIVE is restricted by TikTok. Adding cookies may allow recording."
	}
	if len(info.LiveURLs) > 0 {
		flv := []string{}
		for _, u := range info.LiveURLs {
			if strings.Contains(u, ".flv") {
				flv = append(flv, u)
			}
		}
		if len(flv) > 0 {
			info.LiveURL = flv[len(flv)-1]
		} else {
			info.LiveURL = info.LiveURLs[0]
		}
	}
	return info
}
