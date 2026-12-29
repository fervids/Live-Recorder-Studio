package updater

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type silentApplyHarness struct {
	mu       sync.Mutex
	hidden   bool
	active   []string
	installs atomic.Int32
	relaunch chan string
}

func (h *silentApplyHarness) setHidden(v bool) {
	h.mu.Lock()
	h.hidden = v
	h.mu.Unlock()
}

func (h *silentApplyHarness) setActive(names ...string) {
	h.mu.Lock()
	h.active = append([]string(nil), names...)
	h.mu.Unlock()
}

func newSilentApplyManager(t *testing.T, version, latest string, hidden bool, active ...string) (*Manager, *silentApplyHarness) {
	t.Helper()
	h := &silentApplyHarness{hidden: hidden, active: active, relaunch: make(chan string, 8)}
	m := NewManager(version)
	m.autoApplyDelay = 20 * time.Millisecond
	m.SignedEnabled = func() bool { return true }
	m.SignedCheck = func(context.Context) (*SignedUpdate, error) {
		return &SignedUpdate{Version: latest, Notes: "## notes"}, nil
	}
	m.SignedInstall = func(context.Context, func(int64, int64)) error {
		h.installs.Add(1)
		return nil
	}
	m.OnSaveUpdateField = func(string, string) {}
	m.OnActiveRecordings = func() []string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return append([]string(nil), h.active...)
	}
	m.OnWindowHidden = func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.hidden
	}
	m.OnSilentRelaunch = func(v string) { h.relaunch <- v }
	return m, h
}

func markUpdateReady(m *Manager, latest string) {
	m.set(map[string]any{"state": "available", "available": true, "latest": latest, "error": ""})
}

func waitSilentRelaunch(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for silent relaunch")
		return ""
	}
}

func expectNoRelaunch(t *testing.T, ch <-chan string, wait time.Duration) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("unexpected silent relaunch to %q", v)
	case <-time.After(wait):
	}
}

func TestSilentAutoApplyFreshStageHiddenIdle(t *testing.T) {
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	if m.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed before staging")
	}
	markUpdateReady(m, "8.3.0")
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.installs.Load() != 1 {
		t.Fatalf("installs = %d, want 1", h.installs.Load())
	}
	if got := waitSilentRelaunch(t, h.relaunch); got != "8.3.0" {
		t.Fatalf("relaunch version = %q, want 8.3.0", got)
	}
	// Already staged for this version: the fast path must not arm again.
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectNoRelaunch(t, h.relaunch, 100*time.Millisecond)
}

func TestSilentAutoApplyVisibleAtStageThenHidden(t *testing.T) {
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", false)
	markUpdateReady(m, "8.3.0")
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectNoRelaunch(t, h.relaunch, 100*time.Millisecond)
	if m.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed with visible window")
	}
	h.setHidden(true)
	if got := waitSilentRelaunch(t, h.relaunch); got != "8.3.0" {
		t.Fatalf("relaunch version = %q, want 8.3.0", got)
	}
}

func TestSilentAutoApplyWaitsForRecordings(t *testing.T) {
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true, "alice")
	markUpdateReady(m, "8.3.0")
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectNoRelaunch(t, h.relaunch, 120*time.Millisecond)
	if m.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed while recording")
	}
	h.setActive()
	if got := waitSilentRelaunch(t, h.relaunch); got != "8.3.0" {
		t.Fatalf("relaunch version = %q, want 8.3.0", got)
	}
}

func TestSilentAutoApplyShownMidDelayResetsAndResumes(t *testing.T) {
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	m.autoApplyDelay = 120 * time.Millisecond
	markUpdateReady(m, "8.3.0")
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	h.setHidden(false)
	expectNoRelaunch(t, h.relaunch, 220*time.Millisecond)
	if m.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed after window was shown")
	}
	h.setHidden(true)
	if got := waitSilentRelaunch(t, h.relaunch); got != "8.3.0" {
		t.Fatalf("relaunch version = %q, want 8.3.0", got)
	}
}

func TestSilentAutoApplyRespectsAutoCheckSetting(t *testing.T) {
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	m.SetAutoCheckEnabled(false)
	markUpdateReady(m, "8.3.0")
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectNoRelaunch(t, h.relaunch, 100*time.Millisecond)
	if m.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed with automatic checks off")
	}
}

