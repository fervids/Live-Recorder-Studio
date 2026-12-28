package recordings

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunImageJobSingleFlightAndConcurrencyBound(t *testing.T) {
	lib := New(nil, "")
	lib.imageSem = make(chan struct{}, 1)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	go lib.runImageJob("thumb.jpg", func() bool {
		calls.Add(1)
		close(started)
		<-release
		return true
	})
	<-started

	var wg sync.WaitGroup
	queued := make(chan struct{}, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			queued <- struct{}{}
			lib.runImageJob("thumb.jpg", func() bool { calls.Add(1); return true })
		}()
	}
	for i := 0; i < 8; i++ {
		<-queued
	}
	time.Sleep(50 * time.Millisecond) // let waiters attach to the in-flight job
	close(release)
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent calls work = %d, want 1 (single-flight)", got)
	}

	// A second distinct cache path must wait for the semaphore slot.
	acquired := make(chan struct{})
	unblock := make(chan struct{})
	go lib.runImageJob("other.jpg", func() bool {
		close(acquired)
		<-unblock
		return true
	})
	<-acquired
	secondStarted := make(chan struct{})
	go lib.runImageJob("third.jpg", func() bool { close(secondStarted); return true })
	select {
	case <-secondStarted:
		t.Fatal("second ffmpeg job started while the semaphore was full")
	case <-time.After(50 * time.Millisecond):
	}
	close(unblock)
	select {
	case <-secondStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("second ffmpeg job did not start after the slot was released")
	}
}

func TestCreateImageTempUniqueAndCleanedUp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "rec.filmstrip-v2.jpg")
	a, cleanA, err := createImageTemp(target)
	if err != nil {
		t.Fatal(err)
	}
	b, cleanB, err := createImageTemp(target)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanA()
	defer cleanB()
	if a == b {
		t.Fatalf("temp names collided: %q", a)
	}
	if !strings.HasSuffix(a, ".jpg") || !strings.HasSuffix(b, ".jpg") {
		t.Fatalf("temp names lost .jpg suffix: %q, %q", a, b)
	}
	cleanA()
	if _, err := os.Lstat(a); err == nil {
		t.Fatalf("temp %q was not removed", a)
	}
}
