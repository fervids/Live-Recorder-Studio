package stream

import "testing"

func TestAllowedKickPlaybackURL(t *testing.T) {
	// Kick serves live playback from Amazon IVS hosts under this suffix.
	u := "https://fa723fc1b171.us-west-2.playback.live-video.net/api/video/v1/channel.m3u8?token=abc"
	if !Allowed(u) {
		t.Fatal("Kick playback URL was denied by the media allowlist")
	}
}