func TestSilentAutoApplyDisableAutoCheckCancelsArmed(t *testing.T) {
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	m.autoApplyDelay = 60 * time.Millisecond
	markUpdateReady(m, "8.3.0")
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.SetAutoCheckEnabled(false)
	expectNoRelaunch(t, h.relaunch, 150*time.Millisecond)
	if m.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed after disabling automatic checks")
	}
}

func TestSilentAutoApplyNilHooksPreventArming(t *testing.T) {
	cases := []struct {
		name           string
		hidden, silent bool
	}{
		{"no hidden hook", false, true},
		{"no relaunch hook", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
			if !c.hidden {
				m.OnWindowHidden = nil
			}
			if !c.silent {
				m.OnSilentRelaunch = nil
			}
			markUpdateReady(m, "8.3.0")
			if err := m.Stage(context.Background()); err != nil {
				t.Fatal(err)
			}
			expectNoRelaunch(t, h.relaunch, 100*time.Millisecond)
			if m.AutoApplyAllowed() {
				t.Fatal("auto-apply allowed without desktop hooks")
			}
		})
	}
}

func TestSilentAutoApplyIgnoresRestoredStage(t *testing.T) {
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	m.RestoreMeta("8.3.0", "## notes", "8.3.0")
	if st := m.Check("8.2.8", true); st["state"] != "ready" {
		t.Fatalf("restored status = %v", st)
	}
	// Stage fast-path for restored metadata must not arm auto-apply either.
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.installs.Load() != 0 {
		t.Fatalf("restored update re-downloaded: installs = %d", h.installs.Load())
	}
	expectNoRelaunch(t, h.relaunch, 120*time.Millisecond)
	if m.AutoApplyAllowed() {
		t.Fatal("restored staged metadata armed auto-apply")
	}
}

func TestSilentAutoApplyCancelStopsArmed(t *testing.T) {
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	m.autoApplyDelay = 60 * time.Millisecond
	markUpdateReady(m, "8.3.0")
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.CancelAutoApply()
	expectNoRelaunch(t, h.relaunch, 150*time.Millisecond)
	if m.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed after cancel")
	}

	// Manual Install cancels an armed loop and keeps the manual path.
	m2, h2 := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	m2.autoApplyDelay = 60 * time.Millisecond
	markUpdateReady(m2, "8.3.0")
	if err := m2.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m2.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectNoRelaunch(t, h2.relaunch, 150*time.Millisecond)
	if m2.AutoApplyAllowed() {
		t.Fatal("manual install left auto-apply armed")
	}
}

func TestSilentAutoApplyManualInstallAndRetry(t *testing.T) {
	// Manual Install/restart never uses the silent auto-apply path.
	m, h := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	markUpdateReady(m, "8.3.0")
	if err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.installs.Load() != 1 {
		t.Fatalf("installs = %d, want 1", h.installs.Load())
	}
	expectNoRelaunch(t, h.relaunch, 100*time.Millisecond)
	if m.AutoApplyAllowed() {
		t.Fatal("manual install armed auto-apply")
	}
	installed := false
	m.OnInstalled = func() { installed = true }
	m.NotifyInstalled()
	if !installed {
		t.Fatal("NotifyInstalled did not reach OnInstalled")
	}

	// After a fresh stage fires, a recording race cancels the quit; retry
	// waits until idle+hidden again.
	m2, h2 := newSilentApplyManager(t, "8.2.8", "8.3.0", true)
	m2.autoApplyDelay = 15 * time.Millisecond
	markUpdateReady(m2, "8.3.0")
	if err := m2.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := waitSilentRelaunch(t, h2.relaunch); got != "8.3.0" {
		t.Fatalf("relaunch version = %q, want 8.3.0", got)
	}
	h2.setActive("alice")
	if m2.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed while recording is active")
	}
	m2.RetryAutoApply()
	expectNoRelaunch(t, h2.relaunch, 120*time.Millisecond)
	h2.setActive()
	if got := waitSilentRelaunch(t, h2.relaunch); got != "8.3.0" {
		t.Fatalf("retry relaunch version = %q, want 8.3.0", got)
	}
	// A visible window pauses the retry and resumes once hidden again.
	h2.setHidden(false)
	if m2.AutoApplyAllowed() {
		t.Fatal("auto-apply allowed with visible window")
	}
	m2.RetryAutoApply()
	expectNoRelaunch(t, h2.relaunch, 100*time.Millisecond)
	h2.setHidden(true)
	if got := waitSilentRelaunch(t, h2.relaunch); got != "8.3.0" {
		t.Fatalf("resumed retry version = %q, want 8.3.0", got)
	}
}
