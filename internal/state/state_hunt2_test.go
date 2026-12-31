package state

import (
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

func TestEditingCookieProfileKeepsItsPosition(t *testing.T) {
	s := newTestState(t, nil)
	for _, n := range []string{"A", "B", "C"} {
		if _, ok := s.AddCookieProfile(n, map[string]any{"sessionid": n}); !ok {
			t.Fatal("add failed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	profiles, msg, found := s.UpdateCookieProfile(0, map[string]any{"cookies": map[string]any{"sessionid": "A2"}})
	if msg != "" || !found {
		t.Fatalf("update: %q %v", msg, found)
	}
	for i, want := range []string{"A", "B", "C"} {
		if profiles[i]["name"] != want {
			t.Errorf("profile %d = %v, want %s", i, profiles[i]["name"], want)
		}
	}
}

func TestRenamedCreatorStaysReachable(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("oldname")
	s.mu.Lock()
	s.stats["oldname"]["sessions"] = int64(7)
	s.mu.Unlock()
	s.SetFetchOverrideForTest(func(_, _, _ string) liveinfo.Info {
		return liveinfo.Info{Username: "newname", RoomID: "123"}
	})
	if _, err := s.CheckAccount("oldname", false); err != nil {
		t.Fatal(err)
	}
	if s.PublicAccount("newname") == nil {
		t.Error("renamed creator cannot be found by the name the UI shows")
	}
	s.mu.Lock()
	p := s.payloadLocked()
	s.mu.Unlock()
	if p.Stats["newname"]["sessions"] != int64(7) {
		t.Errorf("stats not saved under the new name: %v", p.Stats)
	}
	if len(p.Order) != 1 || p.Order[0] != "newname" {
		t.Errorf("order = %v", p.Order)
	}
}

func TestRenameNeverReplacesAnotherCreator(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("oldname")
	s.AddAccount("newname")
	s.SetFetchOverrideForTest(func(_, _, _ string) liveinfo.Info {
		return liveinfo.Info{Username: "newname", RoomID: "123"}
	})
	if _, err := s.CheckAccount("oldname", false); err != nil {
		t.Fatal(err)
	}
	if acc := s.PublicAccount("oldname"); s.AccountCount() != 2 || acc == nil || acc["username"] != "oldname" {
		t.Errorf("accounts = %v", s.AccountsPublic(false))
	}
}

func TestConvertingDoesNotBlockTheNextRecording(t *testing.T) {
	root := t.TempDir()
	s := newTestState(t, func(p *store.Payload) {
		p.Settings = map[string]any{"output_dir": root, "max_concurrent": float64(1)}
	})
	s.AddAccount("alice")
	api := &heldFakeAPI{stopAllFakeAPI{release: make(chan struct{})}}
	old := recorder.NewJob(&recorder.Job{Username: "alice", OutputDir: root,
		NewAPI: func(string) recorder.API { return api }})
	old.Start()
	t.Cleanup(func() { api.releaseOnce.Do(func() { close(api.release) }); old.RequestStop(); <-old.Done() })
	time.Sleep(200 * time.Millisecond)
	old.SetStatusMessage("converting", "Converting to MP4…")
	s.mu.Lock()
	s.jobs["alice"] = old
	s.runningJobs[old] = struct{}{}
	s.mu.Unlock()

	if ref, _ := s.Account("alice"); ref.Recording {
		t.Error("scheduler still sees a converting job as recording")
	}
	fresh := newStopAllFakeAPI()
	s.recorderAPIOverride = func() recorder.API { return fresh }
	s.StartRecording("alice", false)
	s.mu.Lock()
	next := s.jobs["alice"]
	s.mu.Unlock()
	if next == old {
		t.Fatal("no new recording while the previous one converts")
	}
	next.RequestStop()
	<-next.Done()

	// The older job still reports its result once it is done converting.
	s.onJobEvent("alice", "finished", map[string]any{"stats": recorder.Stats{
		Username: "alice", Status: "done", Elapsed: 60}}, old)
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := safeNonnegativeFloat(s.stats["alice"]["seconds"]); got < 60 {
		t.Errorf("recorded seconds = %v, want the converted recording counted", got)
	}
}

// "Notify when an account goes live" has to work without "Check all accounts".
func TestGoLiveAlertFollowsItsOwnSetting(t *testing.T) {
	for _, on := range []bool{true, false} {
		s := newTestState(t, nil)
		s.ApplySettings(map[string]any{"notify_on_live": on, "notify_all_live": false})
		s.AddAccount("creator")
		events := s.Subscribe()
		s.SetFetchOverrideForTest(func(_, _, _ string) liveinfo.Info {
			return liveinfo.Info{Username: "creator", RoomID: "123", IsLive: true}
		})
		for range 2 { // the second check finds the same live
			if _, err := s.CheckAccount("creator", false); err != nil {
				t.Fatal(err)
			}
		}
		alerts := 0
		for len(events) > 0 {
			if (<-events)["type"] == "live_notification" {
				alerts++
			}
		}
		if want := map[bool]int{true: 1, false: 0}[on]; alerts != want {
			t.Errorf("notify_on_live=%v: %d alerts, want %d", on, alerts, want)
		}
	}
}
