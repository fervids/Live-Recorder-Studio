package recorder

import (
	"bytes"
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// --- FLV fixture helpers (mirror tests/test_recorder_health.py) --------------

func flvHeader() []byte {
	return []byte("FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00")
}

func flvTag(ts int64, data []byte, tagType byte) []byte {
	size := len(data)
	out := []byte{
		tagType,
		byte((size >> 16) & 0xff), byte((size >> 8) & 0xff), byte(size & 0xff),
		byte((ts >> 16) & 0xff), byte((ts >> 8) & 0xff), byte(ts & 0xff), byte((ts >> 24) & 0xff),
		0, 0, 0,
	}
	out = append(out, data...)
	total := 11 + size
	out = append(out, byte((total>>24)&0xff), byte((total>>16)&0xff), byte((total>>8)&0xff), byte(total&0xff))
	return out
}

func tagTimestamp(out []byte, index int) int64 {
	tag := out[13+index*18:]
	return int64(tag[4])<<16 | int64(tag[5])<<8 | int64(tag[6]) | int64(tag[7])<<24
}

func TestNormalizerForwardJumpSpliced(t *testing.T) {
	nz := NewFlvTimestampNormalizer()
	stream := append(flvHeader(), flvTag(1000, []byte("abc"), 18)...)
	stream = append(stream, flvTag(5_000_000, []byte("abc"), 18)...)
	var out []byte
	out = append(out, nz.Feed(stream[:7])...)
	out = append(out, nz.Feed(stream[7:25])...)
	out = append(out, nz.Feed(stream[25:])...)
	out = append(out, nz.Finish()...)
	if nz.splices != 1 {
		t.Fatalf("splices = %d, want 1", nz.splices)
	}
	if got := tagTimestamp(out, 0); got != 1000 {
		t.Errorf("ts0 = %d", got)
	}
	if got := tagTimestamp(out, 1); got != 1040 {
		t.Errorf("ts1 = %d, want 1040", got)
	}
}

func TestNormalizerBackwardAndSpacing(t *testing.T) {
	nz := NewFlvTimestampNormalizer()
	stream := append(flvHeader(), flvTag(5000, []byte("abc"), 18)...)
	stream = append(stream, flvTag(20, []byte("abc"), 18)...)
	out := append(nz.Feed(stream), nz.Finish()...)
	if nz.splices != 1 || tagTimestamp(out, 1) != 5040 {
		t.Errorf("backward: splices=%d ts1=%d", nz.splices, tagTimestamp(out, 1))
	}

	nz2 := NewFlvTimestampNormalizer()
	stream2 := append(flvHeader(), flvTag(0, []byte("abc"), 18)...)
	stream2 = append(stream2, flvTag(1_000_000, []byte("abc"), 18)...)
	stream2 = append(stream2, flvTag(1_000_020, []byte("abc"), 18)...)
	stream2 = append(stream2, flvTag(1_000_040, []byte("abc"), 18)...)
	out2 := append(nz2.Feed(stream2), nz2.Finish()...)
	want := []int64{0, 40, 60, 80}
	for i, w := range want {
		if got := tagTimestamp(out2, i); got != w {
			t.Errorf("spacing ts[%d] = %d want %d", i, got, w)
		}
	}
}

func TestNormalizerPassthroughAndIdentity(t *testing.T) {
	nz := NewFlvTimestampNormalizer()
	out := append(nz.Feed([]byte("not an flv stream")), nz.Finish()...)
	if string(out) != "not an flv stream" {
		t.Errorf("passthrough = %q", out)
	}
	nz2 := NewFlvTimestampNormalizer()
	stream := append(flvHeader(), flvTag(0, []byte("abc"), 18)...)
	stream = append(stream, flvTag(40, []byte("abc"), 18)...)
	stream = append(stream, flvTag(80, []byte("abc"), 18)...)
	out2 := append(nz2.Feed(stream), nz2.Finish()...)
	if !bytes.Equal(out2, stream) {
		t.Error("well-formed stream altered")
	}
	if nz2.tagCount != 3 || nz2.splices != 0 {
		t.Errorf("tags=%d splices=%d", nz2.tagCount, nz2.splices)
	}
	// Byte-by-byte feeding must be identical.
	nz3 := NewFlvTimestampNormalizer()
	var out3 []byte
	for i := 0; i < len(stream); i++ {
		out3 = append(out3, nz3.Feed(stream[i:i+1])...)
	}
	out3 = append(out3, nz3.Finish()...)
	if !bytes.Equal(out3, stream) {
		t.Error("byte-by-byte feed altered stream")
	}
}

func TestNormalizerReconnectInsidePartial(t *testing.T) {
	nz := NewFlvTimestampNormalizer()
	first := append(flvHeader(), flvTag(0, []byte("abc"), 18)...)
	first = append(first, flvTag(40, []byte("abc"), 18)...)
	reconnect := append(flvHeader(), flvTag(0, []byte("abc"), 18)...)
	reconnect = append(reconnect, flvTag(40, []byte("abc"), 18)...)
	reconnect = append(reconnect, flvTag(80, []byte("abc"), 18)...)
	out := nz.Feed(first)
	partial := append([]byte{9, 0, 0, 200}, bytes.Repeat([]byte{0}, 11)...)
	out = append(out, nz.Feed(partial)...)
	out = append(out, nz.Feed(reconnect)...)
	out = append(out, nz.Finish()...)
	if nz.reconnects != 1 {
		t.Fatalf("reconnects = %d, want 1", nz.reconnects)
	}
	if strings.Count(string(out), "FLV") != 1 {
		t.Error("second FLV header leaked into output")
	}
	want := []int64{0, 40, 80, 120, 160}
	for i, w := range want {
		if got := tagTimestamp(out, i); got != w {
			t.Errorf("ts[%d] = %d want %d", i, got, w)
		}
	}
}

func TestUsableStreamURLs(t *testing.T) {
	streams := []tiktok.Stream{
		{Label: "HD", URL: "https://cdn/a.flv", Format: "flv"},
		{Label: "HLS", URL: "https://cdn/a.m3u8", Format: "hls"},
		{Label: "RTMP", URL: "rtmp://cdn/a", Format: "rtmp"},
		{Label: "AO", URL: "https://cdn/ao.flv?only_audio=1", Format: "flv"},
	}
	got := usableFromStreams(streams)
	// ao filtering happens in ParseRoomStreams; usable filter checks format
	// and URL shape only. HLS is kept for Kick/IVS-backed platforms.
	if len(got) != 3 || got[0] != "https://cdn/a.flv" || got[1] != "https://cdn/a.m3u8" {
		t.Errorf("usable = %v", got)
	}
}

func TestReconnectDelay(t *testing.T) {
	if d := reconnectDelay(1); d != 0.1 {
		t.Errorf("delay1 = %v", d)
	}
	if d := reconnectDelay(3); d != 0.4 {
		t.Errorf("delay3 = %v", d)
	}
	if d := reconnectDelay(30); d != 2.0 {
		t.Errorf("delay cap = %v", d)
	}
}

// --- integration: fake API + real ffmpeg-generated FLV -----------------------

type fakeAPI struct {
	flvBytes []byte
}

func (f *fakeAPI) GetRoomAndUserFromURL(ctx context.Context, url string) (string, string, error) {
	return "creator", "12345", nil
}
func (f *fakeAPI) GetUserFromRoomID(ctx context.Context, roomID string) (string, error) {
	return "creator", nil
}
func (f *fakeAPI) GetRoomIDFromUser(ctx context.Context, user string) (string, error) {
	return "12345", nil
}
func (f *fakeAPI) ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
	return true, nil, []tiktok.Stream{{Label: "SD", URL: "https://cdn/x.flv", Format: "flv"}}, nil
}
func (f *fakeAPI) DownloadLiveStream(ctx context.Context, url string, emit func([]byte) bool) error {
	for i := 0; i < len(f.flvBytes); i += 8192 {
		end := i + 8192
		if end > len(f.flvBytes) {
			end = len(f.flvBytes)
		}
		if !emit(f.flvBytes[i:end]) {
			return nil
		}
	}
	return nil
}
func (f *fakeAPI) RefreshSessions() {}
func (f *fakeAPI) Shutdown()        {}
func (f *fakeAPI) Close()           {}

