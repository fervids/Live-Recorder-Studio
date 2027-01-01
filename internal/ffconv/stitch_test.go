package ffconv

import (
	"bytes"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/flvstitch"
)

const testFLVHeader = "FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"

type rawFLVTag struct {
	ts       int
	keyframe bool
	data     []byte
}

func parseRawFLV(t *testing.T, data []byte) ([]byte, []rawFLVTag) {
	t.Helper()
	if len(data) < 13 || string(data[:13]) != testFLVHeader {
		t.Fatal("invalid test FLV header")
	}
	pos := 13
	var tags []rawFLVTag
	for pos < len(data) {
		size := int(data[pos+1])<<16 | int(data[pos+2])<<8 | int(data[pos+3])
		ts := int(data[pos+4])<<16 | int(data[pos+5])<<8 | int(data[pos+6]) | int(data[pos+7])<<24
		end := pos + 11 + size + 4
		if end > len(data) {
			t.Fatalf("short FLV tag at %d", pos)
		}
		keyframe := data[pos] == 9 && data[pos+11]>>4 == 1
		tags = append(tags, rawFLVTag{ts: ts, keyframe: keyframe, data: append([]byte(nil), data[pos:end]...)})
		pos = end
	}
	return []byte(testFLVHeader), tags
}

func genTestFLV(t *testing.T, ffmpeg string, seconds int) []byte {
	t.Helper()
	cmd := osexec.Command(ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc=size=64x64:rate=25:duration=%d", seconds),
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", seconds),
		"-c:v", "libx264", "-g", "25", "-c:a", "aac", "-f", "flv", "pipe:1")
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("ffmpeg FLV generation unavailable: %v", err)
	}
	return out
}

func requireFFmpeg(t *testing.T) string {
	t.Helper()
	ffmpeg := ResolveFFmpeg("ffmpeg")
	if !FFmpegAvailable(ffmpeg) {
		t.Skip("ffmpeg not available")
	}
	return ffmpeg
}

func TestFindConversionProblem(t *testing.T) {
	cases := []struct {
		stderr   string
		expected *float64
		want     string
	}{
		{strings.Repeat("[vost#0:0/copy] Non-monotonic DTS; previous: 3, current: 2\n", 2) +
			"[flv] Packet mismatch 1 2 3\n", nil,
			"FFmpeg reported a damaged stream (2x 'Non-monotonic DTS', 1x 'Packet mismatch')"},
		{"[flv] Concatenated FLV detected, might fail to demux, decode and seek", nil,
			"FFmpeg reported a damaged stream (1x 'Concatenated FLV')"},
		{"[mp4] Non-monotonous DTS in output stream 0:1; previous: 3, current: 2", nil,
			"FFmpeg reported a damaged stream (1x 'Non-monotonic DTS')"},
		{"frame=  250 time=00:00:14.00 bitrate= 117.5kbits/s", floatPtr(20),
			"the MP4 is 14s long while 20s were recorded"},
		{"frame=  250 time=00:00:14.00", floatPtr(19),
			""},
		{"Output file is empty, nothing was encoded", floatPtr(20),
			"FFmpeg did not report how long the MP4 is"},
		{"anything", nil, ""},
	}
	for _, tc := range cases {
		if got := findConversionProblem(tc.stderr, tc.expected); got != tc.want {
			t.Errorf("findConversionProblem(%q, %v) = %q, want %q", tc.stderr, tc.expected, got, tc.want)
		}
	}
}

func floatPtr(v float64) *float64 { return &v }

