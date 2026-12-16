package recordings

import (
	"bytes"
	"context"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
)

// FilmstripSuffix is the cached filmstrip sprite beside a recording.
const FilmstripSuffix = ".filmstrip-v2.jpg"

// LegacyFilmstripSuffix is the pre-fix sprite with stretched frames.
const LegacyFilmstripSuffix = ".filmstrip.jpg"

const (
	FilmstripFrames = 24
	FilmstripW      = 160
	FilmstripH      = 90
	filmstripTimeout = 2 * time.Minute
)

// FilmstripPath returns the cached sprite path for a recording.
func FilmstripPath(recording string) string { return withExt(recording, FilmstripSuffix) }

// FilmstripJPEG serves a cached filmstrip sprite, generating it on a miss with
// one ffmpeg invocation. Input-side seeks sample the recording at evenly spaced
// timestamps; there is no browser seeking and no all-intra proxy to wait for.
func (l *Library) FilmstripJPEG(path string) ([]byte, bool) {
	rec, ok := l.SafePath(path, true)
	if !ok || !strings.EqualFold(filepath.Ext(rec), ".mp4") {
		return nil, false
	}
	cache := FilmstripPath(rec)
	if st, err := os.Lstat(cache); err == nil && !st.Mode().IsDir() && st.Mode()&os.ModeSymlink == 0 {
		if recStat, err := os.Stat(rec); err == nil && st.ModTime().Before(recStat.ModTime()) {
			// stale: regenerate below
		} else if body, err := os.ReadFile(cache); err == nil && len(body) > 1024 {
			return body, true
		}
	}

	dur := l.Metadata(rec).Duration
	if dur <= 0 {
		return nil, false
	}
	ffmpeg := ffconv.ResolveFFmpeg(l.ffmpegConfig())
	args := buildFilmstripArgs(ffmpeg, rec, dur)
	ctx, cancel := context.WithTimeout(context.Background(), filmstripTimeout)
	defer cancel()
	cmd := osexec.CommandContext(ctx, ffmpeg, args...)
	cmd.Stdout = nil
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.SysProcAttr = noWindowAttrs()
	if err := cmd.Run(); err != nil {
		return nil, false
	}
	tmp := withExt(rec, ".filmstrip.tmp.jpg")
	body, err := os.ReadFile(tmp)
	if err != nil || len(body) < 1024 {
		_ = os.Remove(tmp)
		return nil, false
	}
	if err := os.Rename(tmp, cache); err != nil {
		_ = os.Remove(tmp)
		return nil, false
	}
	if l.IsPendingDelete(rec) {
		_ = os.Remove(cache)
		return nil, false
	}
	return body, true
}

func buildFilmstripArgs(ffmpeg, rec string, dur float64) []string {
	args := []string{"-y", "-loglevel", "error", "-nostdin"}
	for i := 0; i < FilmstripFrames; i++ {
		t := dur * float64(i) / float64(FilmstripFrames)
		args = append(args, "-ss", fmt.Sprintf("%.3f", t), "-i", rec)
	}
	filters := make([]string, 0, FilmstripFrames+1)
	inputs := ""
	for i := 0; i < FilmstripFrames; i++ {
		filters = append(filters, fmt.Sprintf("[%d:v:0]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1[v%d]", i, FilmstripW, FilmstripH, FilmstripW, FilmstripH, i))
		inputs += fmt.Sprintf("[v%d]", i)
	}
	filters = append(filters, fmt.Sprintf("%shstack=inputs=%d,format=yuvj420p[out]", inputs, FilmstripFrames))
	tmp := withExt(rec, ".filmstrip.tmp.jpg")
	args = append(args,
		"-filter_complex", strings.Join(filters, ";"),
		"-map", "[out]", "-frames:v", "1", "-q:v", "5", tmp,
	)
	return args
}
