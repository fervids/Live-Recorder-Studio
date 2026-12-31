package state

import (
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

func TestDeadStreamBacksOffAutoRecord(t *testing.T) {
	s := newTestState(t, func(p *store.Payload) {})
	s.insertAccount("alice")
	s.mu.Lock()
	s.accounts["alice"].AutoRecord = true
	s.mu.Unlock()
	fail := func() {
		s.onJobEvent("alice", "finished", map[string]any{
			"stats": recorder.Stats{Status: "error", Message: "Stream ended with no data."},
		}, nil)
	}
	fail()
	if s.deadRetryAt["alice"] != 0 {
		t.Fatal("first failure must retry at once")
	}
	fail()
	if wait := s.deadRetryAt["alice"] - epochNow(); wait < 100 || wait > 121 {
		t.Fatalf("second failure wait = %v, want ~120s", wait)
	}
	if s.StartRecording("alice", true) != nil {
		t.Fatal("auto-record started during backoff")
	}
	for range 20 {
		fail()
	}
	if wait := s.deadRetryAt["alice"] - epochNow(); wait > 1801 {
		t.Fatalf("wait = %v, want capped at 1800s", wait)
	}
}
