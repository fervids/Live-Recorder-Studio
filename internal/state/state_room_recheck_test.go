package state

import (
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
)

// The scheduler decides when a cached room is too old from this timestamp, so
// a completed offline check must renew it and Account must expose it.
func TestOfflineCheckRenewsRoomResolvedAt(t *testing.T) {
	s := newTestState(t, nil)
	s.fetchOverride = func(username, _, _ string) liveinfo.Info {
		return liveinfo.Info{Username: username, RoomID: "222"}
	}
	s.insertAccount("alice")
	old := float64(time.Now().Unix()) - 1200
	s.mu.Lock()
	s.accounts["alice"].RoomID = "111"
	s.accounts["alice"].RoomResolvedAt = old
	s.mu.Unlock()

	if ref, _ := s.Account("alice"); ref.RoomResolvedAt != old {
		t.Fatalf("RoomResolvedAt = %v, want %v", ref.RoomResolvedAt, old)
	}
	if _, err := s.CheckAccount("alice", false); err != nil {
		t.Fatal(err)
	}
	if ref, _ := s.Account("alice"); ref.RoomID != "222" || ref.RoomResolvedAt <= old {
		t.Fatalf("after check: %+v, want room 222 and a new timestamp", ref)
	}
}