func generateTestFLV(t *testing.T, ffmpeg string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "src.flv")
	cmd := osexec.Command(ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=15:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:v", "libx264", "-preset", "veryfast", "-c:a", "aac", "-f", "flv", out)
	if err := cmd.Run(); err != nil {
		t.Skipf("ffmpeg FLV generation unavailable: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil || len(data) == 0 {
		t.Skipf("ffmpeg FLV generation produced no data: %v", err)
	}
	return data
}

func TestRecordEndToEndWithRealFFmpeg(t *testing.T) {
	ffmpeg := ffconv.ResolveFFmpeg("ffmpeg")
	if !ffconv.FFmpegAvailable(ffmpeg) {
		t.Skip("ffmpeg not available")
	}
	flvBytes := generateTestFLV(t, ffmpeg)
	fake := &fakeAPI{flvBytes: flvBytes}
	outDir := t.TempDir()
	job := NewJob(&Job{
		Username:   "creator",
		RoomID:     "12345",
		Mode:       "manual",
		OutputDir:  outDir,
		FFmpegPath: ffmpeg,
		NewAPI:     func(proxy string) API { return fake },
	})
	job.Start()
	select {
	case <-job.Done():
	case <-time.After(120 * time.Second):
		t.Fatal("job did not finish in 120s")
	}
	st := job.Stats()
	if st.Status != "done" {
		t.Fatalf("status = %q message = %q output = %q", st.Status, st.Message, st.OutputFile)
	}
	if !strings.HasSuffix(st.OutputFile, ".mp4") {
		t.Fatalf("output not mp4: %q", st.OutputFile)
	}
	info, err := os.Stat(st.OutputFile)
	if err != nil || info.Size() == 0 {
		t.Fatalf("mp4 missing/empty: %v", err)
	}
	// Probe duration when ffprobe is around.
	if probe := ffconv.ResolveFFprobe(ffmpeg); probe != "" {
		cmd := osexec.Command(probe, "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", st.OutputFile)
		out, err := cmd.Output()
		if err == nil {
			dur, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
			if dur < 1.0 || dur > 4.0 {
				t.Errorf("duration = %v, want ~2s", dur)
			}
		}
	}
}
