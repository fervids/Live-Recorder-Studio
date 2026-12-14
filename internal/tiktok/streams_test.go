package tiktok

import (
	"encoding/json"
	"testing"
)

func livePayload() map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(`{
		"status_code": 0,
		"data": {
			"status": 2,
			"owner": {"display_id": "creator", "nickname": "Creator"},
			"stats": {"user_count": 1234},
			"stream_url": {
				"flv_pull_url": {"FULL_HD1": "https://cdn.example/flv"},
				"hls_pull_url": "https://cdn.example/hls.m3u8"
			}
		}
	}`), &m)
	return m
}

func TestParseRoomStreamsFLVFirst(t *testing.T) {
	streams := ParseRoomStreams(livePayload())
	if len(streams) != 2 || streams[0].URL != "https://cdn.example/flv" || streams[1].URL != "https://cdn.example/hls.m3u8" {
		t.Fatalf("streams = %+v", streams)
	}
	if streams[0].Format != "flv" {
		t.Errorf("first format = %q", streams[0].Format)
	}
}

func TestParseRoomStreamsSDKFirst(t *testing.T) {
	payload := livePayload()
	sdk := map[string]any{
		"pull_data": map[string]any{
			"stream_data": `{"data":{"origin":{"main":{"flv":"https://cdn/orig.flv"}}}}`,
			"options": map[string]any{
				"qualities": []any{map[string]any{"sdk_key": "origin", "level": float64(3), "name": "Original"}},
			},
		},
	}
	payload["data"].(map[string]any)["stream_url"].(map[string]any)["live_core_sdk_data"] = sdk
	streams := ParseRoomStreams(payload)
	if len(streams) == 0 || streams[0].URL != "https://cdn/orig.flv" || streams[0].Label != "Original" {
		t.Fatalf("streams = %+v", streams)
	}
}

func TestParseRoomStreamsBadPayload(t *testing.T) {
	if got := ParseRoomStreams(map[string]any{}); len(got) != 0 {
		t.Errorf("empty = %v", got)
	}
	if got := ParseRoomStreams(nil); len(got) != 0 {
		t.Errorf("nil = %v", got)
	}
}

func TestParseRoomStreamsAudioOnlyExcluded(t *testing.T) {
	payload := livePayload()
	payload["data"].(map[string]any)["stream_url"].(map[string]any)["flv_pull_url"] =
		map[string]any{"AO": "https://cdn.example/ao.flv?only_audio=1", "HD": "https://cdn.example/hd.flv"}
	streams := ParseRoomStreams(payload)
	for _, s := range streams {
		if s.URL == "https://cdn.example/ao.flv?only_audio=1" {
			t.Fatalf("audio-only rendition leaked: %+v", streams)
		}
	}
}

func TestStreamFormatForURL(t *testing.T) {
	cases := map[string]string{
		"https://x/y.flv?a=1": "flv",
		"https://x/y.m3u8":    "hls",
		"rtmp://x/y":          "rtmp",
		"https://x/y":         "rtmp",
	}
	for in, want := range cases {
		if got := streamFormatForURL(in, "rtmp"); got != want {
			t.Errorf("format(%q) = %q want %q", in, got, want)
		}
	}
}
