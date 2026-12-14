package state

// Phase 5 ports from tests/test_quickadd.py (state-level cases via the
// fetchOverride seam), tests/test_fix_batch_r3.py (cookie list-entry ops)
// and tests/test_concurrency_regressions.py (concurrent settings).

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
)

func TestPhase5QuickAddFreshSuccessAndExistingNoDuplicate(t *testing.T) {
	s := newTestState(t, nil)
	s.fetchOverride = func(username, _, _ string) liveinfo.Info {
		return liveinfo.Info{IsLive: true, Username: username, RoomID: "999", Viewers: 42}
	}
	result, added, errStr := s.QuickAddAndResolve("newcreator", nil)
	if errStr != "" || !added {
		t.Fatalf("quick-add = added=%v err=%q, want added with no error", added, errStr)
	}
	if result["room_id"] != "999" || result["live"] != true || result["viewers"] != int64(42) {
		t.Errorf("result = %v, want the fresh-from-check account (room 999, live, 42 viewers)", result)
	}
	again, added2, errStr2 := s.QuickAddAndResolve("@NewCreator", nil)
	if errStr2 != "" || added2 {
		t.Errorf("second quick-add = added=%v err=%q, want existing account resolved", added2, errStr2)
	}
	if again["room_id"] != "999" {
		t.Errorf("second result room = %v, want 999", again["room_id"])
	}
	if s.AccountCount() != 1 {
		t.Errorf("account count = %d, want 1 (no duplicate)", s.AccountCount())
	}
}

func TestPhase5QuickAddFailureIsSanitised(t *testing.T) {
	s := newTestState(t, nil)
	s.fetchOverride = func(string, string, string) liveinfo.Info {
		return liveinfo.Info{IsUnknown: true, Error: "raw secret boom https://cdn/signed?token=TOPSECRET"}
	}
	result, _, errStr := s.QuickAddAndResolve("unlucky", nil)
	if errStr != quickAddErrorMsg {
		t.Fatalf("err = %q, want the short sanitised %q", errStr, quickAddErrorMsg)
	}
	if result == nil || result["error"] != quickAddErrorMsg {
		t.Fatalf("result error = %v, want sanitised message", result)
	}
	blob, _ := result["error"].(string)
	if strings.Contains(blob, "boom") || strings.Contains(blob, "TOPSECRET") || strings.Contains(blob, "signed") {
		t.Errorf("sanitised error leaked raw detail: %q", blob)
	}
}

func TestPhase5QuickAddCancelledBeforeStart(t *testing.T) {
	s := newTestState(t, nil)
	cancelled := make(chan struct{})
	close(cancelled)
	acc, added, errStr := s.QuickAddAndResolve("nobody", cancelled)
	if acc != nil || added || errStr != "" {
		t.Errorf("cancelled quick-add = %v %v %q, want nil/false/empty", acc, added, errStr)
	}
	if s.AccountCount() != 0 {
		t.Errorf("account count = %d, want 0 (cancelled before insert)", s.AccountCount())
	}
}

func TestPhase5QuickAddConcurrentSameNameSharesCheck(t *testing.T) {
	s := newTestState(t, nil)
	var fetchCalls atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	s.fetchOverride = func(username, _, _ string) liveinfo.Info {
		fetchCalls.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return liveinfo.Info{IsLive: true, Username: username, RoomID: "999", Viewers: 7}
	}
	type outcome struct {
		acc   map[string]any
		added bool
		err   string
	}
	results := make(chan outcome, 2)
	go func() {
		acc, added, errStr := s.QuickAddAndResolve("newcreator", nil)
		results <- outcome{acc, added, errStr}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first quick-add never reached the fetch")
	}
	go func() {
		acc, added, errStr := s.QuickAddAndResolve("newcreator", nil)
		results <- outcome{acc, added, errStr}
	}()
	time.Sleep(200 * time.Millisecond)
	close(release)
	addedCount := 0
	for i := 0; i < 2; i++ {
		select {
		case o := <-results:
			if o.err != "" || o.acc == nil {
				t.Errorf("concurrent quick-add = %v err=%q, want success", o.acc, o.err)
			}
			if o.added {
				addedCount++
			}
		case <-time.After(15 * time.Second):
			t.Fatal("concurrent quick-add deadlocked")
		}
	}
	if got := fetchCalls.Load(); got != 1 {
		t.Errorf("fetch calls = %d, want 1 (concurrent adds share one completed check)", got)
	}
	if addedCount != 1 {
		t.Errorf("added=true count = %d, want exactly 1 creator", addedCount)
	}
	if s.AccountCount() != 1 {
		t.Errorf("account count = %d, want 1", s.AccountCount())
	}
}

