package videoedit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
)

// ProbeResult mirrors probe_video's result dict (video_editor.py:245)
// merged with recording_metadata's keys where they overlap (state.py:3479):
// Frames comes from nb_frames when present, else int(duration*fps) exactly
// like recording_metadata's fallback (state.py:3529).
type ProbeResult struct {
	Duration float64 `json:"duration"`
	FPS      float64 `json:"fps"`
	Frames   int     `json:"frames"`
	Width    int     `json:"width"`
	Height   int     `json:"height"`
	HasAudio bool    `json:"has_audio"`
	Codec    string  `json:"codec"`
}

// ffprobePath mirrors probe_video resolving ffmpeg first, then
// _ffprobe_path (video_editor.py:230-242, 261) via ffconv.
func ffprobePath(ffmpegPath string) string {
	return ffconv.ResolveFFprobe(ffconv.ResolveFFmpeg(ffmpegPath))
}

// Probe runs ffprobe exactly as probe_video does (video_editor.py:262-276)
// and parses its JSON with the same rules. Python never raises — failures
// yield the zero defaults — so the Go error is a strict addition: partial
// results are still returned alongside a non-nil error when ffprobe
// cannot be launched, exits non-zero, or produces non-JSON output
// (ffprobe prints an empty JSON object even for missing files, hence the
// exit-code check). Callers that prefer Python semantics simply ignore
// the error and keep the defaults, as trimToPath does for duration.
func Probe(path, ffmpegPath string) (ProbeResult, error) {
	result := ProbeResult{}
	probe := ffprobePath(ffmpegPath)
	ctx, cancel := context.WithTimeout(context.Background(), ProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, probe,
		"-v", "error",
		"-show_entries", "stream=codec_name,codec_type,width,height,r_frame_rate,avg_frame_rate,duration",
		"-show_entries", "format=duration",
		"-of", "json", path)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil // DEVNULL (video_editor.py:273)
	cmd.SysProcAttr = noWindowAttrs()
	runErr := cmd.Run()
	if stdout.Len() == 0 {
		if runErr != nil {
			return result, fmt.Errorf("videoedit: ffprobe failed: %w", runErr)
		}
		return result, fmt.Errorf("videoedit: ffprobe produced no output")
	}
	var data probeJSON
	if err := json.Unmarshal(stdout.Bytes(), &data); err != nil {
		return result, fmt.Errorf("videoedit: parsing ffprobe output: %w", err)
	}
	parseProbeJSON(&result, &data)
	if runErr != nil {
		return result, fmt.Errorf("videoedit: ffprobe failed: %w", runErr)
	}
	return result, nil
}

type probeJSON struct {
	Streams []struct {
		CodecName    json.RawMessage `json:"codec_name"`
		CodecType    json.RawMessage `json:"codec_type"`
		Width        json.RawMessage `json:"width"`
		Height       json.RawMessage `json:"height"`
		RFrameRate   json.RawMessage `json:"r_frame_rate"`
		AvgFrameRate json.RawMessage `json:"avg_frame_rate"`
		NbFrames     json.RawMessage `json:"nb_frames"`
		Duration     json.RawMessage `json:"duration"`
	} `json:"streams"`
	Format *struct {
		Duration json.RawMessage `json:"duration"`
	} `json:"format"`
}

func parseProbeJSON(result *ProbeResult, data *probeJSON) {
	for _, s := range data.Streams {
		if rawString(s.CodecType) == "audio" {
			result.HasAudio = true
		}
	}
	videoIdx := -1
	for i, s := range data.Streams {
		if rawString(s.CodecType) == "video" {
			videoIdx = i
			break
		}
	}
	var duration float64
	haveDuration := false
	if videoIdx >= 0 {
		v := data.Streams[videoIdx]
		result.Codec = rawString(v.CodecName)
		if n, ok := rawInt(v.Width); ok {
			result.Width = n
		}
		if n, ok := rawInt(v.Height); ok {
			result.Height = n
		}
		if n, ok := rawInt(v.NbFrames); ok {
			result.Frames = n
		}
		// avg_frame_rate first, then r_frame_rate (video_editor.py:299).
		for _, raw := range []json.RawMessage{v.AvgFrameRate, v.RFrameRate} {
			fps, ok := parseFrameRate(rawString(raw))
			if !ok {
				continue
			}
			if isFinite(fps) && fps > 0 {
				result.FPS = round4(fps)
				break
			}
		}
		if d, ok := rawFloat(v.Duration); ok {
			duration = d
			haveDuration = true
		}
	}
	if !haveDuration && data.Format != nil {
		if d, ok := rawFloat(data.Format.Duration); ok {
			duration = d
		}
	}
	if isFinite(duration) {
		result.Duration = duration
	}
	// recording_metadata frames fallback (state.py:3529-3530).
	if result.Frames == 0 && result.Duration != 0 && result.FPS != 0 {
		result.Frames = int(result.Duration * result.FPS)
	}
}

func parseFrameRate(rate string) (float64, bool) {
	rate = strings.TrimSpace(rate)
	if rate == "" {
		return 0, false
	}
	if num, den, found := strings.Cut(rate, "/"); found {
		n, nErr := strconv.ParseFloat(strings.TrimSpace(num), 64)
		d, dErr := strconv.ParseFloat(strings.TrimSpace(den), 64)
		if nErr != nil || dErr != nil {
			return 0, false
		}
		if d == 0 {
			return 0, true // fps 0: caller continues, like Python
		}
		return n / d, true
	}
	f, err := strconv.ParseFloat(rate, 64)
	return f, err == nil
}

func round4(f float64) float64 { return math.Round(f*10000) / 10000 }

// rawString returns the string form of a JSON value: unquoted text for a
// JSON string, the literal text otherwise (numbers from ffprobe).
func rawString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if len(s) >= 2 && s[0] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err == nil {
			return str
		}
	}
	return s
}

func rawFloat(raw json.RawMessage) (float64, bool) {
	s := rawString(raw)
	if s == "" || s == "null" || s == "N/A" {
		return 0, false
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
