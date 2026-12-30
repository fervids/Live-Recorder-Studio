package state

import (
	"path/filepath"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

func TestQuickAddRoomIDSurvivesReloadAndResolvesByRoom(t *testing.T) {
	const room = "7283928472938472950"
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	s := New(st, dir, filepath.Join(dir, "cookies.json"))
	var seenRoom string
	s.SetFetchOverrideForTest(func(_, _, roomID string) liveinfo.Info {
		seenRoom = roomID
		return liveinfo.Info{IsLive: true, Username: "realcreator", RoomID: room}
	})
	acc, added, errStr := s.QuickAddRoomID(room, nil)
	if errStr != "" || !added || acc["room_id"] != room {
		t.Fatalf("QuickAddRoomID = %v added=%v err=%q", acc, added, errStr)
	}
	if seenRoom != room {
		t.Fatalf("first check roomID = %q, want %q", seenRoom, room)
	}

	// Simulate restart: stored room_id must still drive checks without expiry.
	s2 := New(st, dir, filepath.Join(dir, "cookies.json"))
	seenRoom = ""
	s2.SetFetchOverrideForTest(func(_, _, roomID string) liveinfo.Info {
		seenRoom = roomID
		return liveinfo.Info{IsLive: true, Username: "realcreator", RoomID: room}
	})
	pub, err := s2.CheckAccount(room, false)
	if err != nil || pub == nil {
		t.Fatalf("CheckAccount after reload = %v err=%v", pub, err)
	}
	if seenRoom != room {
		t.Errorf("post-reload check roomID = %q, want %q", seenRoom, room)
	}
	if pub["room_id"] != room || pub["username"] != room {
		t.Errorf("post-reload account = room_id=%v username=%v, want both %q", pub["room_id"], pub["username"], room)
	}
}
