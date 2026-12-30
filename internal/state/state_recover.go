package state

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
)

// recoverInterruptedRecordings converts raw captures left behind when an
// earlier run ended (crash, power cut, quit) before it could. Files changed
// after started belong to this run and are left alone.
func (s *State) recoverInterruptedRecordings(started time.Time) {
	defer func() {
		if r := recover(); r != nil {
			s.Log("warn", fmt.Sprintf("Could not finish interrupted recordings: %v", r))
		}
	}()
	settings := s.SettingsSnapshot()
	ffmpeg := settingOr(settingStr(settings, "ffmpeg_path", ""), "ffmpeg")
	if !ffconv.FFmpegAvailable(ffconv.ResolveFFmpeg(ffmpeg)) {
		return
	}
	type capture struct {
		path  string
		ended time.Time
	}
	var found []capture
	_ = filepath.WalkDir(outputFolderFrom(settings), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), "_flv.mp4") {
			return nil
		}
		info, err := d.Info()
		if err == nil && info.Mode().IsRegular() && info.ModTime().Before(started) &&
			recordings.IsRawCapture(p) && !s.recordingsLib.IsPendingDelete(p) {
			found = append(found, capture{p, info.ModTime()})
		}
		return nil
	})
	for _, c := range found {
		select {
		case <-s.shutdownCh:
			return
		default:
		}
		// The MP4 is this capture's unfinished conversion. Windows refuses to
		// remove it while the previous run's ffmpeg is still writing it.
		if err := os.Remove(ffconv.Renamed(c.path, ".mp4")); err != nil && !os.IsNotExist(err) {
			continue
		}
		name := filepath.Base(c.path)
		s.Log("info", fmt.Sprintf("Finishing interrupted recording %s…", name))
		final, ok := ffconv.Convert(ffconv.ConvertOptions{
			Output:     c.path,
			Bitrate:    settingStr(settings, "bitrate", ""),
			Encoder:    settingOr(settingStr(settings, "encoder", ""), "auto"),
			FFmpegPath: ffmpeg,
			EmitLog:    func(m string) { s.Log("info", m) },
			EmitError:  func(m string) { s.Log("error", m) },
		})
		if !ok {
			continue
		}
		side := recordings.Sidecar{
			Username:   filepath.Base(filepath.Dir(final)),
			RecordedAt: float64(c.ended.Unix()),
			Duration:   s.recordingsLib.Metadata(final).Duration,
			File:       filepath.Base(final),
		}
		if st, err := os.Stat(final); err == nil {
			side.Bytes = st.Size()
		}
		if err := recordings.WriteSidecar(final, side); err != nil {
			s.Log("warn", fmt.Sprintf("Could not save recording metadata: %s", err.Error()))
		}
		s.Log("success", fmt.Sprintf("Recovered %s.", filepath.Base(final)))
		s.Broadcast("recordings", map[string]any{})
	}
}
