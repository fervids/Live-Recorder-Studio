package state

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

func makeVideo(t *testing.T, format, seconds, startAt, out string) {
	t.Helper()
	ffmpeg := ffconv.ResolveFFmpeg("ffmpeg")
	if !ffconv.FFmpegAvailable(ffmpeg) {
		t.Skip("ffmpeg not available")
	}
	cmd := exec.Command(ffmpeg, "-y", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=s=160x120:r=10:d="+seconds,
		"-c:v", "libx264", "-g", "10", "-output_ts_offset", startAt, "-f", format, out)
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, msg)
	}
}

func recoverState(t *testing.T) (*State, string) {
	t.Helper()
	root := t.TempDir()
	s := newTestState(t, func(p *store.Payload) { p.Settings = map[string]any{"output_dir": root} })
	if s.OutputFolder() != root {
		t.Fatalf("output folder = %s, want the temp folder", s.OutputFolder())
	}
	dir := filepath.Join(root, "alice")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func TestRecoverInterruptedRecordings(t *testing.T) {
	s, dir := recoverState(t)
	// Two connections: the raw capture must be stitched, not just remuxed.
	a, b := filepath.Join(t.TempDir(), "a.flv"), filepath.Join(t.TempDir(), "b.flv")
	makeVideo(t, "flv", "3", "0", a)
	makeVideo(t, "flv", "5", "3", b)
	first, _ := os.ReadFile(a)
	second, _ := os.ReadFile(b)
	raw := filepath.Join(dir, "TK_alice_flv.mp4")
	final := filepath.Join(dir, "TK_alice.mp4")
	if err := os.WriteFile(raw, append(first, second...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(final, []byte("half-written mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	ended := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(raw, ended, ended); err != nil {
		t.Fatal(err)
	}
	// Still being written by this run, so not ours to touch.
	current := filepath.Join(dir, "TK_now_flv.mp4")
	if err := os.WriteFile(current, first, 0o644); err != nil {
		t.Fatal(err)
	}

	s.recoverInterruptedRecordings(time.Now().Add(-time.Hour))

	if _, err := os.Stat(raw); !os.IsNotExist(err) {
		t.Errorf("raw capture still there: %v", err)
	}
	if got := s.recordingsLib.Metadata(final).Duration; got < 7.5 {
		t.Errorf("recovered duration = %.1fs, want both connections (8s); log: %v", got, s.Logs())
	}
	side := recordings.ReadSidecar(final)
	if side.Username != "alice" || side.File != "TK_alice.mp4" || int64(side.RecordedAt) != ended.Unix() {
		t.Errorf("sidecar = %+v, want alice, the final name and the original date", side)
	}
	if _, err := os.Stat(current); err != nil {
		t.Errorf("a capture from this run was touched: %v", err)
	}
}

func TestStoppedRecordingKeepsItsDetails(t *testing.T) {
	s, dir := recoverState(t)
	s.AddAccount("alice")
	file := filepath.Join(dir, "TK_alice.mp4")
	makeVideo(t, "mp4", "2", "0", file)
	stats := recorder.Stats{Username: "alice", OutputFile: file, Status: "stopped", Elapsed: 2, StartedAt: float64(time.Now().Unix())}
	s.onJobEvent("alice", "finished", map[string]any{"stats": stats}, nil)

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		for _, line := range s.Logs() {
			if strings.HasPrefix(line.Message, "Saved metadata") {
				if recordings.ReadSidecar(file).Username != "alice" {
					t.Error("sidecar does not name the creator")
				}
				return
			}
		}
	}
	t.Error("a recording stopped by the user got no saved details")
}
