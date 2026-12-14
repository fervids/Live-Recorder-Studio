package liveinfo

// Phase 5 ports from tests/test_fix_stale_room.py (stale cached room
// re-resolution) and tests/test_bugfixes.py LiveInfoBugTests (empty avatar
// url_list). internal/liveinfo had no test file before this; the Fetcher's
// NewAPI seam replaces Python's LiveInfoFetcher._api override.

import (
	"context"
	"errors"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

const (
	phase5OldRoom = "7718807701517503284"
	phase5NewRoom = "7718811537510501128"
)

type phase5FakeAPI struct {
	calls        []string
	freshRoom    string
	freshErr     error
	resolveCount int
}

func (f *phase5FakeAPI) GetRoomAndUserFromURL(context.Context, string) (string, string, error) {
	return "itx.saneeeee_", phase5OldRoom, nil
}
func (f *phase5FakeAPI) GetUserFromRoomID(context.Context, string) (string, error) {
	return "itx.saneeeee_", nil
}
func (f *phase5FakeAPI) GetRoomIDFromUser(_ context.Context, user string) (string, error) {
	f.calls = append(f.calls, "get_room_id_from_user:"+user)
	if f.freshErr != nil {
		return "", f.freshErr
	}
	return f.freshRoom, nil
}
func (f *phase5FakeAPI) ResolveStream(_ context.Context, roomID, _ string) (bool, map[string]any, []tiktok.Stream, error) {
	f.calls = append(f.calls, "resolve_stream:"+roomID)
	f.resolveCount++
	if roomID == phase5NewRoom {
		return true, map[string]any{"data": map[string]any{"status": "2", "user_count": float64(254)}},
			[]tiktok.Stream{{URL: "https://cdn.example/new.flv", Format: "flv"}}, nil
	}
	return false, map[string]any{"data": map[string]any{"status": "4"}}, nil, nil
}
func (f *phase5FakeAPI) Close() {}

func phase5Fetcher(api *phase5FakeAPI) *Fetcher {
	return &Fetcher{NewAPI: func() API { return api }}
}

// test_dead_cached_room_reresolves_by_username
func TestPhase5StaleRoomReresolvesByUsername(t *testing.T) {
	api := &phase5FakeAPI{freshRoom: phase5NewRoom}
	info := phase5Fetcher(api).Fetch(context.Background(), "itx.saneeeee_", "", phase5OldRoom)
	if !info.IsLive {
		t.Fatalf("info = %+v, want live via the fresh room", info)
	}
	if info.RoomID != phase5NewRoom {
		t.Errorf("room_id = %q, want the fresh room %q", info.RoomID, phase5NewRoom)
	}
	if info.RawStatus != "2" {
		t.Errorf("raw_status = %q, want 2", info.RawStatus)
	}
	if info.Viewers != 254 {
		t.Errorf("viewers = %d, want 254 from the fresh payload", info.Viewers)
	}
}

// test_same_room_returned_means_no_second_resolve
func TestPhase5StaleRoomSameRoomNoSecondResolve(t *testing.T) {
	api := &phase5FakeAPI{freshRoom: phase5OldRoom}
	info := phase5Fetcher(api).Fetch(context.Background(), "itx.saneeeee_", "", phase5OldRoom)
	if info.IsLive {
		t.Fatal("info live via the same dead room, want offline")
	}
	if api.resolveCount != 1 {
		t.Errorf("resolve calls = %d, want exactly 1 (no second resolve for the same room)", api.resolveCount)
	}
}

// test_reresolve_failure_keeps_affirmative_offline
func TestPhase5StaleRoomReresolveFailureKeepsOffline(t *testing.T) {
	api := &phase5FakeAPI{freshRoom: phase5NewRoom, freshErr: errors.New("Error extracting RoomID")}
	info := phase5Fetcher(api).Fetch(context.Background(), "itx.saneeeee_", "", phase5OldRoom)
	if info.IsLive {
		t.Fatal("info live after failed re-resolution, want affirmative offline")
	}
	if info.IsUnknown {
		t.Error("failed re-resolution marked unknown, want known offline (IsUnknown=false)")
	}
}

// test_empty_avatar_url_list_does_not_abort_parsing
func TestPhase5ParseRoomPayloadEmptyAvatarList(t *testing.T) {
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

func TestPhase5ParseRoomPayloadNilAndNumbers(t *testing.T) {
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
