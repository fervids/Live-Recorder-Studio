package tiktokplatform

import "testing"

func TestParseInputPreservesHandlesAndURLs(t *testing.T) {
	cases := []struct {
		in       string
		username string
		liveURL  string
		ok       bool
	}{
		{"@Alice", "Alice", "", true},
		{"alice.01", "alice.01", "", true},
		{"https://www.tiktok.com/@alice/live", "alice", "https://www.tiktok.com/@alice/live", true},
		{"https://www.tiktok.com/@alice/live?room_id=7283928472938472950", "alice", "https://www.tiktok.com/@alice/live?room_id=7283928472938472950", true},
		{"vm.tiktok.com/abc123", "", "https://vm.tiktok.com/abc123", true},
		{"7283928472938472950", "", "", false},
		{"https://www.tiktok.com/live?room_id=7283928472938472950", "", "", false},
	}
	p := TikTokProvider{}
	for _, tc := range cases {
		u, l, ok := p.ParseInput(tc.in)
		if u != tc.username || l != tc.liveURL || ok != tc.ok {
			t.Errorf("ParseInput(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.in, u, l, ok, tc.username, tc.liveURL, tc.ok)
		}
	}
}

func TestParseRoomID(t *testing.T) {
	const room = "7283928472938472950"
	cases := []struct {
		in   string
		want string
	}{
		{room, room},
		{"  " + room + "  ", room},
		{"https://www.tiktok.com/live?room_id=" + room, room},
		{"https://www.tiktok.com/@alice/live?room_id=" + room + "&lang=en", room},
		{"https://www.tiktok.com/@alice/live", ""},
		{"https://evil.example/live?room_id=" + room, ""},
		{"room_id=" + room, ""},
		{"@alice", ""},
		{"123456789012345678901234567890", ""},
	}
	for _, tc := range cases {
		if got := ParseRoomID(tc.in); got != tc.want {
			t.Errorf("ParseRoomID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
