package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCookieProfilesHTTP(t *testing.T) {
	ts := newTestServer(t)

	// Import status/cancel without an active session.
	code, out, _ := call(t, ts, "GET", "/api/cookie-import/status", "")
	if code != 200 || out["active"] != false || out["logged_in"] != false || out["count"] != float64(0) {
		t.Fatalf("import status = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "POST", "/api/cookie-import/cancel", `{}`)
	if code != 200 || out["active"] != false {
		t.Fatalf("import cancel = %d %v", code, out)
	}
	// Finish without an open helper → 400.
	code, out, _ = call(t, ts, "POST", "/api/cookie-import/finish", `{"name":"x"}`)
	if code != 400 || out["error"] != "The helper browser is not open" {
		t.Fatalf("finish closed = %d %v", code, out)
	}

	// Add profile.
	code, out, _ = call(t, ts, "POST", "/api/cookie-profiles", `{"name":"Main","cookies":{"sessionid":"abc","ttwid":"t"}}`)
	if code != 200 {
		t.Fatalf("add profile = %d %v", code, out)
	}
	profiles, _ := out["profiles"].([]any)
	if len(profiles) != 1 {
		t.Fatalf("profiles = %v", out)
	}
	p0, _ := profiles[0].(map[string]any)
	if p0["name"] != "Main" || p0["has_session"] != true {
		t.Errorf("profile0 = %v", p0)
	}
	if _, leaked := p0["cookies"]; leaked {
		t.Error("profile list leaked cookie values")
	}
	if _, leaked := p0["key_count"]; !leaked {
		t.Error("profile missing key_count")
	}
	// Empty cookies rejected.
	code, out, _ = call(t, ts, "POST", "/api/cookie-profiles", `{"cookies":{}}`)
	if code != 400 || out["error"] != "Invalid profile: provide a non-empty cookies object" {
		t.Errorf("empty add = %d %v", code, out)
	}
	// Reveal (guarded POST).
	code, out, _ = call(t, ts, "POST", "/api/cookie-profiles/0/reveal", `{}`)
	if code != 200 {
		t.Fatalf("reveal = %d %v", code, out)
	}
	prof, _ := out["profile"].(map[string]any)
	cookies, _ := prof["cookies"].(map[string]any)
	if cookies["sessionid"] != "abc" {
		t.Errorf("reveal cookies = %v", cookies)
	}
	// Reveal missing index.
	code, out, _ = call(t, ts, "POST", "/api/cookie-profiles/99/reveal", `{}`)
	if code != 404 || out["error"] != "Profile not found" {
		t.Errorf("reveal missing = %d %v", code, out)
	}
	// Patch rename + bad cookies.
	code, out, _ = call(t, ts, "PATCH", "/api/cookie-profiles/0", `{"name":"Renamed"}`)
	if code != 200 {
		t.Fatalf("patch = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "PATCH", "/api/cookie-profiles/0", `{"cookies":{}}`)
	if code != 400 || out["error"] != "cookies must be a non-empty object" {
		t.Errorf("patch empty cookies = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "PATCH", "/api/cookie-profiles/xyz", `{"name":"z"}`)
	if code != 400 || out["error"] != "Invalid profile index" {
		t.Errorf("patch bad index = %d %v", code, out)
	}
	// Delete.
	code, out, _ = call(t, ts, "DELETE", "/api/cookie-profiles/0", "")
	profiles, _ = out["profiles"].([]any)
	if code != 200 || len(profiles) != 0 {
		t.Errorf("delete = %d %v", code, out)
	}
	code, _, _ = call(t, ts, "GET", "/api/cookie-profiles/0", "")
	if code != 404 {
		t.Errorf("get deleted = %d, want 404", code)
	}
}

func TestRecordingsMutationsAndBackup(t *testing.T) {
	ts, clip := newRecordingsServer(t)
	outDir := filepath.Dir(filepath.Dir(clip))

	// Backup writes snapshot JSON into the output folder.
	code, out, _ := call(t, ts, "POST", "/api/backup", `{}`)
	if code != 200 {
		t.Fatalf("backup = %d %v", code, out)
	}
	backupPath, _ := out["path"].(string)
	data, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("backup file: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("backup json: %v", err)
	}
	for _, k := range []string{"schema_version", "settings", "accounts", "order"} {
		if _, ok := doc[k]; !ok {
			t.Errorf("backup missing key %q", k)
		}
	}

	// Retention: age the clip 10 days, set retention 1 day, POST.
	old := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(clip, old, old); err != nil {
		t.Fatal(err)
	}
	code, _, _ = call(t, ts, "PUT", "/api/settings", `{"retention_days":1}`)
	if code != 200 {
		t.Fatalf("put retention: %d", code)
	}
	code, out, _ = call(t, ts, "POST", "/api/maintenance/retention", "")
	if code != 200 {
		t.Fatalf("retention = %d %v", code, out)
	}
	if out["deleted"] != float64(1) {
		t.Errorf("retention deleted = %v, want 1", out["deleted"])
	}
	if _, err := os.Stat(clip); !os.IsNotExist(err) {
		t.Error("clip still exists after retention")
	}
	_ = outDir
}

func TestRecordingDeleteAndTrim(t *testing.T) {
	ts, clip := newRecordingsServer(t)

	// Trim happy path (heavy job wraps the trim manager).
	code, out, _ := call(t, ts, "POST", "/api/video/trim",
		fmt.Sprintf(`{"path":%q,"start":0.1,"end":0.7,"mode":"precise"}`, clip))
	if code != 202 {
		t.Fatalf("trim = %d %v", code, out)
	}
	jobMap, _ := out["job"].(map[string]any)
	jobID, _ := jobMap["id"].(string)
	if jobID == "" {
		t.Fatalf("trim response missing job id: %v", out)
	}
	deadline := time.Now().Add(90 * time.Second)
	done := false
	for time.Now().Before(deadline) {
		code, out, _ = call(t, ts, "GET", "/api/video/job?id="+jobID, "")
		if code != 200 {
			t.Fatalf("video job = %d %v", code, out)
		}
		job, _ := out["job"].(map[string]any)
		if job["status"] == "done" || job["status"] == "error" {
			if job["status"] != "done" {
				t.Fatalf("trim job failed: %v", job)
			}
			done = true
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !done {
		t.Fatal("trim job did not finish")
	}
	// Output lands in the output ROOT (Python _video_output_path), _trim naming.
	trimmed := filepath.Join(filepath.Dir(filepath.Dir(clip)),
		strings.TrimSuffix(filepath.Base(clip), ".mp4")+"_trim.mp4")
	if _, err := os.Stat(trimmed); err != nil {
		t.Fatalf("trim output missing: %v (%s)", err, trimmed)
	}

	// Validation errors mirror Python messages.
	code, out, _ = call(t, ts, "POST", "/api/video/trim", `{"path":123,"start":0,"end":1}`)
	if code != 404 {
		t.Errorf("trim non-string path = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "POST", "/api/video/trim",
		fmt.Sprintf(`{"path":%q,"start":"x","end":1}`, clip))
	if code != 400 || out["error"] != "start must be a number" {
		t.Errorf("trim bad start = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "POST", "/api/video/trim",
		fmt.Sprintf(`{"path":%q,"start":0,"end":1,"mode":"bogus"}`, clip))
	if code != 400 || out["error"] != "mode must be precise or fast" {
		t.Errorf("trim bad mode = %d %v", code, out)
	}

	// Delete the source recording.
	code, out, _ = call(t, ts, "POST", "/api/recordings/delete", fmt.Sprintf(`{"path":%q}`, clip))
	if code != 200 || out["ok"] != true {
		t.Fatalf("delete = %d %v", code, out)
	}
	if _, err := os.Stat(clip); !os.IsNotExist(err) {
		t.Error("source still exists after delete")
	}
	// Delete again → 404.
	code, _, _ = call(t, ts, "POST", "/api/recordings/delete", fmt.Sprintf(`{"path":%q}`, clip))
	if code != 404 {
		t.Errorf("re-delete = %d, want 404", code)
	}
}
