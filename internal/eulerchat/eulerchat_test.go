package eulerchat

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

const bundle = `{"messages":[
 {"type":"workerInfo","data":{}},
 {"type":"WebcastLikeMessage","data":{"count":3,"total":"120"}},
 {"type":"WebcastChatMessage","data":{"user":{"nickname":"Ann","avatarThumb":{"urlList":["http://no","https://pic/a"]}},"comment":"hi"}},
 {"type":"WebcastGiftMessage","data":{"user":{"uniqueId":"bo"},"repeatCount":2,"repeatEnd":0,"giftDetails":{"giftName":"Rose","giftType":1,"diamondCount":1}}},
 {"type":"WebcastGiftMessage","data":{"user":{"uniqueId":"bo"},"repeatCount":"5","repeatEnd":1,"giftDetails":{"giftName":"Rose","giftType":1,"diamondCount":1}}}
]}`

func TestParseViewers(t *testing.T) {
	got := Parse([]byte(`{"messages":[{"type":"WebcastRoomUserSeqMessage","data":{"viewerCount":603,"totalUser":15867}},{"type":"WebcastRoomUserSeqMessage","data":{}}]}`))
	if len(got) != 1 || got[0].Type != "viewers" || got[0].Count != 603 {
		t.Errorf("viewers = %+v", got)
	}
}

func TestParseLikes(t *testing.T) {
	got := Parse([]byte(`{"messages":[{"type":"WebcastLikeMessage","data":{"count":15,"total":"48210"}},{"type":"WebcastLikeMessage","data":{"likeCount":2,"totalLikeCount":48212}},{"type":"WebcastLikeMessage","data":{"count":1}}]}`))
	if len(got) != 2 || got[0].Type != "likes" || got[0].Count != 48210 || got[1].Count != 48212 {
		t.Errorf("likes = %+v", got)
	}
}

func TestCaptureAndSave(t *testing.T) {
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		q := ws.Request().URL.Query()
		if q.Get("uniqueId") != "alice" || q.Get("apiKey") != "k" {
			return
		}
		_ = websocket.Message.Send(ws, bundle)
		var hold []byte
		_ = websocket.Message.Receive(ws, &hold)
	}))
	defer srv.Close()
	old := Endpoint
	Endpoint = "ws" + strings.TrimPrefix(srv.URL, "http")
	defer func() { Endpoint = old }()

	dir := t.TempDir()
	spool, dest := filepath.Join(dir, "spool"), filepath.Join(dir, "a.chat.jsonl")
	c := Start("k", "alice", spool, func([]Message) {}, func(int) {})
	defer c.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if got, _ := Read(spool); len(got) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no messages captured")
		}
	}
	start := float64(time.Now().Unix() - 10)
	if n, err := c.Save(dest, start); err != nil || n != 2 {
		t.Fatalf("Save = %d, %v", n, err)
	}
	got, err := Read(dest)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].User != "Ann" || got[0].Text != "hi" || got[0].Avatar != "https://pic/a" || got[1].Avatar != "" || got[0].T < 9 || got[0].At != 0 {
		t.Errorf("chat = %+v", got[0])
	}
	if got[1].Gift != "Rose" || got[1].Count != 5 || got[1].Diamonds != 5 {
		t.Errorf("gift = %+v", got[1])
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Error("spool left behind")
	}
}

func TestStopsReconnecting(t *testing.T) {
	for _, tc := range []struct{ close, connections int }{
		{CodeLimit, 1}, {CodeStreamEnded, 1}, {CodeBadKey, 1}, {1011, maxFailures},
	} {
		var connections atomic.Int32
		srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
			connections.Add(1)
			_ = ws.WriteClose(tc.close)
		}))
		oldEndpoint, oldDelay := Endpoint, retryDelay
		Endpoint, retryDelay = "ws"+strings.TrimPrefix(srv.URL, "http"), time.Millisecond
		ended := make(chan int, 1)
		c := Start("k", "alice", filepath.Join(t.TempDir(), "spool"), func([]Message) {}, func(code int) { ended <- code })
		select {
		case code := <-ended:
			if code != tc.close || int(connections.Load()) != tc.connections {
				t.Errorf("close %d: got code %d after %d connections, want %d", tc.close, code, connections.Load(), tc.connections)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("close %d: never ended", tc.close)
		}
		c.Close()
		srv.Close()
		Endpoint, retryDelay = oldEndpoint, oldDelay
	}
}

func TestCheckKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("x-api-key") {
		case "good":
		case "busy":
			w.WriteHeader(429)
		default:
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()
	old := APIBase
	APIBase = srv.URL
	defer func() { APIBase = old }()
	if err := CheckKey(t.Context(), "good"); err != nil {
		t.Error(err)
	}
	if err := CheckKey(t.Context(), "bad"); !errors.Is(err, ErrRejected) {
		t.Errorf("bad key: %v", err)
	}
	if err := CheckKey(t.Context(), "busy"); err == nil || errors.Is(err, ErrRejected) {
		t.Errorf("busy: %v", err)
	}
}

func TestGetUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") == "ROOMS" {
			_, _ = w.Write([]byte(`{"code":200,"day":{"max":100,"remaining":97,"reset_at":"2027-01-01T00:00:00.000Z"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"day":{"max":1500,"remaining":1400,"reset_at":null},"hour":{"max":30,"remaining":29,"reset_at":null}}`))
	}))
	defer srv.Close()
	old := APIBase
	APIBase = srv.URL
	defer func() { APIBase = old }()
	u, err := GetUsage(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	if u.RoomsDay == nil || u.RoomsDay.Remaining != 97 || u.RoomsDay.ResetAt == "" ||
		u.RequestsDay == nil || u.RequestsDay.Max != 1500 || u.RequestsHour == nil || u.RequestsHour.Remaining != 29 {
		t.Errorf("usage = %+v", u)
	}
}
