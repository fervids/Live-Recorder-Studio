package server

import (
	"encoding/csv"
	"io"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
)

func TestRecordingChatCSVExport(t *testing.T) {
	ts, clip := newRecordingsServer(t)
	export := "/api/recordings/chat?format=csv&path=" + url.QueryEscape(clip)
	hasChat := func() any {
		_, out, _ := call(t, ts, "GET", "/api/recordings", "")
		return out["recordings"].([]any)[0].(map[string]any)["has_chat"]
	}

	// No saved chat: not offered, and not a file full of nothing.
	if got := hasChat(); got != nil {
		t.Fatalf("has_chat without chat = %v", got)
	}
	if code, out, _ := call(t, ts, "GET", export, ""); code != 404 {
		t.Fatalf("export without chat = %d %v", code, out)
	}

	chat := recordings.CompanionPath(clip, recordings.ChatSuffix)
	if err := os.MkdirAll(filepath.Dir(chat), 0o755); err != nil {
		t.Fatal(err)
	}
	// Names and messages come from strangers, so a spreadsheet must not run them.
	lines := `{"t":1.5,"type":"chat","user":"Ana","text":"hi, \"all\""}
{"t":2,"type":"viewers","count":12}
{"t":3725,"type":"gift","user":"=HYPERLINK(1)","gift":"Rose","count":5,"diamonds":5}
{"t":3726,"type":"chat","user":"@bob","text":" +1"}
`
	if err := os.WriteFile(chat, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := hasChat(); got != true {
		t.Fatalf("has_chat = %v", got)
	}

	resp, err := ts.Client().Get(ts.URL + export)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/csv; charset=utf-8" {
		t.Fatalf("export = %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	disposition, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || disposition != "attachment" || params["filename"] != "TK_creator_2026.01.01_00-00-00.chat.csv" {
		t.Fatalf("disposition = %q %v %v", disposition, params, err)
	}
	text, ok := strings.CutPrefix(string(body), "\ufeff")
	if !ok {
		t.Fatal("no BOM, so Excel would misread non-Latin names")
	}
	rows, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"time", "type", "user", "message", "gift", "count", "coins"},
		{"0:00:01", "chat", "Ana", `hi, "all"`, "", "", ""},
		{"1:02:05", "gift", "'=HYPERLINK(1)", "", "Rose", "5", "5"},
		{"1:02:06", "chat", "'@bob", "' +1", "", "", ""},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %q", rows)
	}
}