func TestPipeWriterInBandAndEnhancedHEVC(t *testing.T) {
	var buf bytes.Buffer
	configs := &flvstitch.FlvVideoConfigs{}
	w := &pipeWriter{pipe: &buf, configs: configs, inBand: true}

	sps640 := mustHexF("2764001fac131a482802869a83038320000003002000000641e2c4b240")
	sps720 := mustHexF("2764001fac131a482d02869a83038320000003002000000641e2c4b240")
	avcc := func(sps []byte) []byte {
		out := []byte{1, sps[1], sps[2], sps[3], 0xff, 0xe1, 0, byte(len(sps))}
		out = append(out, sps...)
		return append(out, 1, 0, 4, 0x28, 0xee, 0x3c, 0xb0)
	}
	writeTag := func(body []byte) {
		t.Helper()
		size := len(body)
		out := append([]byte{9, byte(size >> 16), byte(size >> 8), byte(size), 0, 0, 0, 0, 0, 0, 0}, body...)
		out = append(out, byte((11+size)>>24), byte((11+size)>>16), byte((11+size)>>8), byte(11+size))
		if _, err := w.Write(out); err != nil {
			t.Fatal(err)
		}
	}
	writeTag(append([]byte{0x17, 0, 0, 0, 0}, avcc(sps640)...))
	key1 := append([]byte{0x17, 1, 0, 0, 0}, bytes.Repeat([]byte{1}, 10)...)
	writeTag(key1)
	writeTag(append([]byte{0x17, 0, 0, 0, 0}, avcc(sps720)...))
	key2 := append([]byte{0x17, 1, 0, 0, 0}, bytes.Repeat([]byte{2}, 10)...)
	writeTag(key2)
	// Codec-id-12 HEVC tag must be rewritten to enhanced FLV.
	writeTag([]byte{0x1c, 1, 0, 0, 7, 'f', 'r', 'a', 'm', 'e'})

	got := buf.Bytes()
	if !bytes.Contains(got, []byte{0x91, 'h', 'v', 'c', '1', 0, 0, 7, 'f', 'r', 'a', 'm', 'e'}) {
		t.Fatal("enhanced HEVC rewrite missing from piped bytes")
	}
	if len(configs.Records) != 2 || !reflect.DeepEqual(configs.Changes, [][2]int{{0, 0}, {1, 1}}) || len(configs.Sizes) != 3 {
		t.Fatalf("configs = records:%d changes:%v sizes:%v", len(configs.Records), configs.Changes, configs.Sizes)
	}
	// The second keyframe carries the SPS/PPS of its configuration in-band.
	wantSet := append([]byte{0, 0, 0, byte(len(sps720))}, sps720...)
	wantSet = append(wantSet, 0, 0, 0, 4, 0x28, 0xee, 0x3c, 0xb0)
	if !bytes.Contains(got, append(wantSet, bytes.Repeat([]byte{2}, 10)...)) {
		t.Fatalf("second keyframe lacks its in-band parameter sets; want=%x got=%x", append(wantSet, bytes.Repeat([]byte{2}, 10)...), got)
	}
}

func mustHexF(s string) []byte {
	out := make([]byte, len(s)/2)
	for i := range out {
		v, err := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		if err != nil {
			panic(err)
		}
		out[i] = byte(v)
	}
	return out
}

