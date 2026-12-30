package videoedit

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
)

func mustFFmpeg(t *testing.T) string {
	t.Helper()
	ffmpeg, err := osexec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available on PATH")
	}
	if _, err := osexec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available on PATH")
	}
	return ffmpeg
}

// makeVideo generates a real 2s 320x240@30 MP4 with AAC tone (lavfi).
func makeVideo(t *testing.T, ffmpeg, path string, faststart bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:s=320x240:r=30",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
		"-t", "2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac",
	}
	if faststart {
		args = append(args, "-movflags", "+faststart")
	}
	args = append(args, path)
	cmd := osexec.Command(ffmpeg, args...)
	cmd.SysProcAttr = noWindowAttrs()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generating test mp4: %v\n%s", err, out)
	}
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Fatalf("test mp4 missing/empty: %v", err)
	}
}

func writeBytes(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestValidateTrimArgs(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.mp4")
	writeBytes(t, src, "x")
	missing := filepath.Join(dir, "missing.mp4")

	cases := []struct {
		name    string
		src     string
		start   float64
		end     float64
		mode    string
		wantErr string // substring; "" means valid
	}{
		{"ok precise", src, 0, 1, "precise", ""},
		{"ok fast caps+spaces", src, 0.5, 2, " FAST ", ""},
		{"missing source", missing, 0, 1, "precise", "Source file does not exist"},
		{"directory source", dir, 0, 1, "precise", "Source file does not exist"},
		{"end before start", src, 2, 1, "precise", "End time must be greater than start time"},
		{"end equals start", src, 1, 1, "fast", "End time must be greater than start time"},
		{"negative start", src, -1, 2, "precise", "Start time must be zero or greater"},
		{"nan start", src, math.NaN(), 2, "precise", "start must be a finite number"},
		{"inf end", src, 0, math.Inf(1), "precise", "end must be a finite number"},
		{"bad mode", src, 0, 1, "ultra", "Mode must be 'fast' or 'precise'"},
		{"empty mode", src, 0, 1, "", "Mode must be 'fast' or 'precise'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateTrimArgs(tc.src, tc.start, tc.end, tc.mode)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateTrimArgs = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateTrimArgs err = %v, want containing %q", err, tc.wantErr)
			}
			var te *TrimError
			if !errors.As(err, &te) {
				t.Fatalf("err %T is not a *TrimError", err)
			}
		})
	}
}

func TestBuildTrimArgsPrecise(t *testing.T) {
	got := BuildTrimArgs("ffmpeg", "in.mp4", "out.mp4", 1.5, 3.5, "precise")
	want := []string{
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-ss", "1.5", "-i", "in.mp4", "-t", "2.0",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "20",
		"-c:a", "aac", "-b:a", "192k",
		"-movflags", "+faststart", "-progress", "pipe:1", "-nostats", "out.mp4",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("precise argv:\n got %q\nwant %q", got, want)
	}
}

func TestBuildTrimArgsFast(t *testing.T) {
	got := BuildTrimArgs("ffmpeg", "in.mp4", "out.mp4", 0, 4, "fast")
	want := []string{
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-ss", "0.0", "-i", "in.mp4", "-t", "4.0",
		"-c", "copy", "-avoid_negative_ts", "make_zero",
		"-movflags", "+faststart", "-progress", "pipe:1", "-nostats", "out.mp4",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fast argv:\n got %q\nwant %q", got, want)
	}
}

func TestBuildOptimizeRepairArgs(t *testing.T) {
	gotOpt := buildOptimizeArgs("ffmpeg", "in.mp4", "in.faststart.tmp.mp4")
	wantOpt := []string{"ffmpeg", "-y", "-loglevel", "error", "-i", "in.mp4", "-c", "copy", "-movflags", "+faststart", "in.faststart.tmp.mp4"}
	if !reflect.DeepEqual(gotOpt, wantOpt) {
		t.Fatalf("optimize argv = %q, want %q", gotOpt, wantOpt)
	}
	gotRep := buildRepairArgs("ffmpeg", "in.mp4", "in.repair.tmp.mp4", "libx264")
	wantRep := []string{
		"ffmpeg", "-y", "-loglevel", "error", "-i", "in.mp4",
		"-vf", "setpts=N/FRAME_RATE/TB", "-af", "asetpts=N/SR/TB",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23",
		"-c:a", "aac", "-movflags", "+faststart", "in.repair.tmp.mp4",
	}
	if !reflect.DeepEqual(gotRep, wantRep) {
		t.Fatalf("repair argv:\n got %q\nwant %q", gotRep, wantRep)
	}
}

