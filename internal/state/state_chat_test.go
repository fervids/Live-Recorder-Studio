package state

import (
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
}
