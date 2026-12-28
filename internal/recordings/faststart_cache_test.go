package recordings

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

type fakeFileInfo struct {
	os.FileInfo
	size  int64
	mtime time.Time
}

func (f fakeFileInfo) Size() int64        { return f.size }
func (f fakeFileInfo) ModTime() time.Time { return f.mtime }

func TestFaststartCacheReusedAndUpdated(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	// moov before mdat -> faststart, no ffmpeg needed.
	writeFile(t, rec, "\x00\x00\x00\x08moov\x00\x00\x00\x08mdat")
	st, err := os.Stat(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !lib.faststart(rec, st) {
		t.Fatal("faststart = false for moov-first file")
	}
	if e, ok := lib.fsCache[foldPath(rec)]; !ok || !e.value {
		t.Fatalf("cache not populated: %+v %v", e, ok)
	}

	// Replace the file with non-faststart content and force a distinct mtime
	// so the cache key cannot collide with the first write on coarse clocks.
	writeFile(t, rec, "\x00\x00\x00\x08mdat\x00\x00\x00\x08moov")
	newMod := st.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(rec, newMod, newMod); err != nil {
		t.Fatal(err)
	}
	newSt, err := os.Stat(rec)
	if err != nil {
		t.Fatal(err)
	}

	// Same size+modtime as before: cache is reused without reopening the file.
	staleStat := fakeFileInfo{size: st.Size(), mtime: st.ModTime()}
	if !lib.faststart(rec, staleStat) {
		t.Fatal("cache was not reused for unchanged size+mtime")
	}
	// New size+mtime: rescans and updates the cached result.
	if lib.faststart(rec, newSt) {
		t.Fatal("cache did not update after file changed to mdat-first")
	}
	if e := lib.fsCache[foldPath(rec)]; e.value || e.size != newSt.Size() {
		t.Fatalf("cache not updated: %+v", e)
	}
}
