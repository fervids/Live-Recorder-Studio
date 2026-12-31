package state

import (
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

func TestInsertInvalidUsername(t *testing.T) {
	s := newTestState(t, nil)
	// "!!!" survives neither parse_input's fallback split nor sanitize.
	if pub, created := s.insertAccount("!!!"); pub != nil || created {
		t.Errorf("insert invalid = %v created=%v, want nil/false", pub, created)
	}
	if s.AccountCount() != 0 {
		t.Errorf("count = %d after invalid insert", s.AccountCount())
	}
}

func checkWithTimeout(t *testing.T, s *State, name string) map[string]any {
	t.Helper()
	type res struct {
		pub map[string]any
		err error
	}
	ch := make(chan res, 1)
	go func() {
		pub, err := s.CheckAccount(name, false)
		ch <- res{pub, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("CheckAccount err: %v", r.err)
		}
		return r.pub
	case <-time.After(15 * time.Second):
		t.Fatal("CheckAccount deadlocked (>15s)")
		return nil
	}
}

func TestCheckAccountAppliesLiveResult(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	s.fetchOverride = func(username, liveURL, roomID string) liveinfo.Info {
		return liveinfo.Info{
			IsLive: true, Username: "alice", RoomID: "999",
			Viewers: 42, Title: "Hello live",
			Streams: []tiktok.Stream{{Label: "SD", URL: "https://cdn/x.flv", Format: "flv"}},
		}
	}
	pub := checkWithTimeout(t, s, "alice")
	if pub == nil || pub["live"] != true || pub["viewers"] != int64(42) || pub["room_id"] != "999" {
		t.Fatalf("after live check: %v", pub)
	}
	if streams, _ := pub["streams"].([]tiktok.Stream); len(streams) != 1 {
		t.Errorf("streams = %v", pub["streams"])
	}
	if pub["last_checked"] == int64(0) {
		t.Error("last_checked not set")
	}

	// Unknown outcome must not clear a known-live account or its cached streams.
	s.fetchOverride = func(username, liveURL, roomID string) liveinfo.Info {
		return liveinfo.Info{IsUnknown: true, Error: "boom"}
	}
	pub = checkWithTimeout(t, s, "alice")
	if pub["live"] != true {
		t.Errorf("unknown check cleared live state: %v", pub)
	}
	if pub["error"] != "boom" {
		t.Errorf("unknown error = %v", pub["error"])
	}
	if streams, _ := pub["streams"].([]tiktok.Stream); len(streams) != 1 || streams[0].URL != "https://cdn/x.flv" {
		t.Errorf("unknown check cleared cached streams: %v", pub["streams"])
	}
}

func TestQuickAddInvalid(t *testing.T) {
	s := newTestState(t, nil)
	acc, added, errStr := s.QuickAddAndResolve("!!!", nil)
	if acc != nil || added || errStr != "" {
		t.Errorf("quick-add invalid = %v %v %q", acc, added, errStr)
	}
}

func TestRecordingEndSchedulesACheck(t *testing.T) {
	for _, c := range []struct {
		status, msg string
		soon        bool
	}{
		{"done", "", true},
		{"error", "@alice is not live right now.", true},
		{"error", "open C:/rec/a.flv: Access is denied.", false},
	} {
		s := newTestState(t, nil)
		s.AddAccount("alice")
		s.nextCheck["alice"] = epochNow() + 600
		s.onJobEvent("alice", "finished", map[string]any{"stats": recorder.Stats{Status: c.status, Message: c.msg}}, nil)
		if soon := s.nextCheck["alice"]-epochNow() <= 10; soon != c.soon {
			t.Errorf("%s %q: rechecked soon = %v, want %v", c.status, c.msg, soon, c.soon)
		}
	}
}

func TestEndedRoomIsNotKeptLiveByAFailedLookup(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	s.accounts["alice"].Live = true
	s.fetchOverride = func(string, string, string) liveinfo.Info {
		return liveinfo.Info{IsUnknown: true, RoomEnded: true, Error: "boom"}
	}
	if pub := checkWithTimeout(t, s, "alice"); pub["live"] != false || pub["error"] != "boom" {
		t.Fatalf("live = %v error = %v, want false and boom", pub["live"], pub["error"])
	}
}

func TestLiveAlreadyRunningWhenAddedIsNotALateDetection(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	s.fetchOverride = func(string, string, string) liveinfo.Info {
		return liveinfo.Info{IsLive: true, Username: "alice", RoomID: "9", StartedAt: time.Now().Unix() - 7200}
	}
	metrics.Reset()
	checkWithTimeout(t, s, "alice")
	if got := metrics.Snapshot()["detect_count"]; got != nil {
		t.Fatalf("detect_count = %v, want none", got)
	}
}

func TestLateDetectionIsCountedAsMissed(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	start := time.Now().Unix() - 300
	s.accounts["alice"].LastChecked = start + 100
	s.fetchOverride = func(string, string, string) liveinfo.Info {
		return liveinfo.Info{IsLive: true, Username: "alice", RoomID: "9", StartedAt: start}
	}
	metrics.Reset()
	checkWithTimeout(t, s, "alice")
	if got := metrics.Snapshot()["detect_missed"]; got != float64(1) {
		t.Fatalf("detect_missed = %v, want 1", got)
	}
}

func TestHandEnteredRoomCountsAsStale(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	s.accounts["alice"].RoomID = "7"
	if ref, _ := s.Account("alice"); ref.RoomResolvedAt != 1 {
		t.Fatalf("RoomResolvedAt = %v, want 1", ref.RoomResolvedAt)
	}
}
