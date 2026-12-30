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

// FilmstripSuffix is the cached filmstrip sprite of a recording.
const FilmstripSuffix = ".filmstrip-v3.jpg"

// LegacyFilmstripV2Suffix is the previous padded 16:9 sprite.
const LegacyFilmstripV2Suffix = ".filmstrip-v2.jpg"

// LegacyFilmstripSuffix is the pre-fix sprite with stretched frames.
const LegacyFilmstripSuffix = ".filmstrip.jpg"

const (
	FilmstripFrames  = 12
	FilmstripW       = 320
	FilmstripH       = 180
	filmstripTimeout = 2 * time.Minute
	// Long recordings sample the nearest keyframe instead of decoding up to
	// each seek point; sample spacing at this length far exceeds a keyframe.
	filmstripFastSeekMinDuration = 120.0
)

// FilmstripPath returns the cached sprite path for a recording.
func FilmstripPath(recording string) string { return CompanionPath(recording, FilmstripSuffix) }

// FilmstripJPEG serves a cached filmstrip sprite, generating it on a miss with
// one ffmpeg invocation. Input-side seeks sample the recording at evenly spaced
// timestamps; cells keep the recording's aspect ratio so the UI can crop each
// tile without letterbox gaps. Generation is single-flighted per sprite path
// and bounded.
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

// filmstripCellSize picks cell dimensions with the recording's aspect ratio,
// capped at FilmstripW pixels on the long side and kept even for yuv420p.
func filmstripCellSize(width, height int) (int, int) {
	if width <= 0 || height <= 0 {
		return FilmstripW, FilmstripH
	}
	even := func(v float64) int {
		n := int(v + 0.5)
		if n < 2 {
			n = 2
		}
		if n%2 != 0 {
			n++
		}
		return n
	}
	if width >= height {
		return FilmstripW, even(float64(FilmstripW) * float64(height) / float64(width))
	}
	return even(float64(FilmstripW) * float64(width) / float64(height)), FilmstripW
}

func (l *Library) generateFilmstrip(rec, cache string) bool {
	meta := l.Metadata(rec)
	dur := meta.Duration
	if dur <= 0 {
		return false
	}
	cellW, cellH := filmstripCellSize(meta.Width, meta.Height)
	if EnsureCompanionDir(rec) != nil {
		return false
	}
	tmp, cleanup, err := createImageTemp(cache)
	if err != nil {
		return false
	}
	defer cleanup()

	ffmpeg := ffconv.ResolveFFmpeg(l.ffmpegConfig())
	args := buildFilmstripArgs(ffmpeg, rec, dur, cellW, cellH, tmp)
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
	_ = os.Remove(withExt(rec, LegacyFilmstripV2Suffix))
	_ = os.Remove(withExt(rec, LegacyFilmstripSuffix))
	return true
}

func buildFilmstripArgs(ffmpeg, rec string, dur float64, cellW, cellH int, tmp string) []string {
	args := []string{"-y", "-loglevel", "error", "-nostdin"}
	fastSeek := dur >= filmstripFastSeekMinDuration
	for i := 0; i < FilmstripFrames; i++ {
		t := dur * (float64(i) + 0.5) / float64(FilmstripFrames)
		if fastSeek {
			args = append(args, "-skip_frame", "nokey", "-noaccurate_seek")
		}
		args = append(args, "-ss", fmt.Sprintf("%.3f", t), "-i", rec)
	}
	filters := make([]string, 0, FilmstripFrames+1)
	inputs := ""
	for i := 0; i < FilmstripFrames; i++ {
		filters = append(filters, fmt.Sprintf("[%d:v:0]scale=%d:%d,setsar=1,setpts=PTS-STARTPTS[v%d]", i, cellW, cellH, i))
		inputs += fmt.Sprintf("[v%d]", i)
	}
	filters = append(filters, fmt.Sprintf("%shstack=inputs=%d,format=yuvj420p[out]", inputs, FilmstripFrames))
	args = append(args,
		"-filter_complex", strings.Join(filters, ";"),
		"-map", "[out]", "-frames:v", "1", "-q:v", "5", tmp,
	)
	return args
}