func TestParseProgress(t *testing.T) {
	cases := []struct {
		line string
		dur  float64
		want float64
		ok   bool
	}{
		{"out_time_ms=1000000", 4, 25, true},
		{"out_time=00:00:02.00", 4, 50, true},
		{"out_time_ms=8000000", 4, 200, true},  // 8s/4s; _Progress clamps to 100
		{"out_time_ms=12000000", 4, 300, true}, // clamping is the tracker's job
		{"out_time_ms=2000000", 4, 50, true},
		{"out_time_ms=abc", 4, 0, false},
		{"out_time=1:bad:2", 4, 0, false},
		{"out_time=N/A", 4, 0, false},
		{"other=1000000", 4, 0, false},
		{"unrelated=42", 4, 0, false},
		{"out_time_ms=-5", 4, 0, false},
		{"frame=1", 4, 0, false},
		{"", 4, 0, false},
		{"no-equals-sign", 4, 0, false},
		{"out_time_ms=1000000", 0, 0, false},
		{"out_time_ms=1000000", -1, 0, false},
		{"OUT_TIME_MS=1000000", 4, 25, true}, // key is lowercased
		{"out_time=01:30", 120, 75, true},    // MM:SS clock
	}
	for _, tc := range cases {
		got, ok := ParseProgress(tc.line, tc.dur)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("ParseProgress(%q,%v) = %v,%v want %v,%v", tc.line, tc.dur, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseClock(t *testing.T) {
	cases := []struct {
		raw  string
		want float64
		ok   bool
	}{
		{"00:00:02.00", 2, true},
		{"01:30", 90, true},
		{"45", 45, true},
		{"1:2:3:4", 0, false},
		{"a:b", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := ParseClock(tc.raw)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("ParseClock(%q) = %v,%v want %v,%v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFormatTimestamp(t *testing.T) {
	cases := map[float64]string{
		0:    "0.0",
		1.5:  "1.5",
		2:    "2.0",
		3.5:  "3.5",
		0.5:  "0.5",
		-1.5: "-1.5",
		100:  "100.0",
		0.25: "0.25",
	}
	for in, want := range cases {
		if got := formatTimestamp(in); got != want {
			t.Errorf("formatTimestamp(%v) = %q, want %q", in, got, want)
		}
	}
	if got := formatTimestamp(math.Copysign(0, -1)); got != "0" {
		t.Errorf("formatTimestamp(-0) = %q, want \"0\" (Python _fmt quirk)", got)
	}
}

func TestProgressTrackerMonotonicAndCallbackSafe(t *testing.T) {
	var seen []float64
	tr := &progressTracker{cb: func(v float64) {
		seen = append(seen, v)
		if len(seen) == 1 {
			panic("UI listener disappeared") // must be swallowed like Python
		}
	}}
	for _, v := range []float64{25, 10, 50, 150, 100, math.NaN()} {
		tr.update(v)
	}
	if !reflect.DeepEqual(seen, []float64{25, 50, 100}) {
		t.Fatalf("seen = %v, want [25 50 100]", seen)
	}
}

func TestParseProbeJSON(t *testing.T) {
	payload := `{"streams":[
		{"codec_name":"h264","codec_type":"video","width":640,"height":360,
		 "r_frame_rate":"30/1","avg_frame_rate":"30000/1001","duration":"6.0"},
		{"codec_name":"aac","codec_type":"audio"}],
		"format":{"duration":"6.0"}}`
	var data probeJSON
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		t.Fatal(err)
	}
	var res ProbeResult
	parseProbeJSON(&res, &data)
	if res.Duration != 6.0 || res.FPS != 29.97 || res.Width != 640 || res.Height != 360 || !res.HasAudio || res.Codec != "h264" {
		t.Fatalf("parsed = %+v, want {6 29.97 ? 640 360 true h264}", res)
	}
	if res.Frames != 179 { // int(6.0 * 29.97), truncation like Python int()
		t.Fatalf("frames fallback = %d, want 179", res.Frames)
	}
}

func TestProbeMissingFileDefaults(t *testing.T) {
	res, err := Probe(filepath.Join(t.TempDir(), "nope.mp4"), "ffmpeg")
	if err == nil {
		t.Fatal("Probe(missing) err = nil, want non-nil (documented Go deviation)")
	}
	if res != (ProbeResult{}) {
		t.Fatalf("Probe(missing) = %+v, want zero defaults", res)
	}
}

type progressCollector struct {
	mu   sync.Mutex
	vals []float64
}

func (c *progressCollector) add(v float64) {
	c.mu.Lock()
	c.vals = append(c.vals, v)
	c.mu.Unlock()
}

func (c *progressCollector) snapshot() []float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]float64{}, c.vals...)
}

func TestTrimPreciseIntegration(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "source.mp4")
	makeVideo(t, ffmpeg, src, true)

	prog := &progressCollector{}
	out, err := Trim(context.Background(), ffmpeg, src, 0.5, 1.5, "precise", prog.add)
	if err != nil {
		t.Fatalf("Trim precise: %v", err)
	}
	want := filepath.Join(dir, "source_trim.mp4")
	if out != want {
		t.Fatalf("Trim out = %q, want %q", out, want)
	}
	if st, err := os.Stat(out); err != nil || st.Size() == 0 {
		t.Fatalf("trimmed output missing/empty: %v", err)
	}
	probed, err := Probe(out, ffmpeg)
	if err != nil {
		t.Fatalf("Probe(trimmed): %v", err)
	}
	if probed.Duration < 0.7 || probed.Duration > 1.3 {
		t.Fatalf("trimmed duration = %v, want ~1.0 (±0.3)", probed.Duration)
	}
	// Sidecar + thumbnail finalize artifacts.
	raw, err := os.ReadFile(filepath.Join(dir, recordings.CompanionDir, "source_trim.json"))
	if err != nil {
		t.Fatalf("sidecar missing: %v", err)
	}
	var side map[string]any
	if err := json.Unmarshal(raw, &side); err != nil {
		t.Fatalf("sidecar not JSON: %v", err)
	}
	if side["file"] != "source_trim.mp4" || side["trim_mode"] != "precise" ||
		side["trim_start"] != 0.5 || side["trim_end"] != 1.5 {
		t.Fatalf("sidecar = %v", side)
	}
	if _, err := os.Stat(filepath.Join(dir, recordings.CompanionDir, "source_trim.jpg")); err != nil {
		t.Fatalf("thumbnail missing: %v", err)
	}
	// Progress: monotonic, bounded, ends at 100.
	vals := prog.snapshot()
	if len(vals) == 0 || vals[len(vals)-1] != 100 {
		t.Fatalf("progress = %v, want non-empty ending at 100", vals)
	}
	for i, v := range vals {
		if v < 0 || v > 100 || (i > 0 && v < vals[i-1]) {
			t.Fatalf("progress not monotonic/bounded: %v", vals)
		}
	}
}

func TestTrimFastAndCollisionIntegration(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "source.mp4")
	makeVideo(t, ffmpeg, src, true)
	// Pre-claim the default name (and its sidecar name stays free).
	writeBytes(t, filepath.Join(dir, "source_trim.mp4"), "keep-me")

	out, err := Trim(context.Background(), ffmpeg, src, 0, 1, "fast", nil)
	if err != nil {
		t.Fatalf("Trim fast: %v", err)
	}
	if filepath.Base(out) != "source_trim-2.mp4" {
		t.Fatalf("collision out = %q, want source_trim-2.mp4", filepath.Base(out))
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "source_trim.mp4")); string(body) != "keep-me" {
		t.Fatal("pre-existing source_trim.mp4 was overwritten")
	}
	probed, err := Probe(out, ffmpeg)
	if err != nil {
		t.Fatalf("Probe(fast trim): %v", err)
	}
	if probed.Duration <= 0 || probed.Duration > 2.5 {
		t.Fatalf("fast trim duration = %v, want (0, 2.5]", probed.Duration)
	}
}

func TestTrimInvalidCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.mp4")
	writeBytes(t, src, "x")
	out, err := Trim(context.Background(), "ffmpeg", src, 2, 1, "precise", nil)
	if err == nil || out != "" {
		t.Fatalf("Trim(bad range) = %q,%v want error", out, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "source_trim.mp4")); !os.IsNotExist(err) {
		t.Fatalf("partial output left behind: %v", err)
	}
}

func TestOptimizeIntegration(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "plain.mp4")
	makeVideo(t, ffmpeg, src, false)
	if isFaststart(src) {
		t.Skip("generated fixture unexpectedly faststart; cannot prove remux")
	}
	if err := Optimize(context.Background(), ffmpeg, src); err != nil {
		t.Fatalf("Optimize: %v", err)
	}
	if !isFaststart(src) {
		t.Fatal("moov not moved to front after Optimize")
	}
	probed, err := Probe(src, ffmpeg)
	if err != nil || probed.Duration < 1.5 || probed.Duration > 2.5 {
		t.Fatalf("optimized probe = %+v,%v want ~2s playable", probed, err)
	}
	// Already faststart: no-op success (Python returns True).
	if err := Optimize(context.Background(), ffmpeg, src); err != nil {
		t.Fatalf("Optimize(faststart) = %v, want nil", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plain.faststart.tmp.mp4")); !os.IsNotExist(err) {
		t.Fatal("optimize temp file left behind")
	}
}

