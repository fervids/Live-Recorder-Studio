package state

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

func newTestState(t *testing.T, seed func(p *store.Payload)) *State {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if seed != nil {
		p := store.DefaultPayload()
		seed(&p)
		if err := st.Save(p); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	return New(st, dir, filepath.Join(dir, "cookies.json"))
}

func TestDefaultsAndWindowMaterialDerivation(t *testing.T) {
	s := newTestState(t, func(p *store.Payload) {
		p.Settings = map[string]any{
			"theme":              "light",
			"liquid_glass":       true, // no window_material key: must derive
			"custom_unknown_key": "x",
			"poll_interval":      float64(10), // load floor raises to 65
		}
	})
	st := s.SettingsSnapshot()
	if st["theme"] != "light" {
		t.Errorf("theme = %v", st["theme"])
	}
	if _, present := st["custom_unknown_key"]; present {
		t.Error("unknown stored key leaked into settings")
	}
	if st["window_material"] != "liquid_glass" || st["liquid_glass"] != true {
		t.Errorf("material derivation = %v/%v", st["window_material"], st["liquid_glass"])
	}
	if st["poll_interval"] != int64(65) {
		t.Errorf("poll_interval = %v (%T), want floor 65", st["poll_interval"], st["poll_interval"])
	}
}

// Accounts created by the removed X broadcast feature cannot resolve on
// TikTok; drop them on load and persist the cleaned state. Also clamp negative
// stored cookie_profile values so background checks cannot panic on indexing.
func TestDropsLegacyXAccountsAndClampsCookieProfile(t *testing.T) {
	s := newTestState(t, func(p *store.Payload) {
		p.Accounts = []map[string]any{
			{"username": "alice", "platform": "tiktok", "cookie_profile": float64(-3)},
			{"username": "x_2odnavkpxvvqjq", "platform": "x"},
			{"username": "bob", "platform": "kick"},
		}
		p.Order = []string{"alice", "x_2odnavkpxvvqjq", "bob"}
	})
	if got := s.AccountCount(); got != 2 {
		t.Fatalf("AccountCount = %d, want 2", got)
	}
	if got := s.PublicAccount("x_2odnavkpxvvqjq"); got != nil {
		t.Errorf("legacy X account survived load: %v", got)
	}
	if got := s.PublicAccount("bob")["platform"]; got != "tiktok" {
		t.Errorf("bob platform = %v, want tiktok", got)
	}
	if got := s.PublicAccount("alice")["cookie_profile"]; got != int64(0) {
		t.Errorf("alice cookie_profile = %v (%T), want int64(0)", got, got)
	}
	payload, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, acc := range payload.Accounts {
		if acc["platform"] == "x" {
			t.Fatalf("legacy X account was not purged from disk: %v", acc)
		}
	}
}

func TestPublicAccountShape(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("@alice_1")
	pub := s.PublicAccount("alice_1")
	want := []string{
		"username", "auto_record", "live", "viewers", "likes", "title",
		"nickname", "avatar", "cover", "avatar_cached", "room_id", "streams",
		"last_checked", "error", "recording", "elapsed", "bytes",
		"job_status", "cookie_profile", "tags", "notes", "priority", "platform",
		"cookie_status", "cookie_checked_at", "last_failure_kind",
	}
	if len(pub) != len(want) {
		t.Fatalf("public keys = %d, want %d: %v", len(pub), len(want), keys(pub))
	}
	for _, k := range want {
		if _, ok := pub[k]; !ok {
			t.Errorf("missing key %q", k)
		}
	}
	if pub["job_status"] != "idle" || pub["recording"] != false || pub["live"] != false {
		t.Errorf("unexpected values: %v", pub)
	}
	if pub["avatar_cached"] != nil {
		t.Errorf("avatar_cached = %v, want nil without cache", pub["avatar_cached"])
	}
}

func TestClassifyCookieError(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"Captcha required or country blocked. Use a VPN", "expired"},
		{"Account is private, login required. Please add your cookies", "expired"},
		{"Live is private, login required", "expired"},
		{"HTTP 429 rate limit", "blocked"},
		{"dial tcp: connection refused", ""},
	}
	for _, c := range cases {
		if got := classifyCookieError(c.in); got != c.want {
			t.Errorf("classifyCookieError(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func keys(m map[string]any) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestAddDuplicateAndUpdateRules(t *testing.T) {
	s := newTestState(t, nil)
	first := s.AddAccount("bob")
	again := s.AddAccount("@BOB")
	if first["username"] != "bob" || again["username"] != "bob" {
		t.Fatalf("add/dup = %v %v", first["username"], again["username"])
	}
	if s.AccountCount() != 1 {
		t.Fatalf("count = %d, want 1", s.AccountCount())
	}
	longTag := strings.Repeat("x", 45)
	updated := s.UpdateAccount("bob", map[string]any{
		"tags":     []any{42, "  " + longTag + " ", "", "keep"},
		"notes":    strings.Repeat("n", 3000),
		"priority": float64(250),
	})
	tags, _ := updated["tags"].([]string)
	if len(tags) != 3 || tags[0] != "42" || tags[1] != strings.Repeat("x", 40) || tags[2] != "keep" {
		t.Errorf("tags = %q", tags)
	}
	if notes, _ := updated["notes"].(string); len([]rune(notes)) != 2000 {
		t.Errorf("notes runes = %d, want 2000", len([]rune(notes)))
	}
	if updated["priority"] != int64(100) {
		t.Errorf("priority = %v, want clamp 100", updated["priority"])
	}
	if s.UpdateAccount("nobody", map[string]any{"notes": "x"}) != nil {
		t.Error("update missing account should return nil")
	}
}

func TestReorderAndLoadProfileAssignment(t *testing.T) {
	s := newTestState(t, func(p *store.Payload) {
		p.Accounts = []map[string]any{
			{"username": "alice", "auto_record": false, "added": 1.0, "room_id": "", "cookie_profile": nil, "tags": []any{}, "notes": "", "priority": float64(0)},
			{"username": "bob", "auto_record": false, "added": 2.0, "room_id": "", "cookie_profile": nil, "tags": []any{}, "notes": "", "priority": float64(0)},
		}
		p.Order = []string{"alice", "bob"}
		p.Settings = map[string]any{"theme": "dark"}
	})
	// nil cookie_profile assigned round-robin over max(1, 0 profiles) = 0/0.
	a := s.PublicAccount("alice")
	b := s.PublicAccount("bob")
	if a["cookie_profile"] != int64(0) || b["cookie_profile"] != int64(0) {
		t.Errorf("assigned profiles = %v %v, want 0 0", a["cookie_profile"], b["cookie_profile"])
	}
	s.Reorder([]string{"bob"})
	accts := s.AccountsPublic(false)
	if len(accts) != 2 || accts[0]["username"] != "bob" || accts[1]["username"] != "alice" {
		t.Errorf("after reorder = %v %v", accts[0]["username"], accts[1]["username"])
	}
}

func TestStatsPublicTotals(t *testing.T) {
	s := newTestState(t, func(p *store.Payload) {
		p.Accounts = []map[string]any{
			{"username": "alice", "auto_record": false, "added": 1.0, "room_id": "", "cookie_profile": float64(0), "tags": []any{}, "notes": "", "priority": float64(0)},
		}
		p.Order = []string{"alice"}
		p.Stats = map[string]map[string]any{
			"alice": {"samples": []any{[]any{float64(100), float64(10)}, []any{float64(160), float64(25)}}, "sessions": float64(2), "seconds": 12.5},
		}
		p.Settings = map[string]any{"theme": "dark"}
	})
	sp := s.StatsPublic()
	if sp["total_sessions"] != int64(2) || sp["total_seconds"] != 12.5 || sp["peak_viewers"] != int64(25) {
		t.Errorf("stats = %v", sp)
	}
}

func TestSanitizeUsername(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{"@alice", "alice"},
		{"  bob.smith ", "bob.smith"},
		{"..", ""},
		{"---", ""},
		{"bad name", ""},
		{"a/b", ""},
		{123, ""},
	}
	for _, tc := range cases {
		if got := SanitizeUsername(tc.in); got != tc.want {
			t.Errorf("SanitizeUsername(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
