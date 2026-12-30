package recordings

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
)

// Metadata mirrors the dict returned by AppState.recording_metadata
// (state.py:3479): ffprobe duration/fps/frames/size for frame-accurate
// scrubbing, with duration 0 / fps 30 defaults on any failure.
type Metadata struct {
	Duration float64 `json:"duration"`
	FPS      float64 `json:"fps"`
	Frames   int     `json:"frames"`
	Width    int     `json:"width"`
	Height   int     `json:"height"`
	// StartTime is the first video frame's timestamp. Recordings captured from
	// FLV can start a frame or two into the container (audio first), so the UI
	// subtracts it to number frames from the first picture.
	StartTime float64 `json:"start_time"`
}

// Metadata ports recording_metadata (state.py:3479-3533): no ffprobe spawn
// for pending-delete files (state.py:3488), unresolvable probe keeps the
// defaults (state.py:3493), 30s timeout (state.py:3506).
func (l *Library) Metadata(path string) Metadata {
	result := Metadata{Duration: 0, FPS: 30, Frames: 0, Width: 0, Height: 0}
	if l.IsPendingDelete(path) {
		return result
	}
	probe := ffconv.ResolveFFprobe(l.ffmpegConfig())
	if !probeResolvable(probe) {
		return result
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Exact argv from state.py:3496-3503.
	cmd := exec.CommandContext(ctx, probe,
		"-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height,r_frame_rate,avg_frame_rate,nb_frames,duration,start_time",
		"-show_entries", "format=duration",
		"-of", "json", path)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil // DEVNULL (state.py:3505)
	cmd.SysProcAttr = noWindowAttrs()
	// Python ignores the exit code and parses whatever stdout holds
	// (subprocess.run without check, state.py:3496); a launch failure
	// simply yields no JSON and keeps the defaults.
	_ = cmd.Run()
	parseProbeJSON(&result, stdout.Bytes())
	return result
}

// probeResolvable mirrors resolve_ffprobe returning "" for unresolvable
// binaries (state.py:3492-3494): explicit paths must exist, bare names must
// be on PATH.
func probeResolvable(probe string) bool {
	if strings.TrimSpace(probe) == "" {
		return false
	}
	if strings.ContainsAny(probe, `/\`) || filepath.IsAbs(probe) {
		st, err := os.Stat(probe)
		return err == nil && !st.IsDir()
	}
	_, err := exec.LookPath(probe)
	return err == nil
}

type probeOutput struct {
	Streams []struct {
		Width        json.RawMessage `json:"width"`
		Height       json.RawMessage `json:"height"`
		RFrameRate   string          `json:"r_frame_rate"`
		AvgFrameRate string          `json:"avg_frame_rate"`
		NbFrames     json.RawMessage `json:"nb_frames"`
		Duration     json.RawMessage `json:"duration"`
		StartTime    json.RawMessage `json:"start_time"`
	} `json:"streams"`
	Format struct {
		Duration json.RawMessage `json:"duration"`
	} `json:"format"`
}

func parseProbeJSON(result *Metadata, data []byte) {
	var probe probeOutput
	if err := json.Unmarshal(data, &probe); err != nil || len(probe.Streams) == 0 {
		return
	}
	stream := probe.Streams[0]
	// Python int(stream.get(...) or 0) (state.py:3511-3513); tolerant here:
	// an "N/A" nb_frames zeros just that field instead of aborting the rest.
	if v, ok := rawInt(stream.Width); ok {
		result.Width = v
	}
	if v, ok := rawInt(stream.Height); ok {
		result.Height = v
	}
	if v, ok := rawInt(stream.NbFrames); ok {
		result.Frames = v
	}
	if v, ok := rawFloat(stream.StartTime); ok && v > 0 {
		result.StartTime = v
	}
	rate := stream.AvgFrameRate
	if rate == "" {
		rate = stream.RFrameRate
	}
	if num, den, found := strings.Cut(rate, "/"); found {
		n, nErr := strconv.ParseFloat(strings.TrimSpace(num), 64)
		d, dErr := strconv.ParseFloat(strings.TrimSpace(den), 64)
		if nErr == nil && dErr == nil && d != 0 {
			if fps := n / d; fps > 0 {
				result.FPS = round4(fps) // state.py:3514-3520
			}
		}
	}
	duration := 0.0
	if v, ok := rawFloat(stream.Duration); ok {
		duration = v
	}
	if duration == 0 {
		if v, ok := rawFloat(probe.Format.Duration); ok {
			duration = v
		}
	}
	result.Duration = duration
	// frames fallback (state.py:3529-3530)
	if result.Frames == 0 && duration != 0 && result.FPS != 0 {
		result.Frames = int(duration * result.FPS)
	}
}

func round4(f float64) float64 {
	return float64(int64(f*10000+0.5)) / 10000
}

func rawFloat(raw json.RawMessage) (float64, bool) {
	s := strings.TrimSpace(string(raw))
	if len(s) >= 2 && s[0] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, false
		}
		s = str
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f, err == nil
}

func rawInt(raw json.RawMessage) (int, bool) {
	f, ok := rawFloat(raw)
	if !ok {
		return 0, false
	}
	return int(f), true
}

// --- sidecar JSON -----------------------------------------------------------

// Sidecar mirrors the metadata dict written by create_recording_sidecar
// (state.py:3552-3568). List() surfaces the raw file verbatim; this typed
// form is for readers/writers (e.g. delete validation via SidecarPaths).
type Sidecar struct {
	Username   string  `json:"username"`
	Title      string  `json:"title"`
	Nickname   string  `json:"nickname"`
	RoomID     string  `json:"room_id"`
	Viewers    float64 `json:"viewers"`
	Likes      float64 `json:"likes"`
	RecordedAt float64 `json:"recorded_at"` // state.py:3559 stats.started_at
	Duration   float64 `json:"duration"`
	Bytes      int64   `json:"bytes"`
	File       string  `json:"file"`
}

// ReadSidecar reads the .json sidecar of recording; any failure yields
// the zero Sidecar (Python _read_sidecar returns {} — state.py:3536).
func ReadSidecar(recording string) Sidecar {
	var s Sidecar
	data, err := os.ReadFile(ExistingCompanion(recording, ".json"))
	if err != nil {
		return s
	}
	_ = json.Unmarshal(data, &s) // partial fields survive, like Python's dict
	return s
}

// WriteSidecar atomically writes the .json sidecar into CompanionDir
// (_atomic_write_json, state.py:548: temp file + replace, never truncate).
func WriteSidecar(recording string, s Sidecar) error {
	target := CompanionPath(recording, ".json")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // ensure_ascii=False spirit (state.py:554)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return err
	}
	dir := filepath.Dir(target)
	if err := EnsureCompanionDir(recording); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(target)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed away
	if _, err := tmp.Write(bytes.TrimRight(buf.Bytes(), "\n")); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, target)
}

// readSidecarRaw returns the sidecar file bytes verbatim when they are valid
// JSON, else {} — the value recordings() embeds under "metadata"
// (state.py:3901 via _read_sidecar, state.py:3536).
func readSidecarRaw(sidecarPath string) json.RawMessage {
	data, err := os.ReadFile(sidecarPath)
	if err != nil || !json.Valid(data) {
		return json.RawMessage("{}")
	}
	out := make(json.RawMessage, len(data))
	copy(out, data)
	return out
}

// SidecarPaths mirrors recording_sidecar_paths (state.py:592): files removed
// together with a deleted recording. .json/.jpg are included only when
// validated (sidecar nil, or sidecar.File == the recording's base name —
// state.py:603-609); scrub proxies always go (state.py:610-613), and so does
// everything in CompanionDir, which only the app writes to.
func SidecarPaths(recording string, sidecar *Sidecar) []string {
	validated := sidecar == nil || sidecar.File == filepath.Base(recording)
	var out []string
	if validated {
		out = append(out, withExt(recording, ".json"), withExt(recording, ".jpg"))
	}
	for _, suffix := range []string{ScrubProxySuffix, LegacyScrubProxyV3Suffix, LegacyScrubProxyV2Suffix, LegacyScrubProxySuffix, FilmstripSuffix, LegacyFilmstripV2Suffix, LegacyFilmstripSuffix, ".filmstrip.tmp.jpg", scrubTempSuffix} {
		out = append(out, withExt(recording, suffix))
	}
	for _, suffix := range []string{".json", ".jpg", ScrubProxySuffix, LegacyScrubProxyV3Suffix, FilmstripSuffix, scrubTempSuffix} {
		out = append(out, CompanionPath(recording, suffix))
	}
	return out
}
