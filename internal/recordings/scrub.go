package recordings

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
)

// Scrub-proxy encoding constants (state.py:744-749). The ffmpeg argv itself
// lives in build_scrub_proxy (state.py:3764-3777); there is no scrub-proxy
// generation in video_editor.py.
const (
	scrubTempSuffix          = ".scrub.tmp.mp4"
	ScrubProxyPortraitWidth  = 540
	ScrubProxyLandscapeWidth = 960
	ScrubProxyCRF            = 27
	// A keyframe every 10 frames and no B-frames seeks as fast as all-intra
	// at about a fifth of the size.
	ScrubProxyGOP     = 10
	ScrubProxyPreset  = "veryfast"
	ScrubProxyTimeout = 4 * time.Hour // SCRUB_PROXY_TIMEOUT_S (state.py:749)
)

// ScrubProxyPath returns the cached scrub proxy of a recording
// (state.py:714): <stem>.scrub-v4.mp4 in CompanionDir.
func ScrubProxyPath(recording string) string {
	return CompanionPath(recording, ScrubProxySuffix)
}

// ScrubProxySource returns the recording a scrub proxy belongs to
// (state.py:719), or false when the name does not fit the suffix.
func ScrubProxySource(proxy string) (string, bool) {
	base := filepath.Base(proxy)
	if !strings.HasSuffix(base, ScrubProxySuffix) {
		return "", false
	}
	return filepath.Join(filepath.Dir(filepath.Dir(proxy)), strings.TrimSuffix(base, ScrubProxySuffix)+".mp4"), true
}

// ScrubProxyReady ports scrub_proxy_ready (state.py:726): a non-empty proxy
// (>1024 bytes) at least as new as the recording. Python callers additionally
// reject a symlinked proxy before serving (server.py:1310, 1401); this helper
// deliberately mirrors the state.py predicate only.
func (l *Library) ScrubProxyReady(recording string) bool {
	return scrubProxyReady(recording, ScrubProxyPath(recording))
}

func scrubProxyReady(recording, proxy string) bool {
	proxyStat, err := os.Stat(proxy)
	if err != nil {
		return false
	}
	recordingStat, err := os.Stat(recording)
	if err != nil {
		return false
	}
	return proxyStat.Size() > 1024 && !proxyStat.ModTime().Before(recordingStat.ModTime())
}

// EnsureScrubProxy ports build_scrub_proxy (state.py:3741): generate the
// small fast-seeking proxy in CompanionDir when not already ready,
// via a .scrub.tmp.mp4 temp file atomically renamed into place. It is a
// no-op (nil) when the proxy is already ready (state.py:3758), unlinks a
// symlinked proxy first (state.py:3753), and discards the fresh proxy if
// the recording was pending-delete or vanished mid-encode (state.py:3790).
// Older proxies beyond maxScrubProxies are then removed.
func (l *Library) EnsureScrubProxy(ctx context.Context, recording string) error {
	path, ok := l.SafePath(recording, true)
	if !ok {
		return fmt.Errorf("recordings: unsafe or missing recording %q", recording)
	}
	if !strings.EqualFold(filepath.Ext(path), ".mp4") {
		return fmt.Errorf("recordings: not an mp4 recording %q", recording)
	}
	proxy := ScrubProxyPath(path)
	if st, err := os.Lstat(proxy); err == nil && st.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(proxy); err != nil {
			return fmt.Errorf("recordings: removing symlinked scrub proxy: %w", err)
		}
	}
	if scrubProxyReady(path, proxy) {
		return nil
	}

	if err := EnsureCompanionDir(path); err != nil {
		return fmt.Errorf("recordings: creating companion folder: %w", err)
	}
	tmp := CompanionPath(path, scrubTempSuffix) // state.py:3761
	ffmpeg := ffconv.ResolveFFmpeg(l.ffmpegConfig())
	// Based on state.py:3764-3777, with smaller output and timestamp preservation.
	//
	// The player seeks this proxy and the full-quality recording to the same
	// time value and swaps between them (proxy while stepping/dragging, the
	// recording once interaction settles). Without -copyts, ffmpeg rebases the
	// video-only proxy (it drops the audio track, and with it the recording's
	// earlier timeline origin), so the same time selects a different frame in
	// the proxy than in the recording and the picture jumps when they swap.
	// -enc_time_base demux keeps the encoder on the input stream's time base so
	// millisecond-rounded/VFR frame timestamps survive the re-encode unchanged.
	scale := fmt.Sprintf("scale=w='if(gt(iw,ih),min(%d,iw),min(%d,iw))':h=-2:flags=lanczos",
		ScrubProxyLandscapeWidth, ScrubProxyPortraitWidth)
	args := []string{
		"-y", "-loglevel", "error", "-nostdin",
		"-copyts",
		"-i", path,
		"-map", "0:v:0", "-an", "-sn", "-dn",
		"-vf", scale,
		"-c:v", "libx264", "-preset", ScrubProxyPreset,
		"-crf", fmt.Sprint(ScrubProxyCRF),
		"-g", fmt.Sprint(ScrubProxyGOP), "-keyint_min", fmt.Sprint(ScrubProxyGOP), "-sc_threshold", "0", "-bf", "0",
		"-pix_fmt", "yuv420p", "-fps_mode", "passthrough",
		"-enc_time_base", "demux",
		"-threads", "2", "-movflags", "+faststart", tmp,
	}
	gctx, cancel := context.WithTimeout(ctx, ScrubProxyTimeout)
	defer cancel()
	cmd := exec.CommandContext(gctx, ffmpeg, args...)
	cmd.Stdout = nil
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.SysProcAttr = noWindowAttrs()
	runErr := cmd.Run()
	tmpStat, statErr := os.Stat(tmp)
	if runErr != nil || statErr != nil || tmpStat.Size() < 1024 {
		// state.py:3786-3788 (stderr tail capped at 400 chars, state.py:3787)
		_ = os.Remove(tmp)
		detail := tailRunes(stderr.String(), 400)
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return fmt.Errorf("recordings: scrub proxy for %s failed: %s", filepath.Base(path), detail)
	}
	if err := os.Rename(tmp, proxy); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("recordings: publishing scrub proxy: %w", err)
	}
	// state.py:3790-3797: deleted mid-build — don't leave the cache behind.
	if l.IsPendingDelete(path) {
		_ = os.Remove(proxy)
		return errors.New("recordings: recording deleted while scrub proxy was building")
	}
	if _, err := os.Stat(path); err != nil {
		_ = os.Remove(proxy)
		return errors.New("recordings: recording vanished while scrub proxy was building")
	}
	l.pruneScrubProxies()
	return nil
}

func tailRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
