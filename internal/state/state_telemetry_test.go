package state

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

// Telemetry is on by default; the setting remains available to turn it off.

// CI runners set CI=true, which is a telemetry kill switch. Clear those env
// variables so these tests exercise the State logic rather than the runner.
func clearTelemetryEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"CI", "TLR_TEST_BUILD", "TLR_TELEMETRY", "PYTEST_CURRENT_TEST"} {
		old, had := os.LookupEnv(key)
		os.Unsetenv(key)
		t.Cleanup(func() {
			if had {
				os.Setenv(key, old)
			}
		})
	}
}

func TestTelemetryDefaultOn(t *testing.T) {
	s := newTestState(t, nil)
	if got := s.SettingBool("telemetry_enabled", false); !got {
		t.Errorf("fresh install telemetry_enabled = false, want true (on by default)")
	}
}

func TestTelemetryStoredChoicePreserved(t *testing.T) {
	for _, want := range []bool{false, true} {
		s := newTestState(t, func(p *store.Payload) {
			p.Settings = map[string]any{"telemetry_enabled": want}
		})
		if got := s.SettingBool("telemetry_enabled", !want); got != want {
			t.Errorf("stored telemetry_enabled = %v, want %v", got, want)
		}
	}
}

func TestStartTelemetryCreatesClientWhenEnabled(t *testing.T) {
	clearTelemetryEnv(t)
	s := newTestState(t, nil)
	s.startTelemetry()
	if s.telemetryClient() == nil {
		t.Fatal("telemetry client not created while telemetry is enabled")
	}
	if _, err := os.Stat(filepath.Join(s.dataDir, "telemetry_state.json")); err != nil {
		t.Errorf("telemetry_state.json missing (stat err = %v), want it created while enabled", err)
	}
}

func TestStartTelemetrySkippedWhenDisabled(t *testing.T) {
	clearTelemetryEnv(t)
	s := newTestState(t, nil)
	s.Settings["telemetry_enabled"] = false
	s.startTelemetry()
	if s.telemetryClient() != nil {
		t.Fatal("telemetry client created while telemetry is disabled")
	}
	if _, err := os.Stat(filepath.Join(s.dataDir, "telemetry_state.json")); !os.IsNotExist(err) {
		t.Errorf("telemetry_state.json exists (stat err = %v), want none created while disabled", err)
	}
}

func TestTestBuildNeverCreatesTelemetryClient(t *testing.T) {
	clearTelemetryEnv(t)
	s := newTestState(t, nil)
	s.SetTelemetryDisabledByBuild(true)
	s.startTelemetry()
	s.RefreshTelemetry()
	if s.telemetryClient() != nil {
		t.Fatal("telemetry client created in a test build")
	}
	if _, err := os.Stat(filepath.Join(s.dataDir, "telemetry_state.json")); !os.IsNotExist(err) {
		t.Errorf("telemetry_state.json exists (stat err = %v), want none in a test build", err)
	}
	if pub := s.TelemetryPublic(); pub["disabled_by_build"] != true {
		t.Errorf("TelemetryPublic disabled_by_build = %v, want true", pub["disabled_by_build"])
	}
}

// forgetCollector records erasure attempts and rejects them while status != 0.
type forgetCollector struct {
	mu     sync.Mutex
	bodies []string
	other  int
	status atomic.Int64
	server *httptest.Server
}

func newForgetCollector(t *testing.T) *forgetCollector {
	t.Helper()
	c := &forgetCollector{}
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		if r.URL.Path == "/api/telemetry/forget" {
			c.bodies = append(c.bodies, string(body))
		} else {
			c.other++
		}
		c.mu.Unlock()
		if s := c.status.Load(); s != 0 {
			w.WriteHeader(int(s))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok": true}`))
	}))
	t.Cleanup(c.server.Close)
	return c
}

func (c *forgetCollector) url() string { return c.server.URL }

func (c *forgetCollector) snapshot() ([]string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.bodies...), c.other
}

func (c *forgetCollector) waitForForgets(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		bodies, _ := c.snapshot()
		if len(bodies) >= want {
			return bodies
		}
		time.Sleep(10 * time.Millisecond)
	}
	bodies, _ := c.snapshot()
	t.Fatalf("got %d forget requests, want %d", len(bodies), want)
	return nil
}

const testInstallID = "123e4567-e89b-42d3-a456-426614174000"

