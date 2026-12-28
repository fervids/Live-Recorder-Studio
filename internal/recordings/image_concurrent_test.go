package recordings

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestConcurrentImageGenerationSingleFlight(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	makeMP4(t, ffmpeg, rec)

	for _, kind := range []string{"thumb", "filmstrip"} {
		const n = 6
		bodies := make([][]byte, n)
		oks := make([]bool, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if kind == "thumb" {
					bodies[i], oks[i] = lib.ThumbnailJPEG(rec)
				} else {
					bodies[i], oks[i] = lib.FilmstripJPEG(rec)
				}
			}(i)
		}
		wg.Wait()
		for i := range bodies {
			if !oks[i] || len(bodies[i]) == 0 {
				t.Fatalf("%s call %d failed", kind, i)
			}
			if string(bodies[i]) != string(bodies[0]) {
				t.Fatalf("%s call %d returned different bytes", kind, i)
			}
		}
	}

	des, err := os.ReadDir(filepath.Dir(rec))
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range des {
		if strings.Contains(de.Name(), ".tmp.jpg") {
			t.Fatalf("leftover temp image: %s", de.Name())
		}
	}
}
