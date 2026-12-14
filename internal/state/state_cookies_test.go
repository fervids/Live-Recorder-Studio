package state

import (
	"testing"
)

func TestCookieProfileCRUD(t *testing.T) {
	s := newTestState(t, nil)
	// Empty cookies rejected.
	if _, ok := s.AddCookieProfile("x", nil); ok {
		t.Fatal("empty add accepted")
	}
	profiles, ok := s.AddCookieProfile("My Login", map[string]any{"sessionid": "abc", "ttwid": "t1"})
	if !ok || len(profiles) != 1 {
		t.Fatalf("add = %v ok=%v", profiles, ok)
	}
	if profiles[0]["name"] != "My Login" || profiles[0]["has_session"] != true || profiles[0]["key_count"] != float64(2) && profiles[0]["key_count"] != 2 {
		t.Errorf("profile public = %v", profiles[0])
	}
	// Secrets reveal (guarded caller).
	sec, ok := s.CookieProfileSecrets(0)
	if !ok || sec["name"] != "My Login" || sec["device_id"] == nil {
		t.Fatalf("secrets = %v ok=%v", sec, ok)
	}
	cookies, _ := sec["cookies"].(map[string]any)
	if cookies["sessionid"] != "abc" {
		t.Errorf("secret cookies = %v", cookies)
	}
	// Update name.
	profiles, errMsg, found := s.UpdateCookieProfile(0, map[string]any{"name": "Renamed"})
	if errMsg != "" || !found || profiles[0]["name"] != "Renamed" {
		t.Fatalf("update = %v err=%q found=%v", profiles, errMsg, found)
	}
	// Empty cookies update → 400-class message.
	_, errMsg, found = s.UpdateCookieProfile(0, map[string]any{"cookies": map[string]any{}})
	if errMsg != "cookies must be a non-empty object" || !found {
		t.Errorf("empty cookies update err=%q found=%v", errMsg, found)
	}
	// Update missing index → not found.
	if _, _, found := s.UpdateCookieProfile(99, map[string]any{"name": "x"}); found {
		t.Error("update missing index found=true")
	}
	// Assign-to-all + delete shifts assignments to 0.
	s.AddAccount("alice")
	if n := s.AssignCookieProfileToAll(0); n != 1 {
		t.Errorf("assigned = %d", n)
	}
	profiles, ok = s.DeleteCookieProfile(0)
	if !ok || len(profiles) != 0 {
		t.Fatalf("delete = %v ok=%v", profiles, ok)
	}
	pub := s.PublicAccount("alice")
	if pub["cookie_profile"] != int64(0) {
		t.Errorf("account profile after delete = %v", pub["cookie_profile"])
	}
}