func TestRepairIntegration(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "healthy.mp4")
	makeVideo(t, ffmpeg, src, false)

	out, err := Repair(context.Background(), ffmpeg, src)
	if err != nil {
		t.Fatalf("Repair(healthy): %v", err)
	}
	if out != src {
		t.Fatalf("Repair out = %q, want %q (in-place)", out, src)
	}
	probed, err := Probe(src, ffmpeg)
	if err != nil || probed.Duration < 1.5 || probed.Duration > 2.5 {
		t.Fatalf("repaired probe = %+v,%v want ~2s", probed, err)
	}
	if !isFaststart(src) {
		t.Fatal("repaired file lost faststart")
	}
	if _, err := os.Stat(filepath.Join(dir, "healthy.repair.tmp.mp4")); !os.IsNotExist(err) {
		t.Fatal("repair temp file left behind")
	}
}

func TestOptimizeRepairMissing(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.mp4")
	if err := Optimize(context.Background(), "ffmpeg", missing); err == nil {
		t.Fatal("Optimize(missing) = nil, want error")
	}
	if out, err := Repair(context.Background(), "ffmpeg", missing); err == nil || out != "" {
		t.Fatalf("Repair(missing) = %q,%v want error", out, err)
	}
}

func waitForStatus(t *testing.T, m *Manager, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		job := m.Get(id)
		if job == nil {
			t.Fatalf("job %s disappeared", id)
		}
		pub := job.Public()
		if pub["status"] == "done" || pub["status"] == "error" {
			return pub
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s stuck at %v", id, pub)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestManagerSuccessErrorAndValidation(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.mp4")
	writeBytes(t, src, "x")
	out := filepath.Join(dir, "clip.mp4")

	m := NewManager()
	var completions []string
	m.trimFn = func(_ context.Context, _, _, _ string, _, _ float64, _ string, progress func(float64)) (trimOutcome, error) {
		progress(40)
		progress(10) // stale: must be ignored (monotonic)
		return trimOutcome{duration: 2, size: 4}, nil
	}
	job, err := m.Start(src, out, "clip.mp4", 1, 3, "precise", "ffmpeg",
		func(j *Job) { completions = append(completions, j.Public()["status"].(string)) })
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	pub := waitForStatus(t, m, job.ID)
	if pub["progress"] != 100.0 || pub["duration"] != 2.0 || pub["message"] != "Clip ready" || pub["error"] != nil {
		t.Fatalf("done job = %v", pub)
	}
	if len(completions) != 1 || completions[0] != "done" {
		t.Fatalf("onComplete = %v, want exactly [done]", completions)
	}
	if m.Get(job.ID) != job {
		t.Fatal("Get must return the live job (Python identity)")
	}
	if m.Get("does-not-exist") != nil {
		t.Fatal("Get(unknown) != nil")
	}

	// Error path: TrimError surfaces short; a broken hook must not matter.
	m2 := NewManager()
	m2.trimFn = func(context.Context, string, string, string, float64, float64, string, func(float64)) (trimOutcome, error) {
		return trimOutcome{}, &TrimError{Msg: "ffmpeg failed while trimming (exit code 2)"}
	}
	job2, err := m2.Start(src, filepath.Join(dir, "clip2.mp4"), "clip2.mp4", 0, 1, "fast", "ffmpeg",
		func(*Job) { panic("SSE broadcast exploded") })
	if err != nil {
		t.Fatalf("Start2: %v", err)
	}
	pub2 := waitForStatus(t, m2, job2.ID)
	if pub2["status"] != "error" || pub2["message"] != "Trim failed" ||
		pub2["error"] != "ffmpeg failed while trimming (exit code 2)" {
		t.Fatalf("error job = %v", pub2)
	}

	// Synchronous validation: no job retained.
	m3 := NewManager()
	m3.trimFn = func(context.Context, string, string, string, float64, float64, string, func(float64)) (trimOutcome, error) {
		t.Fatal("trimFn must not run for invalid jobs")
		return trimOutcome{}, nil
	}
	if _, err := m3.Start(src, filepath.Join(dir, "bad.mp4"), "bad.mp4", 5, 1, "precise", "ffmpeg", nil); err == nil {
		t.Fatal("Start(bad range) = nil error")
	}
	existing := filepath.Join(dir, "exists.mp4")
	writeBytes(t, existing, "old")
	if _, err := m3.Start(src, existing, "exists.mp4", 0, 1, "precise", "ffmpeg", nil); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("Start(existing output) err = %v", err)
	}
	if len(m3.List()) != 0 {
		t.Fatalf("invalid jobs retained: %v", m3.List())
	}
}

