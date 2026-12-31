package state

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/fervids/Live-Recorder-Studio/internal/eulerchat"
	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
)

func TestChatPerCreator(t *testing.T) {
	var connections atomic.Int32
	closed := make(chan struct{}, 4)
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		connections.Add(1)
		_ = websocket.Message.Send(ws, `{"type":"WebcastChatMessage","data":{"user":{"nickname":"Ann"},"comment":"hi"}}`)
		var hold []byte
		_ = websocket.Message.Receive(ws, &hold)
		closed <- struct{}{}
	}))
	defer srv.Close()
	old := eulerchat.Endpoint
	eulerchat.Endpoint = "ws" + strings.TrimPrefix(srv.URL, "http")
	defer func() { eulerchat.Endpoint = old }()

	out := t.TempDir()
	s := newTestState(t, nil)
	s.AddAccount("alice")
	s.ApplySettings(map[string]any{"euler_api_key": "k", "output_dir": out, "proxy": ""})
	job := recorder.NewJob(&recorder.Job{Username: "alice"})

	s.syncChat("alice", job, "recording")
	if len(s.chats) != 0 {
		t.Fatal("chat started for a creator who has it off")
	}
	s.UpdateAccount("alice", map[string]any{"save_chat": true})
	s.syncChat("alice", job, "starting")
	if len(s.chats) != 0 {
		t.Fatal("chat started before video was recording")
	}
	events := s.Subscribe()
	defer s.Unsubscribe(events)
	s.syncChat("alice", job, "recording")
	s.syncChat("alice", job, "recording")
	chat := s.chats[job]
	if chat == nil {
		t.Fatal("chat did not start")
	}
	defer chat.Close()

	file := filepath.Join(out, "alice", "rec.mp4")
	stats := recorder.Stats{OutputFile: file, StartedAt: float64(time.Now().Unix() - 5)}
	saved := recordings.CompanionPath(file, recordings.ChatSuffix)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		s.saveChat(job, stats)
		if got, _ := eulerchat.Read(saved); len(got) == 1 && got[0].Text == "hi" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("chat was not saved beside the recording")
		}
	}

	for sent := false; !sent; {
		select {
		case ev := <-events:
			if ev["type"] == "chat" {
				got := ev["messages"].([]eulerchat.Message)
				if ev["username"] != "alice" || len(got) != 1 || got[0].Text != "hi" {
					t.Errorf("chat event = %v", ev)
				}
				sent = true
			}
		case <-time.After(5 * time.Second):
			t.Fatal("chat was not sent to the window")
		}
	}

	s.syncChat("alice", job, "converting")
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("chat stayed connected after recording ended")
	}
	s.syncChat("alice", job, "recording")
	if n := connections.Load(); n != 1 {
		t.Errorf("connections = %d, want 1", n)
	}

	// A plan limit pauses chat for later recordings too.
	s.chatEnded("alice", "k", eulerchat.CodeLimit)
	next := recorder.NewJob(&recorder.Job{Username: "alice"})
	s.syncChat("alice", next, "recording")
	if s.chats[next] != nil {
		t.Error("chat connected during the limit pause")
	}

	// A key verified afterwards may belong to a bigger plan.
	s.ApplySettings(map[string]any{"euler_api_key": "k2"})
	after := recorder.NewJob(&recorder.Job{Username: "alice"})
	s.syncChat("alice", after, "recording")
	if s.chats[after] == nil {
		t.Fatal("chat still paused after a new key")
	}
	defer s.chats[after].Close()

	// A proxy set while recording must end the direct connection.
	for connections.Load() < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	s.ApplySettings(map[string]any{"proxy": "http://127.0.0.1:9"})
	s.syncChat("alice", after, "recording")
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("chat stayed connected without the proxy")
	}
}

func TestDeadChatKeyTellsTheWindow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer srv.Close()
	old := eulerchat.APIBase
	eulerchat.APIBase = srv.URL
	defer func() { eulerchat.APIBase = old }()
	s := newTestState(t, nil)
	s.ApplySettings(map[string]any{"euler_api_key": "k"})
	events := s.Subscribe()
	defer s.Unsubscribe(events)
	s.chatEnded("alice", "k", eulerchat.CodeBadKey)
	if got := s.SettingString("euler_api_key"); got != "" {
		t.Errorf("key = %q, want it removed", got)
	}
	if ev := <-events; ev["type"] != "euler_key_removed" {
		t.Errorf("first event = %v, want euler_key_removed", ev["type"])
	}
}

func TestSetChatViewers(t *testing.T) {
	s := newTestState(t, nil)
	s.accounts["a"] = &Account{Username: "a", Live: true, Viewers: 5}
	s.setChatViewers("a", []eulerchat.Message{{Type: "viewers", Count: 7}, {Type: "chat"}, {Type: "viewers", Count: 9}})
	if got := s.accounts["a"].Viewers; got != 9 {
		t.Errorf("viewers = %d, want 9", got)
	}
	s.accounts["a"].Live = false
	s.setChatViewers("a", []eulerchat.Message{{Type: "viewers", Count: 3}})
	if got := s.accounts["a"].Viewers; got != 9 {
		t.Errorf("offline viewers = %d, want 9", got)
	}
}

func TestWatchChatNeedsLiveChatAccount(t *testing.T) {
	s := newTestState(t, nil)
	s.accounts["a"] = &Account{Username: "a", Live: true}
	s.WatchChat("a") // chat off, no key
	s.WatchChat("nobody")
	if s.watch != nil {
		t.Error("watching a creator that did not ask for chat")
	}
}
