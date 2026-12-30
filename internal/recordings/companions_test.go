package recordings

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTidy(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	dir := filepath.Join(out, "creator1")
	file := func(name string) string { return filepath.Join(dir, name) }
	hidden := func(name string) string { return filepath.Join(dir, CompanionDir, name) }

	writeFile(t, file("rec.mp4"), "video")
	writeFile(t, file("rec.json"), `{"file":"rec.mp4","username":"bob"}`)
	writeFile(t, file("rec.jpg"), "thumb")
	writeFile(t, file("rec"+FilmstripSuffix), "strip")
	writeFile(t, file("rec"+LegacyScrubProxyV2Suffix), "stale")
	// Not provably the app's: a user's picture and notes with a video's name.
	writeFile(t, file("mine.mp4"), "video")
	writeFile(t, file("mine.jpg"), "my picture")
	writeFile(t, file("mine.json"), `{"file":"other"}`)
	for i, name := range []string{"a", "b", "c", "d"} {
		writeFile(t, file(name+".mp4"), "video")
		writeFile(t, hidden(name+ScrubProxySuffix), "proxy")
		at := time.Now().Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(hidden(name+ScrubProxySuffix), at, at); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, file("rec"+LegacyScrubProxyV3Suffix), "oversized")
	writeFile(t, hidden("rec"+LegacyScrubProxyV3Suffix), "oversized")
	old := time.Now().Add(-2 * time.Hour)
	failed := filepath.Join(out, "creator2", "TK_x.flv")
	footage := filepath.Join(out, "creator3", "TK_y.flv")
	fresh := filepath.Join(out, "creator4", "TK_z.flv")
	writeFile(t, failed, "")
	writeFile(t, footage, "raw footage")
	writeFile(t, fresh, "")
	for _, p := range []string{failed, footage} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	lib.Tidy()
	lib.Tidy() // a second start must change nothing

	for _, p := range []string{
		file("rec.mp4"), hidden("rec.json"), hidden("rec.jpg"), hidden("rec" + FilmstripSuffix),
		file("mine.mp4"), file("mine.jpg"), file("mine.json"),
		hidden("b" + ScrubProxySuffix), hidden("c" + ScrubProxySuffix), hidden("d" + ScrubProxySuffix),
		footage, fresh,
	} {
		if !existsPath(p) {
			t.Errorf("missing after Tidy: %s", p)
		}
	}
	for _, p := range []string{
		file("rec.json"), file("rec.jpg"), file("rec" + FilmstripSuffix), file("rec" + LegacyScrubProxyV2Suffix),
		file("rec" + LegacyScrubProxyV3Suffix), hidden("rec" + LegacyScrubProxyV3Suffix), hidden("a" + ScrubProxySuffix), filepath.Dir(failed),
	} {
		if existsPath(p) {
			t.Errorf("still there after Tidy: %s", p)
		}
	}
	if got := ReadSidecar(file("rec.mp4")).Username; got != "bob" {
		t.Errorf("metadata after move = %q, want bob", got)
	}
	if n := len(lib.List()); n != 6 {
		t.Errorf("List has %d recordings, want 6", n)
	}
}

func TestDeleteRemovesCompanionsAndEmptyFolder(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	one := filepath.Join(out, "solo", "one.mp4")
	two := filepath.Join(out, "solo", "two.mp4")
	for _, rec := range []string{one, two} {
		writeFile(t, rec, "video")
		if err := WriteSidecar(rec, Sidecar{File: filepath.Base(rec)}); err != nil {
			t.Fatal(err)
		}
	}
	if res, _ := lib.Delete(one, nil); res != Deleted {
		t.Fatalf("Delete(one) = %v", res)
	}
	if existsPath(CompanionPath(one, ".json")) || !existsPath(two) || !existsPath(CompanionPath(two, ".json")) {
		t.Fatal("deleting one recording must remove its companions only")
	}
	if res, _ := lib.Delete(two, nil); res != Deleted {
		t.Fatalf("Delete(two) = %v", res)
	}
	if existsPath(filepath.Dir(two)) || !existsPath(out) {
		t.Fatal("want the empty creator folder removed and the output folder kept")
	}
}
