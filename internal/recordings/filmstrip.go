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
	FilmstripFrames  = 24
	FilmstripW       = 160
	FilmstripH       = 90
	filmstripTimeout = 2 * time.Minute
)

// FilmstripPath returns the cached sprite path for a recording.
func FilmstripPath(recording string) string { return withExt(recording, FilmstripSuffix) }

// FilmstripJPEG serves a cached filmstrip sprite, generating it on a miss with
// one ffmpeg invocation. Input-side seeks sample the recording at evenly spaced
// timestamps; there is no browser seeking and no all-intra proxy to wait for.
// Generation is single-flighted per sprite path and bounded.
func (l *Library) FilmstripJPEG(path string) ([]byte, bool) {
	rec, ok := l.SafePath(path, true)
	if !ok || !strings.EqualFold(filepath.Ext(rec), ".mp4") {
		return nil, false
	}
	cache := FilmstripPath(rec)
	if body, ok := l.filmstripCache(rec, cache); ok {
		return body, true
	}
	if !l.runImageJob(cache, func() bool { return l.generateFilmstrip(rec, cache) }) {
		return l.filmstripCache(rec, cache)
	}
	return l.filmstripCache(rec, cache)
}

func (l *Library) filmstripCache(rec, cache string) ([]byte, bool) {
	st, err := os.Lstat(cache)
	if err != nil || st.Mode().IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	if recStat, err := os.Stat(rec); err == nil && st.ModTime().Before(recStat.ModTime()) {
		return nil, false // stale: regenerate below
	}
	return readImageCache(cache, 1025)
}

func (l *Library) generateFilmstrip(rec, cache string) bool {
	dur := l.Metadata(rec).Duration
	if dur <= 0 {
		return false
	}
	tmp, cleanup, err := createImageTemp(cache)
	if err != nil {
		return false
	}
	defer cleanup()

	ffmpeg := ffconv.ResolveFFmpeg(l.ffmpegConfig())
	args := buildFilmstripArgs(ffmpeg, rec, dur, tmp)
	ctx, cancel := context.WithTimeout(context.Background(), filmstripTimeout)
	defer cancel()
	cmd := osexec.CommandContext(ctx, ffmpeg, args...)
	cmd.Stdout = nil
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.SysProcAttr = noWindowAttrs()
	if err := cmd.Run(); err != nil {
		return false
	}
	if !l.recordingStillValid(rec) {
		return false
	}
	if _, ok := readImageCache(tmp, 1025); !ok {
		return false
	}
	if err := os.Rename(tmp, cache); err != nil {
		return false
	}
	if !l.recordingStillValid(rec) {
		_ = os.Remove(cache)
		return false
	}
	return true
}

func buildFilmstripArgs(ffmpeg, rec string, dur float64, tmp string) []string {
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
	args = append(args,
		"-filter_complex", strings.Join(filters, ";"),
		"-map", "[out]", "-frames:v", "1", "-q:v", "5", tmp,
	)
	return args
}