func TestPhase5CookieListEntryOperations(t *testing.T) {
	s := newTestState(t, nil)
	seed := []any{
		map[string]any{"name": "A", "cookies": map[string]any{"sessionid": "a"}},
		map[string]any{"name": "B", "cookies": map[string]any{"sessionid": "b", "ttwid": "t"}},
	}
	raw, _ := json.Marshal(seed)
	if err := os.WriteFile(s.cookiesPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	readList := func() []any {
		data, err := os.ReadFile(s.cookiesPath)
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatalf("cookies file not JSON: %v (%s)", err, data)
		}
		lst, _ := v.([]any)
		return lst
	}

	profiles, errMsg, found := s.UpdateCookieProfile(0, map[string]any{"name": "A2"})
	if errMsg != "" || !found || len(profiles) != 2 {
		t.Fatalf("rename A = %v err=%q found=%v", profiles, errMsg, found)
	}
	lst := readList()
	if len(lst) != 2 {
		t.Fatalf("list after rename = %v, want 2 entries preserved", lst)
	}
	first, _ := lst[0].(map[string]any)
	if first["name"] != "A2" {
		t.Errorf("entry0 name = %v, want A2", first["name"])
	}
	if c, _ := first["cookies"].(map[string]any); c["sessionid"] != "a" {
		t.Errorf("entry0 cookies = %v, want preserved sessionid=a", first["cookies"])
	}
	second, _ := lst[1].(map[string]any)
	if second["name"] != "B" {
		t.Errorf("entry1 = %v, want sibling B untouched", second)
	}

	s.AddAccount("alice")
	s.AssignCookieProfileToAll(1)
	if _, ok := s.DeleteCookieProfile(0); !ok {
		t.Fatal("delete A failed")
	}
	lst = readList()
	if len(lst) != 1 {
		t.Fatalf("list after delete = %v, want only B", lst)
	}
	if pub := s.PublicAccount("alice"); pub["cookie_profile"] != int64(0) {
		t.Errorf("account profile after delete = %v, want shifted 1->0", pub["cookie_profile"])
	}

	if _, ok := s.DeleteCookieProfile(0); !ok {
		t.Fatal("delete last entry failed")
	}
	data, err := os.ReadFile(s.cookiesPath)
	if err != nil {
		t.Fatalf("cookies file gone after last delete (want empty sentinel): %v", err)
	}
	var sentinel map[string]any
	if err := json.Unmarshal(data, &sentinel); err != nil {
		t.Fatalf("sentinel not JSON object: %v (%s)", err, data)
	}
	if c, _ := sentinel["cookies"].(map[string]any); len(c) != 0 {
		t.Errorf("sentinel cookies = %v, want empty", sentinel["cookies"])
	}
	if got := s.CookieProfilesPublic(); len(got) != 0 {
		t.Errorf("public profiles after sentinel = %v, want none", got)
	}

	// A profile added afterwards is last in the public list.
	profiles2, ok := s.AddCookieProfile("C", map[string]any{"sessionid": "c"})
	if !ok || len(profiles2) != 1 || profiles2[0]["name"] != "C" {
		t.Errorf("add after sentinel = %v ok=%v, want just the new last profile C", profiles2, ok)
	}
}

func TestPhase5ConcurrentSettingsKeepBoth(t *testing.T) {
	s := newTestState(t, nil)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := "phase5_test_key_" + string(rune('a'+i))
			s.ApplySettings(map[string]any{key: i})
		}(i)
	}
	wg.Wait()
	snap := s.SettingsSnapshot()
	for i := 0; i < 16; i++ {
		key := "phase5_test_key_" + string(rune('a'+i))
		if _, ok := snap[key]; !ok {
			t.Errorf("setting %q lost under concurrent updates", key)
		}
	}
}
