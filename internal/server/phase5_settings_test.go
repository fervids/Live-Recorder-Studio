package server

// Phase 5 ports from tests/test_ffmpeg_launcher.py (settings validation),
// tests/test_fix_webapp.py (wrong-port origin, stats samples kind) and
// tests/test_video_editor_api.py (output-name derivation).

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// test_settings_validation_rejects_external_path_and_accepts_bare_exe
func TestPhase5FFmpegPathSettingsValidation(t *testing.T) {
	ts := newTestServer(t)
	code, out, _ := call(t, ts, "PUT", "/api/settings", `{"ffmpeg_path":"ffmpeg.exe"}`)
	if code != 200 {
		t.Errorf("bare ffmpeg.exe PUT = %d %v, want 200", code, out)
	}
	code, out, _ = call(t, ts, "PUT", "/api/settings", `{"ffmpeg_path":"C:\\Windows\\system32\\ffmpeg.exe"}`)
	if code != 400 {
		t.Errorf("external absolute ffmpeg_path PUT = %d %v, want 400", code, out)
	}
}

// test_wrong_loopback_port_is_rejected (mutation Origin form)
func TestPhase5WrongLoopbackPortOriginRejected(t *testing.T) {
	ts := newTestServer(t)
	req, _ := http.NewRequest("POST", ts.URL+"/api/logs/clear", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:1")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("wrong-port Origin mutation = %d, want 403", resp.StatusCode)
	}
}

// test_stats_export_samples_still_works
func TestPhase5StatsExportSamplesStillWorks(t *testing.T) {
	ts := newTestServer(t)
	resp, err := ts.Client().Get(ts.URL + "/api/stats/export?kind=sessions")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("sessions export = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(data), "username,start,end,seconds,status,output") {
		t.Errorf("sessions CSV = %q, want the sessions header row", string(data)[:min(len(data), 120)])
	}
}

// test_default_name_is_source_stem_plus_trim +
// test_other_extension_is_replaced_with_mp4 +
// test_collision_appends_numeric_suffix (collision numbering itself is
// pinned in phase5_server_test.go via videoOutputPath) +
// test_dots_inside_name_are_preserved
func TestPhase5VideoOutputNameDerivation(t *testing.T) {
	source := filepath.Join("out", "TK_creator_2026.mp4")
	cases := []struct {
		raw  any
		want string
	}{
		{nil, "TK_creator_2026 - clip.mp4"},
		{"my.clip", "my.clip.mp4"},
		{"夜のライブ (best) - clip", "夜のライブ (best) - clip.mp4"},
		{"clip.mov", "clip.mp4"},
		{"clip.flv", "clip.mp4"},
		{"clip.webm", "clip.mp4"},
		{"clip.mp4", "clip.mp4"},
		{"plain", "plain.mp4"},
	}
	for _, tc := range cases {
		got, rerr := videoOutputName(tc.raw, source)
		if rerr != nil {
			t.Errorf("videoOutputName(%v) err = %v, want %q", tc.raw, rerr, tc.want)
			continue
		}
		if got != tc.want {
			t.Errorf("videoOutputName(%v) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	// A name colliding with the source is rejected, not silently reused.
	if _, rerr := videoOutputName("TK_creator_2026.mp4", source); rerr == nil {
		t.Error("videoOutputName accepted the source's own name")
	}
	for _, bad := range []string{"a/b", `a\b`, "a:b", "a%d", "a[1]", "CON", ".hidden", strings.Repeat("x", 200)} {
		if _, rerr := videoOutputName(bad, source); rerr == nil {
			t.Errorf("videoOutputName(%q) accepted", bad)
		}
	}
}

func TestClipFolder(t *testing.T) {
	root := t.TempDir()
	write := func(path, body string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	nested := write(filepath.Join(root, "alice", "a.mp4"), "x")
	loose := write(filepath.Join(root, "b.mp4"), "x")
	write(filepath.Join(root, "b.json"), `{"username":"bob"}`)
	unsafe := write(filepath.Join(root, "c.mp4"), "x")
	write(filepath.Join(root, "c.json"), `{"username":"../evil"}`)
	unknown := write(filepath.Join(root, "d.mp4"), "x")
	legacy := write(filepath.Join(t.TempDir(), "TK_carol_2026.01.02_03-04-05.mp4"), "x")
	for source, want := range map[string]string{
		nested:  filepath.Join(root, "alice"),
		loose:   filepath.Join(root, "bob"),
		unsafe:  root,
		unknown: root,
		legacy:  filepath.Join(root, "carol"),
	} {
		if got := clipFolder(root, source); got != want {
			t.Errorf("clipFolder(%s) = %s, want %s", filepath.Base(source), got, want)
		}
	}
}

func TestFilenameTemplateSetting(t *testing.T) {
	ts := newTestServer(t)
	for body, want := range map[string]string{
		`{"filename_template":" {date} {title} "}`: "{date} {title}",
		`{"filename_template":""}`:                 "{creator} - {date} {time}",
	} {
		code, out, _ := call(t, ts, "PUT", "/api/settings", body)
		settings, _ := out["settings"].(map[string]any)
		if code != 200 || settings["filename_template"] != want {
			t.Errorf("PUT %s = %d %v, want %q", body, code, settings["filename_template"], want)
		}
	}
	if code, _, _ := call(t, ts, "PUT", "/api/settings", `{"filename_template":"../{creator}"}`); code != 400 {
		t.Errorf("unsafe template = %d, want 400", code)
	}
}

// tests/test_fix_webapp.py test_options_returns_405: Python answers OPTIONS
// explicitly (405 after the host check, no CORS advertisement) instead of
// BaseHTTPRequestHandler's 501.
func TestPhase5OptionsReturns405(t *testing.T) {
	ts := newTestServer(t)
	req, _ := http.NewRequest("OPTIONS", ts.URL+"/api/accounts", nil)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 405 {
		t.Errorf("OPTIONS = %d, want 405", resp.StatusCode)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("OPTIONS must never advertise CORS to other origins")
	}
}
