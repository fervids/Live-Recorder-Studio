package state

import (
	"os"
	"path/filepath"
	"testing"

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
