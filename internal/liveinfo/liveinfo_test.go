package liveinfo

// Phase 5 ports from tests/test_fix_stale_room.py (stale cached room
// re-resolution) and tests/test_bugfixes.py LiveInfoBugTests (empty avatar
// url_list). internal/liveinfo had no test file before this; the Fetcher's
// NewAPI seam replaces Python's LiveInfoFetcher._api override.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

const (
	oldRoom = "7718807701517503284"
	newRoom = "7718811537510501128"
)

type fakeAPI struct {
	calls        []string
	freshRoom    string
	freshErr     error
	freshEnded   bool
	resolveCount int
}

func (f *fakeAPI) GetRoomAndUserFromURL(context.Context, string) (string, string, error) {
	return "itx.saneeeee_", oldRoom, nil
}
func (f *fakeAPI) GetUserFromRoomID(context.Context, string) (string, error) {
	return "itx.saneeeee_", nil
}
func (f *fakeAPI) LookupRoom(_ context.Context, user string) (string, bool, error) {
	f.calls = append(f.calls, "get_room_id_from_user:"+user)
	if f.freshErr != nil {
		return "", false, f.freshErr
	}
	return f.freshRoom, f.freshEnded, nil
}
func (f *fakeAPI) ResolveStream(_ context.Context, roomID, _ string) (bool, map[string]any, []tiktok.Stream, error) {
	f.calls = append(f.calls, "resolve_stream:"+roomID)
	f.resolveCount++
	if roomID == newRoom {
		return true, map[string]any{"data": map[string]any{"status": "2", "user_count": float64(254)}},
			[]tiktok.Stream{{URL: "https://cdn.example/new.flv", Format: "flv"}}, nil
	}
	return false, map[string]any{"data": map[string]any{"status": "4"}}, nil, nil
}
func (f *fakeAPI) Close() {}

func fetcher(api *fakeAPI) *Fetcher {
	return &Fetcher{NewAPI: func() API { return api }}
}

// test_dead_cached_room_reresolves_by_username
func TestStaleRoomReresolvesByUsername(t *testing.T) {
	api := &fakeAPI{freshRoom: newRoom}
	info := fetcher(api).Fetch(context.Background(), "itx.saneeeee_", "", oldRoom)
	if !info.IsLive {
		t.Fatalf("info = %+v, want live via the fresh room", info)
	}
	if info.RoomID != newRoom {
		t.Errorf("room_id = %q, want the fresh room %q", info.RoomID, newRoom)
	}
	if info.RawStatus != "2" {
		t.Errorf("raw_status = %q, want 2", info.RawStatus)
	}
	if info.Viewers != 254 {
		t.Errorf("viewers = %d, want 254 from the fresh payload", info.Viewers)
	}
}

// test_same_room_returned_means_no_second_resolve
func TestStaleRoomSameRoomNoSecondResolve(t *testing.T) {
	api := &fakeAPI{freshRoom: oldRoom}
	info := fetcher(api).Fetch(context.Background(), "itx.saneeeee_", "", oldRoom)
	if info.IsLive {
		t.Fatal("info live via the same dead room, want offline")
	}
	if api.resolveCount != 1 {
		t.Errorf("resolve calls = %d, want exactly 1 (no second resolve for the same room)", api.resolveCount)
	}
}

func TestStaleRoomReresolveUnansweredIsUnknown(t *testing.T) {
	api := &fakeAPI{freshErr: &tiktok.RateLimitedError{Msg: "HTTP 429"}}
	if info := fetcher(api).Fetch(context.Background(), "itx.saneeeee_", "", oldRoom); !info.IsUnknown || !info.RoomEnded {
		t.Fatalf("info = %+v, want unknown", info)
	}
}

// test_reresolve_failure_keeps_affirmative_offline
func TestStaleRoomReresolveFailureKeepsOffline(t *testing.T) {
	api := &fakeAPI{freshRoom: newRoom, freshErr: errors.New("Error extracting RoomID")}
	info := fetcher(api).Fetch(context.Background(), "itx.saneeeee_", "", oldRoom)
	if info.IsLive {
		t.Fatal("info live after failed re-resolution, want affirmative offline")
	}
	if info.IsUnknown {
		t.Error("failed re-resolution marked unknown, want known offline (IsUnknown=false)")
	}
}