func TestManagerSingleFlightAndEviction(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.mp4")
	writeBytes(t, src, "x")
	out := filepath.Join(dir, "clip.mp4")

	m := NewManager()
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	m.trimFn = func(context.Context, string, string, string, float64, float64, string, func(float64)) (trimOutcome, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
		return trimOutcome{duration: 1, size: 4}, nil
	}
	first, err := m.Start(src, out, "clip.mp4", 0, 1, "precise", "ffmpeg", nil)
	if err != nil {
		t.Fatalf("Start first: %v", err)
	}
	<-entered
	if _, err := m.Start(src, out, "clip.mp4", 0, 1, "precise", "ffmpeg", nil); err == nil || !strings.Contains(err.Error(), "already being trimmed") {
		t.Fatalf("duplicate Start err = %v, want single-flight TrimError", err)
	}
	close(gate)
	waitForStatus(t, m, first.ID)
	// Claim released on completion: the same output can be trimmed again.
	m.trimFn = func(context.Context, string, string, string, float64, float64, string, func(float64)) (trimOutcome, error) {
		return trimOutcome{duration: 1, size: 4}, nil
	}
	second, err := m.Start(src, out, "clip.mp4", 0, 1, "precise", "ffmpeg", nil)
	if err != nil {
		t.Fatalf("Start after completion: %v", err)
	}
	if second.ID == first.ID {
		t.Fatal("second job reused first job id")
	}
	waitForStatus(t, m, second.ID)

	// Retention: only the last MaxJobs finished jobs are kept.
	m2 := NewManager()
	m2.trimFn = func(context.Context, string, string, string, float64, float64, string, func(float64)) (trimOutcome, error) {
		return trimOutcome{duration: 1, size: 1}, nil
	}
	var firstID, lastID string
	for i := 0; i < MaxJobs+5; i++ {
		name := filepath.Join(dir, "evict-"+string(rune('a'+i%26))+string(rune('0'+i/26))+".mp4")
		job, err := m2.Start(src, name, filepath.Base(name), 0, 1, "fast", "ffmpeg", nil)
		if err != nil {
			t.Fatalf("eviction Start %d: %v", i, err)
		}
		if i == 0 {
			firstID = job.ID
		}
		lastID = job.ID
		waitForStatus(t, m2, job.ID)
	}
	if got := len(m2.List()); got != MaxJobs {
		t.Fatalf("retained = %d, want %d", got, MaxJobs)
	}
	if m2.Get(firstID) != nil {
		t.Fatal("oldest job was not evicted")
	}
	if m2.Get(lastID) == nil || m2.List()[0].ID != lastID {
		t.Fatal("newest job must be retained and listed first")
	}
}

