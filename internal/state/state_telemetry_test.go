package state

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

// Telemetry is opt-in: the default is off, and installs that predate the
// opt-in default (stored settings without the migration marker, including
// the old seeded-on value) are reset to off exactly once on load.

func TestTelemetryDefaultOff(t *testing.T) {
	s := newTestState(t, nil)
	if got := s.SettingBool("telemetry_enabled", true); got {
		t.Errorf("fresh install telemetry_enabled = true, want false (opt-in)")
	}
	if got := s.SettingsSnapshot()["telemetry_optin_migrated"]; got != true {
		t.Errorf("telemetry_optin_migrated = %v, want true after load", got)
	}
}

func TestTelemetryOptinMigrationResetsLegacyDefault(t *testing.T) {
	s := newTestState(t, func(p *store.Payload) {
		p.Settings = map[string]any{"telemetry_enabled": true}
	})
	if got := s.SettingBool("telemetry_enabled", true); got {
		t.Errorf("legacy stored telemetry_enabled leaked through migration, want reset to false")
	}
	if got := s.SettingsSnapshot()["telemetry_optin_migrated"]; got != true {
		t.Errorf("telemetry_optin_migrated = %v, want true after migration", got)
	}
}

func TestTelemetryOptinMigrationKeepsExplicitChoice(t *testing.T) {
	s := newTestState(t, func(p *store.Payload) {
		p.Settings = map[string]any{
			"telemetry_enabled":        true,
			"telemetry_optin_migrated": true,
		}
	})
	if got := s.SettingBool("telemetry_enabled", false); !got {
		t.Errorf("post-migration telemetry_enabled = false, want preserved true")
	}
}

func TestStartTelemetrySkippedWhenDisabled(t *testing.T) {
	s := newTestState(t, nil)
	s.startTelemetry()
	if s.telemetryClient() != nil {
		t.Fatal("telemetry client created while telemetry is disabled")
	}
	if _, err := os.Stat(filepath.Join(s.dataDir, "telemetry_state.json")); !os.IsNotExist(err) {
		t.Errorf("telemetry_state.json exists (stat err = %v), want none created while disabled", err)
	}
}
