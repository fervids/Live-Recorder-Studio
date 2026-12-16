package recordings

import (
	"image/jpeg"
	"os"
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
	if got, want := img.Bounds().Dx(), FilmstripW*FilmstripFrames; got != want {
		t.Fatalf("width = %d, want %d", got, want)
	}
	if got, want := img.Bounds().Dy(), FilmstripH; got != want {
		t.Fatalf("height = %d, want %d", got, want)
	}
	cached := filepath.Join(out, "creator1", "rec"+FilmstripSuffix)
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
