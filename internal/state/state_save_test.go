package state

import (
	"sync"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

// Two concurrent saves must persist snapshots in save-call order; an older
// snapshot must never overwrite a newer one after disk I/O.
func TestSaveSerializesSnapshots(t *testing.T) {
	s := newTestState(t, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var persisted []string
	s.persist = func(p store.Payload) error {
		val := strValue(p.Settings["k"])
		if val == "old" {
			once.Do(func() { close(started) })
			<-release
		}
		mu.Lock()
		persisted = append(persisted, val)
		mu.Unlock()
		return nil
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.SetUpdateMeta("k", "old")
	}()
	<-started
	go func() {
		defer wg.Done()
		s.SetUpdateMeta("k", "new")
	}()
	// Let the second save reach the saveMu gate before releasing the first.
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(persisted) != 2 || persisted[0] != "old" || persisted[1] != "new" {
		t.Fatalf("persisted order = %v, want [old new]", persisted)
	}
}

func TestSaveSkipsPersistWhenLoadFailed(t *testing.T) {
	s := newTestState(t, nil)
	calls := 0
	s.persist = func(store.Payload) error {
		calls++
		return nil
	}
	s.loadFailed = true
	s.Save()
	if calls != 0 {
		t.Fatalf("persist called %d times with loadFailed", calls)
	}
	logs := s.Logs()
	if len(logs) == 0 || logs[len(logs)-1].Message != "Changes could not be saved to disk; check storage." {
		t.Fatalf("expected persist-failure log, got %v", logs)
	}
}
