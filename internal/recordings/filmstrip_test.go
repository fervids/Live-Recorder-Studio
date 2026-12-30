package recordings

import (
	"image/jpeg"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilmstripJPEG(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	makeMP4(t, ffmpeg, rec)

	body, ok := lib.FilmstripJPEG(rec)
	if !ok {
		t.Fatal("FilmstripJPEG not ok for fresh recording")
	}
	if len(body) < 3 || body[0] != 0xFF || body[1] != 0xD8 || body[2] != 0xFF {
		t.Fatalf("not JPEG magic: % x...", body[:min(8, len(body))])
	}
	img, err := jpeg.Decode(strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("decode filmstrip: %v", err)
	}
	// makeMP4 is 320x240 (4:3), so cells keep that aspect at the 320px cap.
	if got, want := img.Bounds().Dx(), FilmstripW*FilmstripFrames; got != want {
		t.Fatalf("width = %d, want %d", got, want)
	}
	if got, want := img.Bounds().Dy(), 240; got != want {
		t.Fatalf("height = %d, want %d", got, want)
	}
	cached := filepath.Join(out, "creator1", CompanionDir, "rec"+FilmstripSuffix)
	if st, err := os.Stat(cached); err != nil || st.Size() == 0 {
		t.Fatalf("cached filmstrip missing: %v", err)
	}
	body2, ok := lib.FilmstripJPEG(rec)
	if !ok || string(body2) != string(body) {
		t.Fatal("second FilmstripJPEG (cached) mismatch")
	}
	if _, ok := lib.FilmstripJPEG(filepath.Join(out, "creator1", "nope.mp4")); ok {
		t.Fatal("FilmstripJPEG ok for missing recording")
	}
}

func TestFilmstripCellSize(t *testing.T) {
	cases := []struct {
		w, h  int
		wantW int
		wantH int
	}{
		{720, 1280, 180, 320},
		{1280, 720, 320, 180},
		{320, 240, 320, 240},
		{240, 320, 240, 320},
		{0, 0, FilmstripW, FilmstripH},
	}
	for _, tc := range cases {
		w, h := filmstripCellSize(tc.w, tc.h)
		if w != tc.wantW || h != tc.wantH {
			t.Errorf("filmstripCellSize(%d,%d) = %dx%d, want %dx%d", tc.w, tc.h, w, h, tc.wantW, tc.wantH)
		}
		if w%2 != 0 || h%2 != 0 {
			t.Errorf("filmstripCellSize(%d,%d) = %dx%d, want even dimensions", tc.w, tc.h, w, h)
		}
	}
}

func TestBuildFilmstripArgsFastSeek(t *testing.T) {
	longArgs := strings.Join(buildFilmstripArgs("ffmpeg", "rec.mp4", 600, 180, 320, "out.jpg"), " ")
	if strings.Count(longArgs, "-skip_frame nokey -noaccurate_seek") != FilmstripFrames {
		t.Fatalf("long filmstrip args missing fast-seek flags: %s", longArgs)
	}
	shortArgs := strings.Join(buildFilmstripArgs("ffmpeg", "rec.mp4", 30, 180, 320, "out.jpg"), " ")
	if strings.Contains(shortArgs, "-skip_frame") {
		t.Fatalf("short filmstrip args unexpectedly use fast-seek: %s", shortArgs)
	}
}

func TestFilmstripCellsFillWithoutLetterbox(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "portrait.mp4")
	if err := os.MkdirAll(filepath.Dir(rec), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := osexec.Command(ffmpeg,
		"-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=red:s=240x320:r=30",
		"-t", "1",
		"-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-movflags", "+faststart", rec)
	cmd.SysProcAttr = noWindowAttrs()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generating portrait test mp4: %v\n%s", err, out)
	}

	body, ok := lib.FilmstripJPEG(rec)
	if !ok {
		t.Fatal("FilmstripJPEG not ok for portrait recording")
	}
	img, err := jpeg.Decode(strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("decode filmstrip: %v", err)
	}
	cellW, cellH := filmstripCellSize(240, 320)
	if got, want := img.Bounds().Dx(), cellW*FilmstripFrames; got != want {
		t.Fatalf("width = %d, want %d", got, want)
	}
	if got, want := img.Bounds().Dy(), cellH; got != want {
		t.Fatalf("height = %d, want %d", got, want)
	}
	// Every cell must be filled edge-to-edge with the red source, not padded
	// with black pillar/letterbox bars.
	for _, i := range []int{0, FilmstripFrames / 2, FilmstripFrames - 1} {
		for _, pt := range [][2]int{
			{i*cellW + 2, 2},
			{(i+1)*cellW - 3, 2},
			{i*cellW + 2, cellH - 3},
			{(i+1)*cellW - 3, cellH - 3},
		} {
			r, g, b, _ := img.At(pt[0], pt[1]).RGBA()
			if r>>8 < 160 || g>>8 > 80 || b>>8 > 80 {
				t.Fatalf("cell %d edge pixel %v = (%d,%d,%d), want red (letterbox gap?)", i, pt, r>>8, g>>8, b>>8)
			}
		}
	}
}
