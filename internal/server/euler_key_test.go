package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/eulerchat"
)

func TestEulerKeySavedOnlyWhenVerified(t *testing.T) {
	euler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "good" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"day":{"max":100,"remaining":97,"reset_at":null}}`))
	}))
	defer euler.Close()
	old := eulerchat.APIBase
	eulerchat.APIBase = euler.URL
	defer func() { eulerchat.APIBase = old }()

	ts := newTestServer(t)
	stored := func() any {
		_, out, _ := call(t, ts, "GET", "/api/settings", "")
		return out["settings"].(map[string]any)["euler_api_key"]
	}
	if code, _, _ := call(t, ts, "POST", "/api/euler-key", `{"key":"bad"}`); code != 400 || stored() != "" {
		t.Errorf("bad key: code %d, stored %v", code, stored())
	}
	if code, _, _ := call(t, ts, "PUT", "/api/settings", `{"euler_api_key":"sneaky"}`); code != 200 || stored() != "" {
		t.Errorf("settings PUT: code %d, stored %v", code, stored())
	}
	if code, _, _ := call(t, ts, "POST", "/api/euler-key", `{"key":" good "}`); code != 200 || stored() != "good" {
		t.Errorf("good key: code %d, stored %v", code, stored())
	}
	if code, out, _ := call(t, ts, "GET", "/api/euler-usage", ""); code != 200 || out["rooms_day"].(map[string]any)["remaining"] != 97.0 {
		t.Errorf("usage: code %d, %v", code, out)
	}
	if code, _, _ := call(t, ts, "POST", "/api/euler-key", `{"key":""}`); code != 200 || stored() != "" {
		t.Errorf("remove: code %d, stored %v", code, stored())
	}
	if code, _, _ := call(t, ts, "GET", "/api/euler-usage", ""); code != 400 {
		t.Errorf("usage without a key: code %d", code)
	}
}
