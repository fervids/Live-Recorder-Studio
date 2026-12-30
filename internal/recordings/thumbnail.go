package recordings

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
)

// ThumbnailJPEG mirrors the thumbnail half of create_recording_sidecar
// (state.py:3570-3581) plus the serving rule of /api/recordings/thumb
// (server.py:1374): serve the cached <stem>.jpg from CompanionDir when
// present; otherwise extract one frame (-ss 1 before -i, scale=320:-2,
// -q:v 4, 120s timeout) and cache it to that same .jpg. Python generates
// thumbnails only at conversion time and the route 404s without a cached
// file; generating on demand here is a superset that only fires when the
// cache is absent. Symlink recording/thumbnail files are rejected like
// _safe_sidecar (server.py:390,396), and pending-delete files are hidden.
// Cache misses are single-flighted per thumbnail path and bounded.
func (l *Library) ThumbnailJPEG(path string) ([]byte, bool) {
	rec, ok := l.SafePath(path, true)
	if !ok || !strings.EqualFold(filepath.Ext(rec), ".mp4") {
		return nil, false
	}
	thumb := ExistingCompanion(rec, ".jpg")
	if body, ok := readImageCache(thumb, 1); ok {
		return body, true
	}
	if !l.runImageJob(thumb, func() bool { return l.generateThumbnail(rec, thumb) }) {
		return readImageCache(thumb, 1)
	}
	return readImageCache(thumb, 1)
}

func (l *Library) generateThumbnail(rec, thumb string) bool {
	if EnsureCompanionDir(rec) != nil {
		return false
	}
	tmp, cleanup, err := createImageTemp(thumb)
	if err != nil {
		return false
	}
	defer cleanup()

	ffmpeg := ffconv.ResolveFFmpeg(l.ffmpegConfig())
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	// Exact argv from state.py:3572-3576 (raw ffmpeg in Python; resolved here).
	cmd := osexec.CommandContext(ctx, ffmpeg,
		"-y", "-loglevel", "error", "-ss", "1", "-i", rec,
		"-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "4", tmp)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = noWindowAttrs()
	if err := cmd.Run(); err != nil {
		return false
	}
	// Deleted or pending while ffmpeg ran: never leave an orphan cache behind.
	if !l.recordingStillValid(rec) {
		return false
	}
	if _, ok := readImageCache(tmp, 1); !ok {
		return false
	}
	if err := os.Rename(tmp, thumb); err != nil {
		return false
	}
	if !l.recordingStillValid(rec) {
		_ = os.Remove(thumb)
		return false
	}
	return true
}
