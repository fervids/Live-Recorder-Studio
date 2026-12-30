package state

import (
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
)

func TestChecksWithoutPayloadKeepProfile(t *testing.T) {
	s := newTestState(t, nil)
	info := liveinfo.Info{Username: "alice", RoomID: "7", Nickname: "Alice", Title: "Hello"}
	s.fetchOverride = func(string, string, string) liveinfo.Info { return info }
	s.AddAccount("alice")
	if _, err := s.CheckAccount("alice", false); err != nil {
		t.Fatal(err)
	}
	for name, next := range map[string]liveinfo.Info{
		"unchanged": {Username: "alice", RoomID: "7", Unchanged: true},
		"refused":   {Username: "alice", IsUnknown: true, Error: "HTTP 403"},
	} {
		info = next
		if _, err := s.CheckAccount("alice", false); err != nil {
			t.Fatal(err)
		}
		if acc := s.PublicAccount("alice"); acc["nickname"] != "Alice" || acc["title"] != "Hello" || acc["live"] != false {
			t.Fatalf("%s: account = %v, want nickname and title kept", name, acc)
		}
	}
}