// fakeFFmpeg returns a fake ffmpeg executable that copies a pre-made MP4 to the
// final output argument and prints the requested stderr (with a progress line).
func fakeFFmpeg(t *testing.T, mp4Fixture []byte, stderrText string, failDecode bool) string {
	t.Helper()
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture.mp4")
	if err := os.WriteFile(fixture, mp4Fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	var path string
	if isWindows() {
		path = filepath.Join(dir, "ffmpeg.cmd")
		script := "@echo off\r\n"
		if failDecode {
			script += "echo %* | findstr /C:\"-f null\" >NUL && exit /b 1\r\n"
		}
		script += "for %%A in (%*) do set OUT=%%~A\r\n" +
			"if /I not \"%OUT:~-4%\"==\".mp4\" exit /b 0\r\n" +
			fmt.Sprintf("copy /Y \"%s\" \"%%OUT%%\" >NUL 2>&1\r\n", fixture) +
			fmt.Sprintf("echo %s 1>&2\r\n", strings.ReplaceAll(stderrText, "\n", " "))
		if err := os.WriteFile(path, []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		path = filepath.Join(dir, "ffmpeg.sh")
		script := "#!/bin/sh\n"
		if failDecode {
			script += "case \"$*\" in *\"-f null\"*) exit 1;; esac\n"
		}
		script += "for last; do :; done\n" +
			"case \"$last\" in *.mp4) ;; *) exit 0;; esac\n" +
			fmt.Sprintf("cp %q \"$last\"\n", fixture) +
			fmt.Sprintf("printf '%%s\\n' %q >&2\n", stderrText)
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestConvertStitched(t *testing.T) {
	ffmpeg := requireFFmpeg(t)
	clip := genTestFLV(t, ffmpeg, 12)
	header, tags := parseRawFLV(t, clip)
	var media []rawFLVTag
	var setupBytes []byte
	for _, tg := range tags {
		if tg.data[0] == 18 || (tg.data[0] == 9 && tg.data[11] == 0) || (tg.data[0] == 8 && tg.data[11] == 0) {
			setupBytes = append(setupBytes, tg.data...)
		} else {
			media = append(media, tg)
		}
	}
	cut := 0
	for cut < len(media) && media[cut].ts < 8000 {
		cut++
	}
	resend := 0
	for i := 0; i < cut; i++ {
		if media[i].keyframe && media[i].ts <= 6000 {
			resend = i
		}
	}
	var first, second []byte
	first = append(first, header...)
	first = append(first, setupBytes...)
	for _, tg := range media[:cut] {
		first = append(first, tg.data...)
	}
	second = append(second, header...)
	second = append(second, setupBytes...)
	for _, tg := range media[resend:] {
		second = append(second, tg.data...)
	}
	src := filepath.Join(t.TempDir(), "TK_stitched_2026.08.12_12-00-00_flv.mp4")
	if err := os.WriteFile(src, append(first, second...), 0o644); err != nil {
		t.Fatal(err)
	}
	var logs, errs []string
	final, ok := Convert(ConvertOptions{
		Output: src, FFmpegPath: ffmpeg, Validate: true,
		EmitLog:   func(s string) { logs = append(logs, s) },
		EmitError: func(s string) { errs = append(errs, s) },
	})
	if !ok || !strings.HasSuffix(final, ".mp4") {
		t.Fatalf("Convert = %q, %v; logs=%v errs=%v", final, ok, logs, errs)
	}
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("raw FLV was not deleted on clean stitched conversion")
	}
	if !strings.Contains(strings.Join(logs, "\n"), "Joining 2 stream connections") {
		t.Errorf("missing join log: %v", logs)
	}
	if !DecodeOK(final, ffmpeg) {
		t.Error("decoded MP4 failed validation")
	}
}

func TestConvertSingleConnectionDropsPartialTrailingTag(t *testing.T) {
	ffmpeg := requireFFmpeg(t)
	clip := genTestFLV(t, ffmpeg, 4)
	// Stop mid-tag: trim bytes off the end so the last FLV tag is incomplete.
	header, tags := parseRawFLV(t, clip)
	if len(tags) < 2 {
		t.Fatal("test clip has too few tags")
	}
	last := tags[len(tags)-1]
	partial := clip[:len(clip)-len(last.data)/2]
	if len(partial) <= len(header) {
		t.Fatal("trimmed clip too short")
	}
	src := filepath.Join(t.TempDir(), "TK_partial_2026.08.12_12-00-00_flv.mp4")
	if err := os.WriteFile(src, partial, 0o644); err != nil {
		t.Fatal(err)
	}
	var logs, errs []string
	final, ok := Convert(ConvertOptions{
		Output: src, FFmpegPath: ffmpeg,
		EmitLog:   func(s string) { logs = append(logs, s) },
		EmitError: func(s string) { errs = append(errs, s) },
	})
	if !ok || !strings.HasSuffix(final, ".mp4") {
		t.Fatalf("Convert = %q, %v; logs=%v errs=%v", final, ok, logs, errs)
	}
	if !DecodeOK(final, ffmpeg) {
		t.Error("converted MP4 from partial-tag FLV failed decode validation")
	}
}

func TestConvertPreservesRawOnDamageWarningAndShortDuration(t *testing.T) {
	ffmpeg := requireFFmpeg(t)
	clip := genTestFLV(t, ffmpeg, 20)
	mp4Fixture := genTestMP4(t, ffmpeg, 2)
	cases := []struct {
		name, stderr, want string
	}{
		{"damage", "frame= 499 time=00:00:20.00\n[flv] Non-monotonic DTS; previous: 3, current: 2", "FFmpeg reported a damaged stream"},
		{"short", "frame= 100 time=00:00:02.00", "the MP4 is 2s long while 20s were recorded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakeFFmpeg(t, mp4Fixture, tc.stderr, false)
			src := filepath.Join(t.TempDir(), "TK_damaged_2026.08.12_12-00-00_flv.mp4")
			if err := os.WriteFile(src, clip, 0o644); err != nil {
				t.Fatal(err)
			}
			var logs, errs []string
			final, ok := Convert(ConvertOptions{
				Output: src, FFmpegPath: fake,
				EmitLog:   func(s string) { logs = append(logs, s) },
				EmitError: func(s string) { errs = append(errs, s) },
			})
			if ok {
				t.Fatal("Convert reported success for damaged output")
			}
			if msg := KeptRawMessage(src, final); !strings.HasPrefix(msg, "Saved ") {
				t.Errorf("status = %q, want the saved MP4 named", msg)
			}
			if !strings.HasSuffix(final, ".flv") {
				t.Errorf("final = %q, want kept raw .flv", final)
			}
			if _, err := os.Stat(src); !os.IsNotExist(err) {
				t.Error("misnamed raw capture was not renamed")
			}
			if _, err := os.Stat(final); err != nil {
				t.Errorf("raw FLV missing: %v", err)
			}
			mp4 := Renamed(src, ".mp4")
			if st, err := os.Stat(mp4); err != nil || st.Size() == 0 {
				t.Errorf("converted MP4 was not kept for repair: %v", err)
			}
			if strings.Join(errs, "\n") == "" || !strings.Contains(strings.Join(errs, "\n"), tc.want) {
				t.Errorf("errors = %v, want substring %q", errs, tc.want)
			}
		})
	}
}

func genTestMP4(t *testing.T, ffmpeg string, seconds int) []byte {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "fixture.mp4")
	cmd := osexec.Command(ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc=size=64x64:rate=25:duration=%d", seconds),
		"-c:v", "libx264", "-preset", "veryfast", out)
	if err := cmd.Run(); err != nil {
		t.Skipf("ffmpeg MP4 generation unavailable: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestConvertValidateFailureKeepsRawAndRemovesPartial(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "TK_bad_flv.mp4")
	if err := os.WriteFile(src, []byte(testFLVHeader), 0o644); err != nil {
		t.Fatal(err)
	}
	// A fake ffmpeg that writes an invalid MP4 and reports a clean progress line.
	fake := fakeFFmpeg(t, []byte("not an mp4"), "frame= 1 time=00:00:00.04", true)
	final, ok := Convert(ConvertOptions{Output: src, FFmpegPath: fake, Validate: true})
	if ok {
		t.Fatal("Convert succeeded with invalid MP4 under Validate=true")
	}
	if _, err := os.Stat(Renamed(src, ".mp4")); !os.IsNotExist(err) {
		t.Error("invalid partial MP4 was not removed")
	}
	if st, err := os.Stat(final); err != nil || st.Size() == 0 {
		t.Errorf("raw FLV was not preserved at %q: %v", final, err)
	}
}
