package server

import (
	"errors"
	"strings"
	"testing"
)

func TestPickFolderHandler(t *testing.T) {
	ts := newTestServer(t)
	original := pickFolderFn
	t.Cleanup(func() { pickFolderFn = original })

	var gotInitial string
	pickFolderFn = func(initial string) (string, bool, error) {
		gotInitial = initial
		return `C:\Users\me\Videos\Picked`, false, nil
	}
	code, out, _ := call(t, ts, "POST", "/api/pick-folder", `{"initial":"C:\\Users\\me\\Videos"}`)
	if code != 200 || out["path"] != `C:\Users\me\Videos\Picked` || out["cancelled"] == true {
		t.Errorf("pick folder = %d %v", code, out)
	}
	if gotInitial != `C:\Users\me\Videos` {
		t.Errorf("initial path = %q, want typed value", gotInitial)
	}

	// Empty initial falls back to the configured output folder.
	gotInitial = ""
	pickFolderFn = func(initial string) (string, bool, error) {
		gotInitial = initial
		return `C:\Picked`, false, nil
	}
	code, out, _ = call(t, ts, "POST", "/api/pick-folder", `{}`)
	if code != 200 || out["path"] != `C:\Picked` {
		t.Errorf("pick folder default initial = %d %v", code, out)
	}
	if strings.TrimSpace(gotInitial) == "" {
		t.Error("default output folder was not passed as initial path")
	}

	// Cancel returns a clean cancelled result.
	pickFolderFn = func(string) (string, bool, error) { return "", true, nil }
	code, out, _ = call(t, ts, "POST", "/api/pick-folder", `{}`)
	if code != 200 || out["cancelled"] != true || out["path"] != nil {
		t.Errorf("cancel picker = %d %v", code, out)
	}

	// Native errors surface as a readable 500.
	pickFolderFn = func(string) (string, bool, error) { return "", false, errors.New("dialog unavailable") }
	code, out, _ = call(t, ts, "POST", "/api/pick-folder", `{}`)
	if code != 500 || !strings.Contains(out["error"].(string), "dialog unavailable") {
		t.Errorf("picker error = %d %v", code, out)
	}
}
