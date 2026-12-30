package server

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

func newQuickAddTestServer(t *testing.T, fn func(username, liveURL, roomID string) liveinfo.Info) *httptest.Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	appState.SetFetchOverrideForTest(fn)
	srv := New(appState, fstest.MapFS{"index.html": {Data: []byte("<html>studio</html>")}}, false, t.TempDir())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func TestQuickAddByRoomID(t *testing.T) {
	const room = "7283928472938472950"
	var gotUser, gotRoom string
	ts := newQuickAddTestServer(t, func(username, _, roomID string) liveinfo.Info {
		gotUser, gotRoom = username, roomID
		return liveinfo.Info{IsLive: true, Username: "realcreator", RoomID: room, Viewers: 9}
	})

	for _, input := range []string{room, "https://www.tiktok.com/live?room_id=" + room} {
		code, out, _ := call(t, ts, "POST", "/api/accounts/quick-add", `{"username":"`+input+`"}`)
		if code != 200 {
			t.Fatalf("quick-add %q = %d %v", input, code, out)
		}
		acc, _ := out["account"].(map[string]any)
		if gotRoom != room {
			t.Errorf("quick-add %q: fetch roomID = %q, want %q", input, gotRoom, room)
		}
		if gotUser != room {
			t.Errorf("quick-add %q: fetch username = %q, want room placeholder %q", input, gotUser, room)
		}
		if acc["room_id"] != room || acc["live"] != true {
			t.Errorf("quick-add %q: account = %v, want room_id=%q live=true", input, acc, room)
		}
		if acc["username"] != room {
			t.Errorf("quick-add %q: username = %v, want stable %q key", input, acc["username"], room)
		}
	}

	code, list, _ := call(t, ts, "GET", "/api/accounts", "")
	if code != 200 {
		t.Fatalf("list = %d %v", code, list)
	}
	accounts, _ := list["accounts"].([]any)
	if len(accounts) != 1 {
		t.Errorf("account count = %d, want 1 (room ID and URL share one account)", len(accounts))
	}
}

func TestQuickAddRoomIDCancelAndExisting(t *testing.T) {
	const room = "7283928472938472950"
	ts := newQuickAddTestServer(t, func(_, _, roomID string) liveinfo.Info {
		return liveinfo.Info{IsLive: false, RoomID: roomID}
	})
	code, out, _ := call(t, ts, "POST", "/api/accounts/quick-add", `{"username":"`+room+`"}`)
	if code != 200 || out["added"] != true {
		t.Fatalf("first room quick-add = %d %v, want added", code, out)
	}
	code, out, _ = call(t, ts, "POST", "/api/accounts/quick-add", `{"username":"`+room+`"}`)
	if code != 200 || out["added"] != false {
		t.Fatalf("repeat room quick-add = %d %v, want added=false", code, out)
	}
}

func TestQuickAddUsernameBehaviorUnchanged(t *testing.T) {
	var gotUser, gotRoom string
	ts := newQuickAddTestServer(t, func(username, _, roomID string) liveinfo.Info {
		gotUser, gotRoom = username, roomID
		return liveinfo.Info{IsLive: true, Username: username, RoomID: "999"}
	})
	cases := []struct {
		input string
		want  string
	}{
		{"@Alice", "Alice"},
		{"https://www.tiktok.com/@bob/live", "bob"},
	}
	for _, tc := range cases {
		code, out, _ := call(t, ts, "POST", "/api/accounts/quick-add", `{"username":"`+tc.input+`"}`)
		if code != 200 {
			t.Fatalf("quick-add %q = %d %v", tc.input, code, out)
		}
		if gotUser != tc.want || gotRoom != "" {
			t.Errorf("quick-add %q: fetch = (%q, %q), want (%q, \"\")", tc.input, gotUser, gotRoom, tc.want)
		}
	}
}
