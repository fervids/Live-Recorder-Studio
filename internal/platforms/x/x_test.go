package xplatform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/platform"
	_ "github.com/fervids/Live-Recorder-Studio/internal/platforms/tiktok"
)

const testBroadcastID = "2OdNAVkpXVVQjq"
const testMediaKey = "28_2134398803780505600"
const testPlayback = "https://prod-fastly-p.video.pscp.tv/Transcoding/v1/hls/abc/master_dynamic_delta.m3u8?type=live"

func fakeXAPI(t *testing.T, state string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/broadcasts/show.json"):
			if r.URL.Query().Get("ids") != testBroadcastID {
				t.Errorf("show ids = %q", r.URL.Query().Get("ids"))
			}
			_, _ = w.Write([]byte(`{"broadcasts":{"` + testBroadcastID + `":{"id":"` + testBroadcastID +
				`","media_key":"` + testMediaKey + `","state":"` + state +
				`","total_watching":"3032","available_for_replay":true,"image_url":"https://img/thumb.jpg","twitter_user_id":"123","tweet_id":"456"}}}`))
		case strings.HasPrefix(r.URL.Path, "/live_video_stream/status/"):
			if !strings.HasSuffix(r.URL.Path, testMediaKey) {
				t.Errorf("status path = %q", r.URL.Path)
			}
			_, _ = w.Write([]byte(`{"source":{"location":"` + testPlayback + `","noRedirectPlaybackUrl":"` + testPlayback +
				`","status":"LIVE_PUBLIC","streamType":"HLS"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	old := apiBase
	apiBase = srv.URL
	t.Cleanup(func() { apiBase = old; srv.Close() })
}

func TestParseInputAndDetect(t *testing.T) {
	provider := XProvider{}
	for _, raw := range []string{
		"https://x.com/i/broadcasts/" + testBroadcastID,
		"https://twitter.com/i/broadcasts/" + testBroadcastID + "/?s=20",
		"x.com/i/broadcasts/" + testBroadcastID,
		testBroadcastID,
		"x_" + testBroadcastID,
	} {
		username, liveURL, ok := provider.ParseInput(raw)
		if !ok {
			t.Fatalf("ParseInput(%q) = false", raw)
		}
		if username != "x_"+testBroadcastID {
			t.Errorf("ParseInput(%q) username = %q", raw, username)
		}
		if liveURL == "" && strings.Contains(raw, "broadcasts/") {
			t.Errorf("ParseInput(%q) lost liveURL", raw)
		}
	}

	if _, _, ok := provider.ParseInput("@some_tiktok_user"); ok {
		t.Error("X provider claimed a TikTok handle")
	}

	got, user, _, ok := platform.Detect("https://x.com/i/broadcasts/" + testBroadcastID)
	if !ok || got == nil || got.ID() != "x" {
		t.Fatalf("Detect X URL = (%v, %q, %v)", got, user, ok)
	}
	if user != "x_"+testBroadcastID {
		t.Errorf("Detect username = %q", user)
	}
	got, _, _, ok = platform.Detect("@some_tiktok_user")
	if got == nil || got.ID() != "tiktok" || !ok {
		t.Errorf("Detect TikTok handle = (%v, %v)", got, ok)
	}
}

func TestResolveLiveBroadcast(t *testing.T) {
	fakeXAPI(t, "RUNNING")
	info, err := (XProvider{}).Resolve(platform.ResolveContext{}, "x_"+testBroadcastID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if info.IsUnknown {
		t.Fatalf("IsUnknown: %s", info.Error)
	}
	if !info.IsLive {
		t.Error("live broadcast reported offline")
	}
	if info.Viewers != 3032 {
		t.Errorf("Viewers = %d", info.Viewers)
	}
	if info.RoomID != testBroadcastID || info.Username != "x_"+testBroadcastID {
		t.Errorf("identity = %q / %q", info.RoomID, info.Username)
	}
	if len(info.Streams) != 1 || info.Streams[0].Format != "hls" || info.Streams[0].URL != testPlayback {
		t.Errorf("streams = %+v", info.Streams)
	}
	if info.CoverURL != "https://img/thumb.jpg" {
		t.Errorf("CoverURL = %q", info.CoverURL)
	}
}

func TestResolveEndedBroadcastIsNotLive(t *testing.T) {
	fakeXAPI(t, "ENDED")
	info, err := (XProvider{}).Resolve(platform.ResolveContext{}, "", "https://x.com/i/broadcasts/"+testBroadcastID, "")
	if err != nil {
		t.Fatal(err)
	}
	if info.IsLive {
		t.Error("ended broadcast reported live (replay URL must not be treated as live)")
	}
	if len(info.Streams) != 1 {
		t.Error("replay stream should still be exposed for the replay action")
	}
}

func TestResolveAPIFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	old := apiBase
	apiBase = srv.URL
	t.Cleanup(func() { apiBase = old; srv.Close() })

	info, err := (XProvider{}).Resolve(platform.ResolveContext{}, "x_"+testBroadcastID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsUnknown || info.Error == "" {
		t.Errorf("expected folded error, got %+v", info)
	}
}

func TestResolveWithBrokenProxySetting(t *testing.T) {
	fakeXAPI(t, "RUNNING")
	for _, proxy := range []string{"proxy.example", "http://127.0.0.1:1", "ftp://proxy.example:21"} {
		info, err := (XProvider{}).Resolve(platform.ResolveContext{Proxy: proxy}, "x_"+testBroadcastID, "", "")
		if err != nil || info.IsUnknown || !info.IsLive {
			t.Errorf("proxy %q: live=%v unknown=%v err=%v (%s)", proxy, info.IsLive, info.IsUnknown, err, info.Error)
		}
	}
	if validProxy("proxy.example") != nil || validProxy("ftp://proxy.example:21") != nil {
		t.Error("invalid proxy accepted")
	}
	if validProxy("http://proxy.local:8080") == nil {
		t.Error("valid proxy rejected")
	}
}

func TestValidPlaybackURL(t *testing.T) {
	if !validPlaybackURL(testPlayback) {
		t.Error("real X playback URL rejected")
	}
	for _, bad := range []string{
		"http://prod-fastly-p.video.pscp.tv/a.m3u8",
		"https://video.pscp.tv.evil.example/a.m3u8",
		"https://video.pscp.tv@evil.example/a.m3u8",
		"not a url",
	} {
		if validPlaybackURL(bad) {
			t.Errorf("lookalike accepted: %q", bad)
		}
	}
}

func TestRecorderAPIResolveStream(t *testing.T) {
	fakeXAPI(t, "RUNNING")
	api := NewRecorderAPI(nil, testBroadcastID, "", 5)
	live, _, streams, err := api.ResolveStream(context.Background(), testBroadcastID, "x_"+testBroadcastID)
	if err != nil || !live || len(streams) != 1 || streams[0].Format != "hls" {
		t.Fatalf("ResolveStream = (%v, %+v, %v)", live, streams, err)
	}
	live, _, _, err = api.ResolveStream(context.Background(), testBroadcastID, "x_"+testBroadcastID)
	if err != nil || !live {
		t.Fatalf("second ResolveStream = (%v, %v)", live, err)
	}
}
