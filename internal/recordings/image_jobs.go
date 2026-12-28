package recordings

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxImageJobs   = 4
	imageQueueWait = 30 * time.Second
)

// runImageJob deduplicates on-demand ffmpeg image generation per cache path
// and bounds the number of concurrent image ffmpeg processes. Waiters return
// false after the peer finishes so the caller re-reads the cache.
func (l *Library) runImageJob(key string, work func() bool) bool {
	l.imageMu.Lock()
	if l.imageJobs == nil {
		l.imageJobs = map[string]chan struct{}{}
	}
	if ch, busy := l.imageJobs[key]; busy {
		l.imageMu.Unlock()
		select {
		case <-ch:
		case <-time.After(imageQueueWait):
		}
		return false
	}
	ch := make(chan struct{})
	l.imageJobs[key] = ch
	l.imageMu.Unlock()
	defer func() {
		l.imageMu.Lock()
		delete(l.imageJobs, key)
		close(ch)
		l.imageMu.Unlock()
	}()
	if l.imageSem == nil {
		l.imageSem = make(chan struct{}, maxImageJobs)
	}
	select {
	case l.imageSem <- struct{}{}:
		defer func() { <-l.imageSem }()
	case <-time.After(imageQueueWait):
		return false
	}
	return work()
}

// createImageTemp reserves a unique temp file beside target with the same
// extension so ffmpeg picks the right image muxer; callers remove it on error.
func createImageTemp(target string) (string, func(), error) {
	ext := filepath.Ext(target)
	stem := strings.TrimSuffix(filepath.Base(target), ext)
	f, err := os.CreateTemp(filepath.Dir(target), "."+stem+".*"+ext)
	if err != nil {
		return "", nil, err
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Chmod(name, 0o644)
	return name, func() { _ = os.Remove(name) }, nil
}

func (l *Library) recordingStillValid(rec string) bool {
	_, ok := l.SafePath(rec, true)
	return ok
}

func readImageCache(path string, minSize int) ([]byte, bool) {
	st, err := os.Lstat(path)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return nil, false
	}
	body, err := os.ReadFile(path)
	if err != nil || len(body) < minSize {
		return nil, false
	}
	return body, true
}