func writeTelemetryFile(t *testing.T, s *State, queued bool) {
	t.Helper()
	queue := `[]`
	if queued {
		queue = `[{"type": "heartbeat"}]`
	}
	path := filepath.Join(s.dataDir, "telemetry_state.json")
	if err := os.WriteFile(path, []byte(`{"install_id": "`+testInstallID+`", "queue": `+queue+`}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func waitForTelemetryFile(t *testing.T, s *State, wantPending any) map[string]any {
	t.Helper()
	path := filepath.Join(s.dataDir, "telemetry_state.json")
	deadline := time.Now().Add(3 * time.Second)
	var last map[string]any
	var lastErr error
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var m map[string]any
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatal(err)
			}
			last, lastErr = m, nil
			if m["forget_pending"] == wantPending {
				return m
			}
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("telemetry_state.json forget_pending = %v (err = %v), want %v",
				last["forget_pending"], lastErr, wantPending)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStartTelemetryDisabledBySettingSendsForget(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newForgetCollector(t)
	s := newTestState(t, func(p *store.Payload) {
		p.Settings = map[string]any{"telemetry_enabled": false, "telemetry_endpoint": coll.url()}
	})
	writeTelemetryFile(t, s, true)

	s.startTelemetry()
	bodies := coll.waitForForgets(t, 1)
	if bodies[0] != `{"install_id": "`+testInstallID+`"}` {
		t.Errorf("forget body = %s", bodies[0])
	}
	_, other := coll.snapshot()
	if other != 0 {
		t.Errorf("non-forget telemetry requests = %d, want 0", other)
	}
	if s.telemetryClient() != nil {
		t.Fatal("telemetry client created while disabled")
	}
	st := waitForTelemetryFile(t, s, false)
	if q, _ := st["queue"].([]any); len(q) != 0 {
		t.Errorf("queue not wiped: %v", st["queue"])
	}
	if st["install_id"] != testInstallID {
		t.Errorf("telemetry state after forget = %v", st)
	}
}

func TestStartTelemetryEnvDisabledSendsForget(t *testing.T) {
	clearTelemetryEnv(t)
	t.Setenv("TLR_TELEMETRY", "0")
	coll := newForgetCollector(t)
	s := newTestState(t, func(p *store.Payload) {
		p.Settings = map[string]any{"telemetry_endpoint": coll.url()}
	})
	writeTelemetryFile(t, s, true)

	s.startTelemetry()
	bodies := coll.waitForForgets(t, 1)
	if bodies[0] != `{"install_id": "`+testInstallID+`"}` {
		t.Errorf("forget body = %s", bodies[0])
	}
	if _, other := coll.snapshot(); other != 0 {
		t.Errorf("non-forget telemetry requests = %d, want 0", other)
	}
	if s.telemetryClient() != nil {
		t.Fatal("telemetry client created while env-disabled")
	}
}

func TestStartTelemetryRetriesPendingForgetAcrossLaunches(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newForgetCollector(t)
	coll.status.Store(500)
	s := newTestState(t, func(p *store.Payload) {
		p.Settings = map[string]any{"telemetry_enabled": false, "telemetry_endpoint": coll.url()}
	})
	writeTelemetryFile(t, s, true)

	// First launch: collector down, pending erasure persisted and queue wiped.
	s.startTelemetry()
	coll.waitForForgets(t, 1)
	st := waitForTelemetryFile(t, s, true)
	if q, _ := st["queue"].([]any); len(q) != 0 {
		t.Errorf("queue not wiped on failed forget: %v", st["queue"])
	}

	// Next launch: collector reachable, pending forget is retried and cleared.
	coll.status.Store(0)
	s.startTelemetry()
	bodies := coll.waitForForgets(t, 2)
	if bodies[1] != `{"install_id": "`+testInstallID+`"}` {
		t.Errorf("retry forget body = %s", bodies[1])
	}
	waitForTelemetryFile(t, s, false)
	s.startTelemetry()
	time.Sleep(100 * time.Millisecond)
	if bodies, _ := coll.snapshot(); len(bodies) != 2 {
		t.Errorf("forget requests = %d, want 2 (no duplicate after ack)", len(bodies))
	}
}

func TestTestBuildNeverSendsForget(t *testing.T) {
	clearTelemetryEnv(t)
	coll := newForgetCollector(t)
	s := newTestState(t, func(p *store.Payload) {
		p.Settings = map[string]any{"telemetry_enabled": false, "telemetry_endpoint": coll.url()}
	})
	s.SetTelemetryDisabledByBuild(true)
	writeTelemetryFile(t, s, true)

	s.startTelemetry()
	s.RefreshTelemetry()
	time.Sleep(100 * time.Millisecond)
	if bodies, other := coll.snapshot(); len(bodies) != 0 || other != 0 {
		t.Errorf("test build sent %d forgets and %d other requests, want 0", len(bodies), other)
	}
	st := waitForTelemetryFile(t, s, nil)
	if q, _ := st["queue"].([]any); len(q) != 1 {
		t.Errorf("test build modified persisted queue: %v", st["queue"])
	}
}
