package stream

import (
	"context"
	"net/netip"
	"testing"
)

func TestAllowedXPlaybackHosts(t *testing.T) {
	orig := dnsLookupIPAddr
	defer func() { dnsLookupIPAddr = orig }()
	dnsLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}

	for _, raw := range []string{
		"https://prod-fastly-p.video.pscp.tv/Transcoding/v1/hls/a/b/master_dynamic_delta.m3u8?type=live",
		"https://prod-fastly-us-west-2.video.pscp.tv/Transcoding/v1/hls/a/b/master.m3u8?type=replay",
		"https://video.pscp.tv/a.m3u8",
	} {
		if !Allowed(raw) {
			t.Errorf("allowed X media URL rejected: %s", raw)
		}
	}
}

func TestAllowedXRejectsLookalikes(t *testing.T) {
	for _, raw := range []string{
		"http://prod-fastly-p.video.pscp.tv/a.m3u8",
		"https://video.pscp.tv.evil.example/a.m3u8",
		"https://video.pscp.tv@evil.example/a.m3u8",
	} {
		if Allowed(raw) {
			t.Errorf("unsafe URL accepted: %s", raw)
		}
	}
}
