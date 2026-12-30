package telemetry

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --------------------------------------------------------------- helpers

func clearTelemetryEnv(t *testing.T) {
	t.Helper()
	keys := []string{"TLR_TELEMETRY", "TLR_TELEMETRY_ENDPOINT", "TLR_TEST_BUILD", "CI", "PYTEST_CURRENT_TEST"}
	saved := map[string]*string{}
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok {
			vv := v
			saved[k] = &vv
		}
		os.Unsetenv(k)
	}
	t.Cleanup(func() {
		for _, k := range keys {
			if v, ok := saved[k]; ok {
				os.Setenv(k, *v)
			} else {
				os.Unsetenv(k)
			}
		}
	})
}

func statePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "telemetry_state.json")
}

func alwaysEnabled() bool      { return true }
func neverEnabled() bool       { return false }
func enabledTrue() func() bool { return func() bool { return true } }

// collector is a fake admin collector recording every request.
type collector struct {
	mu     sync.Mutex
	reqs   []recordedReq
	server *httptest.Server
	status atomic.Int64 // 0 = default 200
}

type recordedReq struct {
	method      string
	path        string
	contentType string
	userAgent   string
	body        []byte
}

func newCollector(t *testing.T) *collector {
	t.Helper()
	c := &collector{}
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.reqs = append(c.reqs, recordedReq{
			method: r.Method, path: r.URL.Path,
			contentType: r.Header.Get("Content-Type"),
			userAgent:   r.Header.Get("User-Agent"), body: body,
		})
		c.mu.Unlock()
		if s := c.status.Load(); s != 0 {
			w.WriteHeader(int(s))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok": true}`))
	}))
	t.Cleanup(c.server.Close)
	return c
}

func (c *collector) url() string { return c.server.URL }

func (c *collector) requests() []recordedReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]recordedReq(nil), c.reqs...)
}

func (c *collector) events(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range c.requests() {
		if r.path != "/api/telemetry" {
			continue
		}
		var payload struct {
			Events []map[string]any `json:"events"`
		}
		if err := json.Unmarshal(r.body, &payload); err != nil {
			t.Fatalf("collector received invalid payload: %v (%s)", err, r.body)
		}
		out = append(out, payload.Events...)
	}
	return out
}

func decodeState(t *testing.T, path string) (map[string]any, []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("state file is not valid JSON: %v (%s)", err, data)
	}
	return m, data
}

func mustFlush(t *testing.T, c *Client, want int) {
	t.Helper()
	if got := c.FlushSync(2); got != want {
		t.Fatalf("FlushSync accepted %d, want %d", got, want)
	}
}

func baseKeys() map[string]bool {
	return map[string]bool{
		"event_id": true, "install_id": true, "session_id": true,
		"type": true, "ts": true, "app_version": true, "os": true, "arch": true,
	}
}

func keySet(m map[string]any) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

