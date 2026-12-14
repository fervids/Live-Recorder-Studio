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
// (server.py:1374): serve the cached <stem>.jpg beside the recording when
// present; otherwise extract one frame (-ss 1 before -i, scale=320:-2,
// -q:v 4, 120s timeout) and cache it to that same .jpg. Python generates
// thumbnails only at conversion time and the route 404s without a cached
// file; generating on demand here is a superset that only fires when the
// cache is absent. Symlink recording/thumbnail files are rejected like
// _safe_sidecar (server.py:390,396), and pending-delete files are hidden.
func (l *Library) ThumbnailJPEG(path string) ([]byte, bool) {
	rec, ok := l.SafePath(path, true)
	if !ok || !strings.EqualFold(filepath.Ext(rec), ".mp4") {
		return nil, false
	}
	thumb := withExt(rec, ".jpg")
	if st, err := os.Lstat(thumb); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return nil, false
		}
		if st.Mode().IsRegular() {
			if body, err := os.ReadFile(thumb); err == nil && len(body) > 0 {
				return body, true
			}
			// Unreadable/empty cache: fall through and regenerate.
		}
	}

	ffmpeg := ffconv.ResolveFFmpeg(l.ffmpegConfig())
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	// Exact argv from state.py:3572-3576 (raw ffmpeg in Python; resolved here).
	cmd := osexec.CommandContext(ctx, ffmpeg,
		"-y", "-loglevel", "error", "-ss", "1", "-i", rec,
		"-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "4", thumb)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = noWindowAttrs()
	if err := cmd.Run(); err != nil {
		return nil, false
	}
	if l.IsPendingDelete(rec) {
		return nil, false
	}
	body, err := os.ReadFile(thumb)
	if err != nil || len(body) == 0 {
		return nil, false
	}
	return body, true
}
