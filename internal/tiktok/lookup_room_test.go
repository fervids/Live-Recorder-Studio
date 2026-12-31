package tiktok

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
)

// Bodies keep the shape api-live/user/room returned on 2026-12-30.
func TestLookupRoomEnded(t *testing.T) {
	for body, want := range map[string]bool{
		`{"data":{"user":{"roomId":"7","status":4},"liveRoom":{"status":4}}}`: true,
		`{"data":{"user":{"roomId":"7","status":2},"liveRoom":{"status":2}}}`: false,
		`{"data":{"user":{"roomId":"7"}}}`:                                    false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}))
		prev := APIURL
		APIURL = srv.URL
		room, ended, err := parityTestAPI(t).LookupRoom(context.Background(), "alice")
		APIURL = prev
		srv.Close()
		if err != nil || room != "7" || ended != want {
			t.Errorf("%s: room=%q ended=%v err=%v, want 7 %v", body, room, ended, err, want)
		}
	}
}

func TestLookupRoomUserNotFoundSkipsTheLivePage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"statusCode":19881007,"message":"user_not_found","data":{}}`)
	}))
	defer srv.Close()
	api, web := APIURL, WebcastURL
	APIURL, WebcastURL = srv.URL, srv.URL
	defer func() { APIURL, WebcastURL = api, web }()
	a := parityTestAPI(t)
	a.useTikrec = false
	metrics.Reset()
	_, _, err := a.LookupRoom(context.Background(), "alice")
	if err == nil || err.Error() != MsgRoomIDError {
		t.Fatalf("err = %v, want %q", err, MsgRoomIDError)
	}
	if n := metrics.Snapshot()["room_lookup_page"]; n != nil {
		t.Fatalf("live page lookups = %v, want none", n)
	}
}

func TestLookupRoomServerErrorIsNotOffline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	api, web := APIURL, WebcastURL
	APIURL, WebcastURL = srv.URL, srv.URL
	defer func() { APIURL, WebcastURL = api, web }()
	_, _, err := parityTestAPI(t).getRoomIDFromTikTokAPI(context.Background(), "alice")
	if !errors.Is(err, httpclient.ErrTransientResponse) {
		t.Fatalf("err = %v, want an unanswered lookup", err)
	}
}
