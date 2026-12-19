package server

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"

	_ "github.com/fervids/Live-Recorder-Studio/internal/platforms/tiktok"
	_ "github.com/fervids/Live-Recorder-Studio/internal/platforms/x"
)

func getJSONArray(t *testing.T, ts *httptest.Server, path string) []map[string]any {
	t.Helper()
	resp, err := ts.Client().Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s = %d", path, resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	var out []map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("GET %s body %q: %v", path, body, err)
	}
	return out
}

func TestPlatformsListAndDefault(t *testing.T) {
	ts := newTestServer(t)

	platforms := getJSONArray(t, ts, "/api/platforms")
	ids := map[string]bool{}
	for _, p := range platforms {
		id, _ := p["id"].(string)
		ids[id] = true
		if id == "x" {
			caps, _ := p["capabilities"].(map[string]any)
			if caps["cookies"] != false {
				t.Errorf("X capabilities.cookies = %v, want false", caps["cookies"])
			}
		}
	}
	if !ids["x"] || !ids["tiktok"] {
		t.Fatalf("platforms missing x/tiktok: %v", ids)
	}

	code, out, _ := call(t, ts, "POST", "/api/platforms/default", `{"id":"x"}`)
	if code != 200 || out["platform"] != "x" {
		t.Fatalf("default x = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "GET", "/api/settings", "")
	if code != 200 {
		t.Fatalf("settings = %d", code)
	}
	settings, _ := out["settings"].(map[string]any)
	if settings["default_platform"] != "x" {
		t.Errorf("default_platform = %v", settings["default_platform"])
	}

	code, _, _ = call(t, ts, "POST", "/api/platforms/default", `{"id":"not-a-platform"}`)
	if code != 400 {
		t.Errorf("invalid platform = %d, want 400", code)
	}
}

func TestPreviewSourceRejectsUnrecognisedInputWithoutAdding(t *testing.T) {
	ts := newTestServer(t)
	code, _, _ := call(t, ts, "POST", "/api/accounts/preview-source", `{"input":"???"}`)
	if code != 400 {
		t.Errorf("preview-source = %d, want 400", code)
	}
	code, out, _ := call(t, ts, "GET", "/api/accounts", "")
	if code != 200 {
		t.Fatalf("accounts = %d", code)
	}
	accounts, _ := out["accounts"].([]any)
	if len(accounts) != 0 {
		t.Errorf("preview-source created %d accounts", len(accounts))
	}
}