func TestManagerWorkerCap(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.mp4")
	writeBytes(t, src, "x")

	m := NewManager()
	gate := make(chan struct{})
	var mu sync.Mutex
	active, peak := 0, 0
	m.trimFn = func(context.Context, string, string, string, float64, float64, string, func(float64)) (trimOutcome, error) {
		mu.Lock()
		active++
		if active > peak {
			peak = active
		}
		mu.Unlock()
		<-gate
		mu.Lock()
		active--
		mu.Unlock()
		return trimOutcome{duration: 1, size: 4}, nil
	}
	jobs := make([]*Job, 0, 7)
	for i := 0; i < 7; i++ {
		name := filepath.Join(dir, "cap-"+string(rune('0'+i))+".mp4")
		job, err := m.Start(src, name, filepath.Base(name), 0, 1, "fast", "ffmpeg", nil)
		if err != nil {
			t.Fatalf("cap Start %d: %v", i, err)
		}
		jobs = append(jobs, job)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		p := peak
		mu.Unlock()
		if p == MaxTrimWorkers {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("peak workers = %d, want %d", p, MaxTrimWorkers)
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(gate)
	for _, job := range jobs {
		waitForStatus(t, m, job.ID)
	}
	mu.Lock()
	defer mu.Unlock()
	if peak != MaxTrimWorkers || active != 0 {
		t.Fatalf("peak=%d active=%d, want %d/0", peak, active, MaxTrimWorkers)
	}
}

func TestJobPublicKeys(t *testing.T) {
	job := &Job{
		ID: "abc123", Source: "C:/recordings/source.mp4", OutputPath: "C:/recordings/clip.mp4",
		OutputName: "clip.mp4", Start: 1.5, End: 3.5, Mode: "precise", Status: "done",
		Progress: 100, Message: "Clip ready", CreatedAt: 1000,
	}
	d := 2.0
	job.Duration = &d
	fin := 1002.0
	job.FinishedAt = &fin
	pub := job.Public()
	wantKeys := []string{"id", "source", "output_path", "output_name", "start", "end",
		"mode", "status", "progress", "message", "duration", "error", "created_at", "finished_at"}
	if len(pub) != len(wantKeys) {
		t.Fatalf("public keys = %v, want exactly %v", pub, wantKeys)
	}
	for _, k := range wantKeys {
		if _, ok := pub[k]; !ok {
			t.Fatalf("public() missing %q: %v", k, pub)
		}
	}
	if pub["id"] != "abc123" || pub["duration"] != 2.0 || pub["error"] != nil || pub["progress"] != 100.0 {
		t.Fatalf("public() = %v", pub)
	}
	raw, _ := json.Marshal(pub)
	var round map[string]any
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatal(err)
	}
}
