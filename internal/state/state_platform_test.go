package state

import (
	"testing"

	_ "github.com/fervids/Live-Recorder-Studio/internal/platforms/tiktok"
	_ "github.com/fervids/Live-Recorder-Studio/internal/platforms/x"
)

func TestXAccountInsertAndPlatformList(t *testing.T) {
	s := newTestState(t, nil)
	acc := s.AddAccount("https://x.com/i/broadcasts/2OdNAVkpXVVQjq")
	if acc == nil {
		t.Fatal("AddAccount returned nil")
	}
	if acc["platform"] != "x" {
		t.Errorf("platform = %v, want x", acc["platform"])
	}
	if acc["username"] != "x_2OdNAVkpXVVQjq" {
		t.Errorf("username = %v", acc["username"])
	}

	list := s.PlatformList()
	found := false
	for _, p := range list {
		if p["id"] == "x" {
			found = true
			if p["account_count"] != 1 {
				t.Errorf("x account_count = %v", p["account_count"])
			}
			caps, _ := p["capabilities"].(map[string]any)
			if caps["cookies"] != false {
				t.Errorf("x cookies capability = %v", caps["cookies"])
			}
		}
	}
	if !found {
		t.Error("x missing from PlatformList")
	}

	if !s.SetDefaultPlatform("x") {
		t.Error("SetDefaultPlatform(x) failed")
	}
	if got := s.SettingString("default_platform"); got != "x" {
		t.Errorf("default_platform = %q", got)
	}
	if s.SetDefaultPlatform("nope") {
		t.Error("unknown platform accepted")
	}
}