func TestLookupFirst(t *testing.T) {
	cases := []struct {
		name                     string
		api                      fakeAPI
		live, unknown, unchanged bool
		resolves                 int
	}{
		{"same room, ended: one request", fakeAPI{freshRoom: oldRoom, freshEnded: true}, false, false, true, 0},
		{"new room, live", fakeAPI{freshRoom: newRoom}, true, false, false, 1},
		{"new room, already ended", fakeAPI{freshRoom: "5", freshEnded: true}, false, false, false, 1},
		{"same room, not known to have ended", fakeAPI{freshRoom: oldRoom}, false, false, false, 1},
		{"lookup failed: cached room", fakeAPI{freshErr: errors.New("Error extracting RoomID")}, false, false, false, 1},
		{"lookup unanswered: unknown, not offline", fakeAPI{freshErr: fmt.Errorf("x: %w", httpclient.ErrTransientResponse)}, false, true, false, 1},
		{"refused: unknown, not offline", fakeAPI{freshErr: &tiktok.RateLimitedError{Msg: "HTTP 403"}}, false, true, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := fetcher(&c.api)
			f.LookupFirst = true
			info := f.Fetch(context.Background(), "itx.saneeeee_", "", oldRoom)
			if info.IsLive != c.live || info.IsUnknown != c.unknown || info.Unchanged != c.unchanged {
				t.Errorf("info = %+v", info)
			}
			if lookups := len(c.api.calls) - c.api.resolveCount; lookups != 1 || c.api.resolveCount != c.resolves {
				t.Errorf("calls = %v, want 1 lookup and %d room checks", c.api.calls, c.resolves)
			}
		})
	}
}

// test_empty_avatar_url_list_does_not_abort_parsing
func TestParseRoomPayloadEmptyAvatarList(t *testing.T) {
	payload := map[string]any{"data": map[string]any{
		"status": "2",
		"owner":  map[string]any{"display_id": "creator", "avatar_large": map[string]any{"url_list": []any{}}},
		"cover":  map[string]any{"url_list": []any{"https://cdn/cover.jpg"}},
	}}
	info := ParseRoomPayload(payload, "42")
	if info.CoverURL != "https://cdn/cover.jpg" {
		t.Errorf("cover = %q, want the cover url (empty avatar list must not abort parsing)", info.CoverURL)
	}
	if info.RawStatus != "2" {
		t.Errorf("raw_status = %q, want 2", info.RawStatus)
	}
	if info.AvatarURL != "" {
		t.Errorf("avatar = %q, want empty for an empty url_list", info.AvatarURL)
	}
}

func TestParseRoomPayloadNilAndNumbers(t *testing.T) {
	info := ParseRoomPayload(nil, "99")
	if info.RoomID != "99" || info.Username != "" || info.Viewers != 0 {
		t.Errorf("nil payload info = %+v, want only the room id preserved", info)
	}
	payload := map[string]any{"data": map[string]any{
		"status": "2",
		"owner":  map[string]any{"display_id": "creator"},
		"stats":  map[string]any{"user_count": "1.2K"},
	}}
	info = ParseRoomPayload(payload, "42")
	if info.Viewers != 1200 {
		t.Errorf("viewers = %d, want 1200 for 1.2K", info.Viewers)
	}
}

func TestRestricted(t *testing.T) {
	for _, c := range []struct {
		payload map[string]any
		want    bool
	}{
		{map[string]any{"status_code": float64(4003110)}, true},
		{map[string]any{"data": map[string]any{"status": float64(2)}}, true},
		{map[string]any{"data": map[string]any{"status": float64(4)}}, false},
		{nil, false},
	} {
		if got := restricted(c.payload); got != c.want {
			t.Errorf("restricted(%v) = %v", c.payload, got)
		}
	}
}
