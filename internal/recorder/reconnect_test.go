package recorder

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
)

// stallFake stalls once on a healthy segment, then needs 400ms to deliver again.
type stallFake struct {
	downloadFake
	calls     int
	recovered bool
}

func (f *stallFake) DownloadLiveStream(ctx context.Context, _ string, emit func([]byte) bool) error {
	f.calls++
	if f.calls == 1 {
		emit(bytes.Repeat([]byte("x"), 5000))
		<-ctx.Done()
		return errors.New("read: connection reset")
	}
	select {
	case <-ctx.Done():
		return errors.New("read: connection reset")
	case <-time.After(400 * time.Millisecond):
	}
	f.recovered = true
	emit(bytes.Repeat([]byte("y"), 5000))
	return nil
}

func TestStallReconnectGetsFreshStallWindow(t *testing.T) {
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	fake := &stallFake{downloadFake: downloadFake{resolveAlive: true}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 1, FFmpegPath: missingFFmpeg(t)})
	_ = job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)
	if !fake.recovered || fake.calls != 2 {
		t.Errorf("connections = %d, recovered = %v; want the first reconnect to survive", fake.calls, fake.recovered)
	}
}

func TestHLSStopsOnLowDiskSpace(t *testing.T) {
	ffmpeg := ffconv.ResolveFFmpeg("ffmpeg")
	if !ffconv.FFmpegAvailable(ffmpeg) {
		t.Skip("ffmpeg not available")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // a playlist that never answers
	}))
	defer srv.Close()
	job := NewJob(&Job{Username: "creator", MinFreeGB: 1e9, FFmpegPath: ffmpeg})
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	_ = job.recordHLS(context.Background(), &downloadFake{}, "creator", "123", []string{srv.URL + "/live.m3u8"}, out)
	if st := job.Stats(); st.Status != "stopped" || st.Message != "Stopped: low disk space" {
		t.Errorf("status = %q %q, want stopped for low disk space", st.Status, st.Message)
	}
}

// Footage that cannot be added to the recording stays on disk.
func TestHLSAttemptSurvivesFailedAppend(t *testing.T) {
	dir := t.TempDir()
	attempt := filepath.Join(dir, "a.hls-part.flv")
	footage := append([]byte("FLV"), bytes.Repeat([]byte{1}, 4096)...)
	if err := os.WriteFile(attempt, footage, 0o644); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "a_flv.mp4")
	if err := os.WriteFile(output, []byte("FLV-earlier"), 0o444); err != nil { // read-only: append fails
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(output, 0o644) })
	job := NewJob(&Job{Username: "creator"})
	if _, err := job.saveHLSAttempt(output, attempt); err == nil {
		t.Fatal("append to a read-only file succeeded")
	}
	kept, _ := filepath.Glob(filepath.Join(dir, "*part*.flv"))
	if len(kept) != 1 {
		t.Fatalf("kept files = %v, want the unsaved footage", kept)
	}
	if got, _ := os.ReadFile(kept[0]); !bytes.Equal(got, footage) {
		t.Error("kept footage differs")
	}
}