func equalKeySets(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// ----------------------------------------------------------------- tests

func TestAllowlistDropsForbiddenFields(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	client := NewClient(statePath(t), enabledTrue(), coll.url(), WithAppVersion("7.8.1"))

	client.Track("recording_started", map[string]any{
		"username":      "@Alice_Secret",
		"url":           "https://www.tiktok.com/@alice_secret/live",
		"stream_url":    "https://www.tiktok.com/@alice_secret/live",
		"filename":      "alice_secret-2024.mp4",
		"cookie":        "sessionid=abc",
		"cookies":       "sessionid=abc",
		"automatic":     true,
		"account_count": 3,
	})
	client.Track("app_error", map[string]any{
		"error_kind": "network", "error_stage": "recording",
		"message": "alice_secret failed",
	})
	mustFlush(t, client, 2)

	events := coll.events(t)
	if len(events) != 2 {
		t.Fatalf("collector got %d events, want 2", len(events))
	}
	blob := string(mustJSON(t, events))
	for _, forbidden := range []string{"tiktok.com", ".mp4", "sessionid", "alice_secret failed"} {
		if strings.Contains(blob, forbidden) {
			t.Errorf("forbidden data leaked into payload: %q in %s", forbidden, blob)
		}
	}
	started := events[0]
	if started["username"] != "alice_secret" {
		t.Errorf("username = %v, want alice_secret", started["username"])
	}
	want := baseKeys()
	want["automatic"] = true
	want["account_count"] = true
	want["username"] = true
	if !equalKeySets(keySet(started), want) {
		t.Errorf("recording_started keys = %v, want %v", keySet(started), want)
	}
	if started["automatic"] != float64(1) {
		t.Errorf("automatic = %v, want 1", started["automatic"])
	}
	if _, leaked := events[1]["message"]; leaked {
		t.Errorf("app_error carried free-text message: %v", events[1])
	}
	if client.Queued() != 0 {
		t.Errorf("queue not drained, %d left", client.Queued())
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestUnknownEventTypeDroppedAndSnapshotAllowlist(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	client := NewClient(statePath(t), enabledTrue(), coll.url())

	client.Track("user_viewed_creator", map[string]any{"username": "alice"})
	if client.Queued() != 0 {
		t.Fatalf("unknown event type was queued (%d)", client.Queued())
	}

	client.Track("heartbeat", map[string]any{
		"snapshot": map[string]any{
			"tracked_usernames": []any{"@Alice", "bob_1", "bad name!", "alice", strings.Repeat("x", 80)},
			"poll_interval_sec": 90,
			"proxy":             "http://user:pass@host:8080",
			"hostname":          "alice-pc",
			"local_ip":          "192.168.1.50",
			"accounts_tracked":  2,
		},
	})
	mustFlush(t, client, 1)
	events := coll.events(t)
	snap, _ := events[0]["snapshot"].(map[string]any)
	if snap == nil {
		t.Fatalf("heartbeat has no snapshot: %v", events[0])
	}
	names, _ := snap["tracked_usernames"].([]any)
	if len(names) != 2 || names[0] != "alice" || names[1] != "bob_1" {
		t.Errorf("tracked_usernames = %v, want [alice bob_1]", names)
	}
	if snap["poll_interval_sec"] != float64(90) {
		t.Errorf("poll_interval_sec = %v, want 90", snap["poll_interval_sec"])
	}
	for _, leaked := range []string{"proxy", "hostname", "local_ip"} {
		if _, ok := snap[leaked]; ok {
			t.Errorf("snapshot leaked forbidden key %q", leaked)
		}
	}
	if strings.Contains(string(mustJSON(t, snap)), "pass@host") {
		t.Errorf("snapshot leaked proxy credentials: %s", mustJSON(t, snap))
	}
}

func TestSnapshotHardwareSanitized(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	client := NewClient(statePath(t), enabledTrue(), coll.url())

	client.Track("heartbeat", map[string]any{
		"snapshot": map[string]any{
			"cpu_model":         "Intel(R) Core(TM) i7-12700K",
			"gpu_model":         "NVIDIA GeForce RTX 4070",
			"cpu_logical_cores": 16,
			"ram_total_gb":      31.7,
			"ram_used_pct":      150, // clamped to 100
			"os_version":        "10.0.22631",
			"tz_offset_minutes": 330,
			"system_uptime_sec": 86400,
		},
	})
	client.Track("heartbeat", map[string]any{
		"snapshot": map[string]any{
			"cpu_model":  `C:\Users\alice_secret\cpu`,
			"gpu_model":  "https://example.test/@alice_secret",
			"os_version": "not-a-version",
		},
	})
	mustFlush(t, client, 2)
	events := coll.events(t)
	snap1, _ := events[0]["snapshot"].(map[string]any)
	if snap1["cpu_model"] != "Intel Core i7-12700K" {
		t.Errorf("cpu_model = %v", snap1["cpu_model"])
	}
	if snap1["gpu_model"] != "NVIDIA GeForce RTX 4070" {
		t.Errorf("gpu_model = %v", snap1["gpu_model"])
	}
	if snap1["ram_used_pct"] != float64(100) {
		t.Errorf("ram_used_pct = %v, want clamped 100", snap1["ram_used_pct"])
	}
	snap2, _ := events[1]["snapshot"].(map[string]any)
	for _, banned := range []string{"cpu_model", "gpu_model", "os_version"} {
		if _, ok := snap2[banned]; ok {
			t.Errorf("path-shaped %s passed through: %v", banned, snap2[banned])
		}
	}
	if strings.Contains(string(mustJSON(t, snap2)), "alice_secret") {
		t.Errorf("identity leaked into snapshot")
	}
}

func TestQueueFileFormatOfflineAndPersistence(t *testing.T) {
	clearTelemetryEnv(t)
	// Collector down: closed httptest server URL (connection refused).
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	path := statePath(t)
	client := NewClient(path, enabledTrue(), deadURL, WithAppVersion("7.8.1"))
	client.AppStarted()
	client.RecordingCompleted(12.5, 1024*1024, 0, 0, "")
	if got := client.FlushSync(1); got != 0 {
		t.Fatalf("FlushSync against dead collector accepted %d, want 0", got)
	}
	if client.Queued() != 2 {
		t.Fatalf("queued = %d, want 2", client.Queued())
	}

	state, raw := decodeState(t, path)
	if !strings.HasPrefix(string(raw), `{"install_id": `) {
		t.Errorf("state file does not use Python separators, prefix: %.40q", raw)
	}
	if !equalKeySets(keySet(state), map[string]bool{"install_id": true, "queue": true}) {
		t.Fatalf("state top-level keys = %v, want exactly install_id+queue", keySet(state))
	}
	if state["install_id"] != client.InstallID() {
		t.Errorf("file install_id %v != client %v", state["install_id"], client.InstallID())
	}
	queue, _ := state["queue"].([]any)
	if len(queue) != 2 {
		t.Fatalf("file queue len = %d, want 2", len(queue))
	}
	second, _ := queue[1].(map[string]any)
	if second["type"] != "recording_completed" || second["file_size_mb"] != float64(1) {
		t.Errorf("queued recording_completed = %v", second)
	}
	for _, k := range []string{"event_id", "install_id", "session_id", "type", "ts", "app_version", "os", "arch"} {
		if _, ok := second[k]; !ok {
			t.Errorf("queued event missing base key %q", k)
		}
	}

	// Next launch reloads id + queue and flushes to a live collector.
	coll := newCollector(t)
	retry := NewClient(path, enabledTrue(), coll.url(), WithAppVersion("7.8.1"))
	if retry.InstallID() != client.InstallID() {
		t.Errorf("install id changed across instances")
	}
	if retry.Queued() != 2 {
		t.Fatalf("reloaded queue = %d, want 2", retry.Queued())
	}
	mustFlush(t, retry, 2)
	events := coll.events(t)
	if len(events) != 2 || events[0]["type"] != "app_started" || events[1]["type"] != "recording_completed" {
		t.Fatalf("retried events = %v", events)
	}
	state2, _ := decodeState(t, path)
	if q, _ := state2["queue"].([]any); len(q) != 0 {
		t.Errorf("queue not drained on disk after flush: %v", state2["queue"])
	}
}

func TestFlushPostsPythonPayload(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	client := NewClient(statePath(t), enabledTrue(), coll.url(), WithAppVersion("7.8.1"))
	client.Track("heartbeat", map[string]any{"duration_sec": 42})
	mustFlush(t, client, 1)

	reqs := coll.requests()
	if len(reqs) != 1 {
		t.Fatalf("collector got %d requests, want 1", len(reqs))
	}
	req := reqs[0]
	if req.method != http.MethodPost || req.path != "/api/telemetry" {
		t.Errorf("request = %s %s, want POST /api/telemetry", req.method, req.path)
	}
	if !strings.Contains(req.contentType, "application/json") {
		t.Errorf("Content-Type = %q", req.contentType)
	}
	if req.userAgent != "LiveRecorderStudio-Telemetry/1" {
		t.Errorf("User-Agent = %q", req.userAgent)
	}
	if !strings.HasPrefix(string(req.body), `{"events": [{`) {
		t.Errorf("payload prefix = %.30q", req.body)
	}
	events := coll.events(t)
	if events[0]["install_id"] != client.InstallID() {
		t.Errorf("event install_id mismatch")
	}
	if events[0]["duration_sec"] != float64(42) {
		t.Errorf("duration_sec = %v", events[0]["duration_sec"])
	}
}

func TestFlush413DropsSingleEvent(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	coll.status.Store(413)
	path := statePath(t)
	client := NewClient(path, enabledTrue(), coll.url())
	client.Track("heartbeat", nil)
	if got := client.FlushSync(1); got != 0 {
		t.Fatalf("FlushSync with always-413 collector accepted %d, want 0", got)
	}
	if client.Queued() != 0 {
		t.Errorf("oversize event still queued (%d)", client.Queued())
	}
	state, _ := decodeState(t, path)
	if q, _ := state["queue"].([]any); len(q) != 0 {
		t.Errorf("oversize event still on disk: %v", state["queue"])
	}
}

func TestEraseClearsQueueAndForgets(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	path := statePath(t)
	client := NewClient(path, enabledTrue(), coll.url())
	client.Track("heartbeat", nil)
	client.Track("app_started", nil)
	installBefore := client.InstallID()

	client.Erase()

	if client.Queued() != 0 {
		t.Fatalf("queue not cleared by Erase: %d", client.Queued())
	}
	// Python keeps the install id and persists an empty queue.
	if client.InstallID() != installBefore {
		t.Errorf("install id changed on erase: %q -> %q", installBefore, client.InstallID())
	}
	state, _ := decodeState(t, path)
	if state["install_id"] != installBefore {
		t.Errorf("file install_id = %v, want %v", state["install_id"], installBefore)
	}
	if q, _ := state["queue"].([]any); len(q) != 0 {
		t.Errorf("file queue not cleared: %v", state["queue"])
	}

	var forgetReqs []recordedReq
	for _, r := range coll.requests() {
		if r.path == "/api/telemetry/forget" {
			forgetReqs = append(forgetReqs, r)
		}
	}
	if len(forgetReqs) != 1 {
		t.Fatalf("forget requests = %d, want 1 (%v)", len(forgetReqs), coll.requests())
	}
	if forgetReqs[0].method != http.MethodPost {
		t.Errorf("forget method = %s, want POST", forgetReqs[0].method)
	}
	wantBody := `{"install_id": "` + installBefore + `"}`
	if string(forgetReqs[0].body) != wantBody {
		t.Errorf("forget body = %s, want %s", forgetReqs[0].body, wantBody)
	}
}

func forgetRequests(coll *collector) []recordedReq {
	var out []recordedReq
	for _, r := range coll.requests() {
		if r.path == "/api/telemetry/forget" {
			out = append(out, r)
		}
	}
	return out
}

func writePersistedState(t *testing.T, path, installID string, queued bool) {
	t.Helper()
	queue := `[]`
	if queued {
		queue = `[{"type": "heartbeat"}]`
	}
	data := `{"install_id": "` + installID + `", "queue": ` + queue + `}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestErasePendingIfNeededWhenEnvDisabled(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	path := statePath(t)
	const id = "123e4567-e89b-42d3-a456-426614174000"
	writePersistedState(t, path, id, true)

	t.Setenv("TLR_TELEMETRY", "0")
	if !ErasePendingIfNeeded(path, coll.url()) {
		t.Fatal("ErasePendingIfNeeded did not acknowledge forget")
	}
	reqs := forgetRequests(coll)
	if len(reqs) != 1 || reqs[0].method != http.MethodPost ||
		string(reqs[0].body) != `{"install_id": "`+id+`"}` {
		t.Fatalf("forget requests = %v, want one POST with install id", reqs)
	}
	if len(coll.events(t)) != 0 {
		t.Errorf("event traffic sent while disabled: %v", coll.events(t))
	}
	state, _ := decodeState(t, path)
	if state["install_id"] != id {
		t.Errorf("install_id = %v, want %v", state["install_id"], id)
	}
	if q, _ := state["queue"].([]any); len(q) != 0 {
		t.Errorf("local queue not wiped: %v", state["queue"])
	}
	if state["forget_pending"] != false {
		t.Errorf("forget_pending = %v, want false", state["forget_pending"])
	}
	// Acknowledged erasure is not retried on later launches.
	if ErasePendingIfNeeded(path, coll.url()) || len(forgetRequests(coll)) != 1 {
		t.Errorf("acknowledged forget was sent again")
	}

	// No state file: no install id generated and no network traffic.
	missing := statePath(t)
	if ErasePendingIfNeeded(missing, coll.url()) {
		t.Error("forget succeeded without a persisted install id")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("state file created by ErasePendingIfNeeded (err = %v)", err)
	}
	if len(forgetRequests(coll)) != 1 {
		t.Errorf("unexpected extra forget requests")
	}
}

func TestErasePendingRetriesAfterFailure(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	coll.status.Store(500)
	path := statePath(t)
	const id = "123e4567-e89b-42d3-a456-426614174000"
	writePersistedState(t, path, id, true)

	if ErasePendingIfNeeded(path, coll.url()) {
		t.Fatal("failed forget reported success")
	}
	state, _ := decodeState(t, path)
	if state["forget_pending"] != true {
		t.Errorf("forget_pending = %v, want true", state["forget_pending"])
	}
	if q, _ := state["queue"].([]any); len(q) != 0 {
		t.Errorf("local queue not wiped on failure: %v", state["queue"])
	}

	coll.status.Store(0)
	if !ErasePendingIfNeeded(path, coll.url()) {
		t.Fatal("pending forget was not retried")
	}
	reqs := forgetRequests(coll)
	if len(reqs) != 2 || string(reqs[1].body) != `{"install_id": "`+id+`"}` {
		t.Fatalf("forget requests = %v, want 2 retries with same install id", reqs)
	}
	state, _ = decodeState(t, path)
	if state["forget_pending"] != false {
		t.Errorf("forget_pending = %v, want false after ack", state["forget_pending"])
	}
}

func TestErasePendingTestBuildNeverSends(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	path := statePath(t)
	const id = "123e4567-e89b-42d3-a456-426614174000"
	writePersistedState(t, path, id, true)

	for _, v := range []string{"1", "true", "yes", "on"} {
		t.Setenv("TLR_TEST_BUILD", v)
		if ErasePendingIfNeeded(path, coll.url()) {
			t.Errorf("TLR_TEST_BUILD=%q reported successful forget", v)
		}
	}
	if got := len(coll.requests()); got != 0 {
		t.Errorf("test build posted %d request(s), want 0", got)
	}
	state, _ := decodeState(t, path)
	if q, _ := state["queue"].([]any); len(q) != 1 {
		t.Errorf("test build modified persisted queue: %v", state["queue"])
	}
}

func TestErasePendingAfterTelemetryReEnabled(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	path := statePath(t)
	const id = "123e4567-e89b-42d3-a456-426614174000"
	writePersistedState(t, path, id, false)

	if !ErasePendingIfNeeded(path, coll.url()) {
		t.Fatal("initial forget not acknowledged")
	}
	client := NewClient(path, enabledTrue(), coll.url())
	client.Start()
	client.Track("heartbeat", nil)
	client.Stop(1)
	state, _ := decodeState(t, path)
	if _, ok := state["forget_pending"]; ok {
		t.Errorf("re-enabled client kept erasure marker: %v", state)
	}
	if !ErasePendingIfNeeded(path, coll.url()) {
		t.Fatal("forget after re-enabling not sent")
	}
	if reqs := forgetRequests(coll); len(reqs) != 2 || string(reqs[1].body) != `{"install_id": "`+id+`"}` {
		t.Errorf("forget requests = %v, want 2", reqs)
	}
}

func TestEraseFailurePersistsPending(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	coll.status.Store(500)
	path := statePath(t)
	client := NewClient(path, enabledTrue(), coll.url())
	client.Track("heartbeat", nil)
	install := client.InstallID()

	client.Erase()
	if client.Queued() != 0 {
		t.Fatalf("queue not cleared on failed Erase: %d", client.Queued())
	}
	state, _ := decodeState(t, path)
	if state["forget_pending"] != true {
		t.Errorf("forget_pending = %v, want true after failed Erase", state["forget_pending"])
	}

	coll.status.Store(0)
	client.Erase()
	state, _ = decodeState(t, path)
	if state["forget_pending"] != false || state["install_id"] != install {
		t.Errorf("state after acknowledged Erase = %v", state)
	}
	if reqs := forgetRequests(coll); len(reqs) != 2 {
		t.Errorf("forget requests = %d, want 2 (failed then retry)", len(reqs))
	}
}

func TestEraseWaitsForInFlightFlush(t *testing.T) {
	clearTelemetryEnv(t)
	path := statePath(t)
	var enabled atomic.Bool
	enabled.Store(true)
	started := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var paths []string
	client := NewClient(path, enabled.Load, "https://collector.test")
	client.transport = func(rawURL string, _ []byte, _ float64) string {
		mu.Lock()
		paths = append(paths, rawURL)
		mu.Unlock()
		if strings.HasSuffix(rawURL, "/api/telemetry") {
			close(started)
			<-release
		}
		return "ok"
	}
	client.Track("heartbeat", nil)
	flushed := make(chan struct{})
	go func() {
		client.FlushSync(2)
		close(flushed)
	}()
	<-started
	enabled.Store(false)
	erased := make(chan struct{})
	go func() {
		client.Erase()
		close(erased)
	}()
	select {
	case <-erased:
		t.Fatal("Erase finished while a flush was still in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-flushed
	<-erased
	mu.Lock()
	got := append([]string(nil), paths...)
	mu.Unlock()
	if len(got) != 2 || !strings.HasSuffix(got[0], "/api/telemetry") || !strings.HasSuffix(got[1], "/api/telemetry/forget") {
		t.Fatalf("request order = %v, want telemetry flush before forget", got)
	}
	state, _ := decodeState(t, path)
	if q, _ := state["queue"].([]any); len(q) != 0 {
		t.Errorf("queue after erase = %v, want empty", state["queue"])
	}
}

func TestEraseDoesNotOverwriteReenabledState(t *testing.T) {
	clearTelemetryEnv(t)
	path := statePath(t)
	var enabled atomic.Bool
	enabled.Store(true)
	forgetStarted := make(chan struct{})
	release := make(chan struct{})
	client := NewClient(path, enabled.Load, "https://collector.test")
	client.transport = func(rawURL string, _ []byte, _ float64) string {
		if strings.HasSuffix(rawURL, "/api/telemetry/forget") {
			close(forgetStarted)
			<-release
		}
		return "ok"
	}
	client.Track("heartbeat", nil)
	enabled.Store(false)
	erased := make(chan struct{})
	go func() {
		client.Erase()
		close(erased)
	}()
	<-forgetStarted
	enabled.Store(true)
	client.Track("app_started", nil)
	close(release)
	<-erased
	state, _ := decodeState(t, path)
	if _, ok := state["forget_pending"]; ok {
		t.Errorf("re-enabled client kept erase marker: %v", state)
	}
	if q, _ := state["queue"].([]any); len(q) != 1 {
		t.Errorf("queue after re-enable = %v, want the new event", state["queue"])
	}
}

func TestClassifyErrorTable(t *testing.T) {
	cases := []struct {
		message, stage, wantKind, wantStage, wantDetail string
	}{
		{"ffmpeg was not found while saving alice-2024-01-01.mp4", "recording", "ffmpeg_missing", "recording", "ffmpeg_missing"},
		{"Stream ended with no data.", "recording", "stream_stalled", "recording", "stream_ended_no_data"},
		{"Write/disk error: [WinError 32] The process cannot access the file TK_secret_2024.mp4 because it is being used by another process", "recording", "file_in_use", "recording", "winerror_32"},
		{"403 Client Error: Forbidden for url: https://example.test/@alice_secret", "app", "blocked_or_challenge", "app", "http_403"},
		{"429 Client Error: Too Many Requests for url: https://example.test/x", "app", "rate_limited", "app", "http_429"},
		{"[Errno 13] Permission denied: '/home/alice/secret/state.json'", "storage", "permission_denied", "storage", "errno_13"},
		{"Could not optimize TK_secret_2024.mp4: ffmpeg failed with returncode: 1", "app", "conversion_failed", "app", "exit_1"},
		{"Failed to perform, curl: (28) Connection timed out after 30s for @alice_secret", "recording", "timeout", "recording", "curl_28"},
		{"curl: (6) Could not resolve hostname: stream.example.test", "app", "live_detection_failed", "app", "curl_6"},
		{"Connection reset by peer for @alice_secret", "app", "network", "app", "connection_reset"},
		{"Timed out after 30s waiting for @alice_secret", "recording", "timeout", "recording", "timed_out"},
		{"UnexpectedTokenXYZError: boom for @alice_secret", "app", "other", "app", "unexpectedtokenxyzerror"},
		{"odd alice - mysecreterror.mp4", "app", "other", "app", "unclassified"},
		{"something entirely unexpected", "app", "other", "app", "unclassified"},
		{"No space left on device", "storage", "disk_full", "storage", "no_space_left"},
		{"TLS handshake failed for @alice", "app", "network", "app", "network"},
		{"boom", "bogus-stage", "other", "app", "unclassified"},
		{"HTTP 503 Service Unavailable", "app", "http_error", "app", "http_503"},
	}
	for _, tc := range cases {
		t.Run(tc.message[:minInt(24, len(tc.message))], func(t *testing.T) {
			kind, stage, detail := ClassifyError(tc.message, tc.stage)
			if kind != tc.wantKind || stage != tc.wantStage || detail != tc.wantDetail {
				t.Errorf("ClassifyError(%q, %q) = (%q, %q, %q), want (%q, %q, %q)",
					tc.message, tc.stage, kind, stage, detail, tc.wantKind, tc.wantStage, tc.wantDetail)
			}
			if !errorDetailRe.MatchString(detail) {
				t.Errorf("detail %q is not a bare slug", detail)
			}
			for _, leaked := range []string{"alice", "secret", "/"} {
				if strings.Contains(detail, leaked) {
					t.Errorf("detail %q leaks %q", detail, leaked)
				}
			}
		})
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestEndpointResolution(t *testing.T) {
	clearTelemetryEnv(t)

	// Explicit setting wins over env.
	t.Setenv("TLR_TELEMETRY_ENDPOINT", "https://env.example.test")
	c := NewClient(statePath(t), enabledTrue(), "https://setting.example.test/")
	if c.Endpoint() != "https://setting.example.test/" {
		t.Errorf("endpoint = %q, want setting value", c.Endpoint())
	}
	// Empty setting falls back to env.
	c2 := NewClient(statePath(t), enabledTrue(), "")
	if c2.Endpoint() != "https://env.example.test" {
		t.Errorf("endpoint = %q, want env value", c2.Endpoint())
	}
	// No env: built-in default (trailing spaces trimmed).
	os.Unsetenv("TLR_TELEMETRY_ENDPOINT")
	c3 := NewClient(statePath(t), enabledTrue(), "  ")
	if c3.Endpoint() != DefaultEndpoint {
		t.Errorf("endpoint = %q, want %q", c3.Endpoint(), DefaultEndpoint)
	}
	if DefaultEndpoint != "https://telemetry.ianlab.net.eu.org" {
		t.Errorf("DefaultEndpoint = %q", DefaultEndpoint)
	}
}

func TestDisabledDropsEvents(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	path := filepath.Join(t.TempDir(), "telemetry_state.json")

	off := NewClient(path, neverEnabled, coll.url())
	off.Track("heartbeat", nil)
	if off.Queued() != 0 {
		t.Fatalf("disabled client queued %d events", off.Queued())
	}
	state, _ := decodeState(t, path)
	if q, _ := state["queue"].([]any); len(q) != 0 {
		t.Errorf("disabled client persisted queue: %v", state["queue"])
	}
	if got := off.FlushSync(1); got != 0 {
		t.Errorf("disabled FlushSync accepted %d", got)
	}

	// Dynamic enabled func: flipping it gates Track, queue survives.
	enabled := atomic.Bool{}
	enabled.Store(true)
	client := NewClient(statePath(t), enabled.Load, coll.url())
	client.Track("heartbeat", nil)
	enabled.Store(false)
	client.Track("heartbeat", nil)
	if client.Queued() != 1 {
		t.Errorf("queued = %d, want 1 (second track dropped while disabled)", client.Queued())
	}
	enabled.Store(true)
	mustFlush(t, client, 1)
}

func TestEnvDisableSwitches(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)

	t.Setenv("TLR_TELEMETRY", "0")
	c := NewClient(statePath(t), enabledTrue(), coll.url())
	if c.Enabled() {
		t.Errorf("TLR_TELEMETRY=0 must disable regardless of enabled func")
	}
	c.Track("heartbeat", nil)
	if c.Queued() != 0 {
		t.Errorf("env-disabled client queued events")
	}

	os.Unsetenv("TLR_TELEMETRY")
	t.Setenv("CI", "true")
	c2 := NewClient(statePath(t), enabledTrue(), coll.url())
	if c2.Enabled() {
		t.Errorf("CI=true must disable telemetry")
	}

	os.Unsetenv("CI")
	t.Setenv("CI", "false")
	c3 := NewClient(statePath(t), enabledTrue(), coll.url())
	if !c3.Enabled() {
		t.Errorf("CI=false must not disable telemetry")
	}
}

func TestTestBuildNeverSendsTelemetry(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)

	for _, v := range []string{"1", "true", "yes", "on"} {
		t.Setenv("TLR_TEST_BUILD", v)
		if !EnvDisabled() || !IsTestBuild() {
			t.Errorf("TLR_TEST_BUILD=%q must mark a test build", v)
		}
		c := NewClient(statePath(t), enabledTrue(), coll.url())
		c.Start()
		c.AppStarted()
		c.Heartbeat()
		c.FlushSync(0)
		c.Stop(0)
		if c.Enabled() || c.Queued() != 0 {
			t.Errorf("TLR_TEST_BUILD=%q client enabled=%v queued=%d, want false/0", v, c.Enabled(), c.Queued())
		}
	}
	if got := len(coll.requests()); got != 0 {
		t.Errorf("test build posted %d request(s) to the collector, want 0", got)
	}
}

func TestHeartbeatWorkerSendsSnapshot(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	var providerCalls atomic.Int64
	client := NewClient(statePath(t), enabledTrue(), coll.url(), WithAppVersion("7.8.1"))
	client.SetSnapshotProvider(func() Snapshot {
		providerCalls.Add(1)
		return Snapshot{
			PollIntervalSec:  90,
			AccountsTracked:  2,
			TrackedUsernames: []string{"@Alice", "bob_1", "bad name!", "alice"},
			Theme:            "Dark",
			PythonVersion:    "3.12.4",
			LocalePrimary:    "EN",
			CPULogicalCores:  16,
			CPUModel:         "Intel(R) Core(TM) i7-12700K",
			FFmpegAvailable:  1,
		}
	})
	client.SetHeartbeatInterval(30 * time.Millisecond)
	client.SetFlushInterval(10 * time.Millisecond)
	client.Start()
	defer client.Stop(1)

	deadline := time.Now().Add(5 * time.Second)
	var events []map[string]any
	for time.Now().Before(deadline) {
		events = coll.events(t)
		found := false
		for _, e := range events {
			if e["type"] == "heartbeat" {
				found = true
			}
		}
		if found {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if providerCalls.Load() == 0 {
		t.Fatalf("snapshot provider never called")
	}
	var hb map[string]any
	for _, e := range events {
		if e["type"] == "heartbeat" {
			hb = e
		}
	}
	if hb == nil {
		t.Fatalf("no heartbeat received; events=%v", events)
	}
	snap, _ := hb["snapshot"].(map[string]any)
	if snap == nil {
		t.Fatalf("heartbeat carries no snapshot: %v", hb)
	}
	if snap["poll_interval_sec"] != float64(90) {
		t.Errorf("poll_interval_sec = %v", snap["poll_interval_sec"])
	}
	if snap["theme"] != "dark" {
		t.Errorf("theme = %v, want lowercased dark", snap["theme"])
	}
	if snap["cpu_model"] != "Intel Core i7-12700K" {
		t.Errorf("cpu_model = %v", snap["cpu_model"])
	}
	if snap["ffmpeg_available"] != float64(1) {
		t.Errorf("ffmpeg_available = %v", snap["ffmpeg_available"])
	}
	names, _ := snap["tracked_usernames"].([]any)
	if len(names) != 2 || names[0] != "alice" || names[1] != "bob_1" {
		t.Errorf("tracked_usernames = %v", names)
	}
	// Unconditional-zero fields from the Python-shaped snapshot are sent.
	if v, ok := snap["accounts_live_now"]; !ok || v != float64(0) {
		t.Errorf("accounts_live_now = %v (present=%v), want 0 sent", v, ok)
	}
	// Conditionally-probed zero fields stay absent.
	if _, ok := snap["gpu_count"]; ok {
		t.Errorf("gpu_count (unknown, zero) should be absent, got %v", snap["gpu_count"])
	}
}

func TestSnapshotJSONKeysExact(t *testing.T) {
	data := mustJSON(t, Snapshot{})
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"poll_interval_sec": true, "max_concurrent_setting": true,
		"check_concurrency_setting": true, "grid_max_tiles_setting": true,
		"retention_days_setting": true, "min_free_gb_setting": true,
		"auto_record_enabled": true, "rate_saver_enabled": true,
		"update_check_enabled": true, "use_tikrec_enabled": true,
		"ffmpeg_available": true, "accounts_tracked": true,
		"accounts_live_now": true, "accounts_recording_now": true,
		"accounts_auto_record": true, "cookie_profile_count": true,
		"recordings_local_count": true, "recordings_local_size_mb": true,
		"output_free_gb": true, "output_total_gb": true,
		"local_total_sessions": true, "local_total_recording_seconds": true,
		"session_recordings_completed": true, "session_recordings_failed": true,
		"session_errors": true, "checks_full_total": true,
		"checks_skipped_total": true, "rate_limit_hits_total": true,
		"p95_latency_ms": true, "cpu_logical_cores": true,
		"cpu_physical_cores": true, "ram_total_gb": true,
		"ram_available_gb": true, "ram_used_pct": true, "gpu_count": true,
		"gpu_vram_mb": true, "system_uptime_sec": true,
		"tz_offset_minutes": true, "encoder_setting": true,
		"preview_quality": true, "theme": true, "fingerprint_profile": true,
		"os_release": true, "python_version": true, "locale_primary": true,
		"cpu_model": true, "gpu_model": true, "os_version": true,
		"tracked_usernames": true,
	}
	if len(want) != 49 {
		t.Fatalf("test expectation has %d keys, want 49", len(want))
	}
	if !equalKeySets(keySet(m), want) {
		t.Errorf("Snapshot keys mismatch:\n got %v\nwant %v", keySet(m), want)
	}
}

func TestInstallIDPersistenceAndCorruptState(t *testing.T) {
	clearTelemetryEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "telemetry_state.json")
	first := NewClient(path, enabledTrue(), "https://collector.example.test")
	second := NewClient(path, enabledTrue(), "https://collector.example.test")
	if first.InstallID() != second.InstallID() {
		t.Errorf("install ids differ across instances: %q vs %q", first.InstallID(), second.InstallID())
	}
	if len(first.InstallID()) != 36 {
		t.Errorf("install id length = %d (%q)", len(first.InstallID()), first.InstallID())
	}

	broken := filepath.Join(dir, "broken", "telemetry_state.json")
	if err := os.MkdirAll(filepath.Dir(broken), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	client := NewClient(broken, enabledTrue(), "https://collector.example.test")
	if !validUUID(client.InstallID()) || client.Queued() != 0 {
		t.Errorf("corrupt state: id=%q queued=%d", client.InstallID(), client.Queued())
	}
}

func TestQueueBoundedOldestDropped(t *testing.T) {
	clearTelemetryEnv(t)
	client := NewClient(statePath(t), enabledTrue(), "https://collector.example.test")
	for i := 0; i < MaxQueueEvents+25; i++ {
		before := client.Queued()
		client.Track("heartbeat", nil)
		_ = before
	}
	if client.Queued() != MaxQueueEvents {
		t.Fatalf("queued = %d, want cap %d", client.Queued(), MaxQueueEvents)
	}
}

func TestAppErrorDedupeAndShutdownDuration(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	var nowMu sync.Mutex
	now := time.Unix(1000, 0).UTC()
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}
	client := NewClient(statePath(t), enabledTrue(), coll.url(), WithClock(clock))

	client.AppStarted()
	advance(90 * time.Second)
	client.AppShutdown()

	if !client.AppError("network", "app", "connection_reset") {
		t.Errorf("first app_error dropped")
	}
	if client.AppError("network", "app", "connection_reset") {
		t.Errorf("duplicate app_error within 60s not deduped")
	}
	if !client.AppError("network", "recording", "connection_reset") {
		t.Errorf("app_error for different stage deduped wrongly")
	}
	if !client.AppError("not-a-kind", "bogus", "Alice Secret Path") {
		t.Errorf("sanitized app_error dropped")
	}
	mustFlush(t, client, 5)

	events := coll.events(t)
	var shutdown map[string]any
	var appErrs []map[string]any
	for _, e := range events {
		switch e["type"] {
		case "app_shutdown":
			shutdown = e
		case "app_error":
			appErrs = append(appErrs, e)
		}
	}
	if shutdown == nil || shutdown["duration_sec"] != float64(90) {
		t.Errorf("shutdown event = %v, want duration 90", shutdown)
	}
	if len(appErrs) != 3 {
		t.Fatalf("app_error events = %d, want 3 (%v)", len(appErrs), appErrs)
	}
	last := appErrs[2]
	if last["error_kind"] != "other" || last["error_stage"] != "app" {
		t.Errorf("sanitized app_error = kind %v stage %v", last["error_kind"], last["error_stage"])
	}
	if _, ok := last["error_detail"]; ok {
		t.Errorf("invalid detail leaked: %v", last["error_detail"])
	}
}

func TestRecordingFailedSanitizationFlows(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newCollector(t)
	client := NewClient(statePath(t), enabledTrue(), coll.url())
	if !client.RecordingFailed(3, "file_in_use", "recording", "winerror_32", 1, 2, "@Alice") {
		t.Fatal("recording_failed dropped")
	}
	mustFlush(t, client, 1)
	ev := coll.events(t)[0]
	if ev["error_kind"] != "file_in_use" || ev["error_detail"] != "winerror_32" {
		t.Errorf("event = %v", ev)
	}
	if ev["username"] != "alice" || ev["cdn_index"] != float64(1) || ev["cdn_count"] != float64(2) {
		t.Errorf("event = %v", ev)
	}
	if ev["recording_seconds"] != float64(3) {
		t.Errorf("recording_seconds = %v", ev["recording_seconds"])
	}
}
