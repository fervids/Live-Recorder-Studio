package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// CI repro: on GitHub's windows runner the temp folder resolves through a
// junction/case variant, so a resolved folder vs unresolved candidate
// looked like an escape. A junction exercises the same code path locally.
func TestVideoOutputPathThroughJunction(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "clip.mp4"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "junction")
	out, err := exec.Command("cmd", "/c", "mklink", "/J", link, real).CombinedOutput()
	if err != nil {
		t.Skipf("junction unavailable: %v (%s)", err, out)
	}
	path, name, rerr := videoOutputPath(link, "clip.mp4")
	if rerr != nil {
		t.Fatalf("videoOutputPath via junction: %v", rerr)
	}
	if name != "clip-2.mp4" || path != filepath.Join(link, "clip-2.mp4") {
		t.Errorf("got (%q,%q), want clip-2.mp4 under the junction", path, name)
	}
	// Case-mangled folder spelling must also resolve to the same place.
	_, name2, rerr2 := videoOutputPath(strings.ToUpper(real), "clip.mp4")
	if rerr2 != nil {
		t.Fatalf("videoOutputPath via uppercased folder: %v", rerr2)
	}
	if name2 != "clip-2.mp4" {
		t.Errorf("uppercased folder name = %q, want clip-2.mp4", name2)
	}
}
