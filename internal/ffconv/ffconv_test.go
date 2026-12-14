package ffconv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRenamed(t *testing.T) {
	if got := Renamed("/out/TK_a_1_flv.mp4", ".mp4"); got != filepath.Join("/out", "TK_a_1.mp4") {
		t.Errorf("renamed mp4 = %q", got)
	}
	if got := Renamed("/out/TK_a_1_flv.mp4", ".flv"); got != filepath.Join("/out", "TK_a_1.flv") {
		t.Errorf("renamed flv = %q", got)
	}
	if got := Renamed("/out/name", ".mp4"); got != filepath.Join("/out", "name.mp4") {
		t.Errorf("renamed plain = %q", got)
	}
}

func TestUniqueHonestFLVPath(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "TK_x_flv.mp4")
	if err := os.WriteFile(filepath.Join(dir, "TK_x.flv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := UniqueHonestFLVPath(out)
	if got != filepath.Join(dir, "TK_x_1.flv") {
		t.Errorf("honest = %q", got)
	}
	_ = os.WriteFile(out, []byte("x"), 0o644)
	got = UniqueHonestFLVPath(out)
	if filepath.Base(got) != "TK_x_1.flv" {
		t.Errorf("honest2 = %q", got)
	}
}

func TestEncoderArgs(t *testing.T) {
	if args := EncoderArgs("h264_nvenc", ""); len(args) == 0 || args[1] != "h264_nvenc" {
		t.Errorf("nvenc args = %v", args)
	}
	if args := EncoderArgs("libx264", ""); len(args) == 0 || args[1] != "libx264" {
		t.Errorf("x264 args = %v", args)
	}
	if args := EncoderArgs("h264_mf", ""); args[len(args)-1] != "4M" {
		t.Errorf("mf default bitrate args = %v", args)
	}
}

func TestResolveFFmpegExplicitUnchanged(t *testing.T) {
	p := `C:\custom\ffmpeg.exe`
	if got := ResolveFFmpeg(p); got != p {
		t.Errorf("explicit = %q", got)
	}
	if !IsExplicitPath("bin/ffmpeg.exe") || IsExplicitPath("ffmpeg") {
		t.Error("explicit path classification wrong")
	}
}
