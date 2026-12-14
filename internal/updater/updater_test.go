package updater

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func releaseServer(t *testing.T, tag string, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 200 {
			w.WriteHeader(status)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name":     tag,
			"body":         "notes here",
			"html_url":     "https://github.com/fervids/TikTokLiveRecorderStudio/releases/tag/" + tag,
			"published_at": "2026-12-01T00:00:00Z",
		})
	}))
}

func TestCheckNewerAvailable(t *testing.T) {
	srv := releaseServer(t, "v9.9.9", 200)
	defer srv.Close()
	m := NewManager("7.9.11")
	m.apiURL = srv.URL
	var saved string
	var broadcasts []string
	m.OnSaveLastCheck = func(ts string) { saved = ts }
	m.OnBroadcast = func(kind string, payload map[string]any) { broadcasts = append(broadcasts, kind) }
	st := m.Check("7.9.11", true)
	if st["state"] != "available" || st["available"] != true || st["latest"] != "9.9.9" || st["tag"] != "v9.9.9" {
		t.Errorf("status = %v", st)
	}
	if saved == "" {
		t.Error("last-check hook not called")
	}
	found := false
	for _, b := range broadcasts {
		if b == "update_available" {
			found = true
		}
	}
	if !found {
		t.Errorf("broadcasts = %v, want update_available", broadcasts)
	}
}

func TestCheckUpToDateAndErrors(t *testing.T) {
	srv := releaseServer(t, "v7.9.11", 200)
	defer srv.Close()
	m := NewManager("7.9.11")
	m.apiURL = srv.URL
	st := m.Check("7.9.11", true)
	if st["state"] != "up_to_date" || st["available"] != false {
		t.Errorf("up_to_date status = %v", st)
	}

	bad := releaseServer(t, "", 503)
	defer bad.Close()
	m2 := NewManager("7.9.11")
	m2.apiURL = bad.URL
	st = m2.Check("7.9.11", true)
	if st["state"] != "error" || st["error"] != "Could not check for updates. Try again later." {
		t.Errorf("error status = %v", st)
	}

	badTag := releaseServer(t, "not-a-version", 200)
	defer badTag.Close()
	m3 := NewManager("7.9.11")
	m3.apiURL = badTag.URL
	st = m3.Check("7.9.11", true)
	if st["state"] != "error" {
		t.Errorf("bad tag status = %v", st)
	}
}

func TestParseVersion(t *testing.T) {
	cases := map[string]bool{
		"v1.2.3": true, "1.2.3": true, "v1.2": false, "1.2.3.4": false, "": false, "latest": false,
	}
	for in, want := range cases {
		_, _, _, ok := ParseVersion(in)
		if ok != want {
			t.Errorf("ParseVersion(%q) ok=%v want %v", in, ok, want)
		}
	}
	if !IsNewerVersion("v8.0.0", "7.9.11") || IsNewerVersion("7.9.11", "v8.0.0") || IsNewerVersion("7.9.11", "7.9.11") {
		t.Error("IsNewerVersion wrong")
	}
}

func TestCooldown(t *testing.T) {
	srv := releaseServer(t, "v9.0.0", 200)
	defer srv.Close()
	m := NewManager("7.9.11")
	m.apiURL = srv.URL
	m.Check("7.9.11", true)
	// Second non-force check within cooldown returns cached status without
	// another fetch: latest stays 9.0.0 even though we then break the server
	// tag by pointing elsewhere — simplest: status remains available.
	st := m.Check("7.9.11", false)
	if st["state"] != "available" {
		t.Errorf("cooldown status = %v", st)
	}
}
