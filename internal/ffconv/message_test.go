package ffconv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeptRawMessage(t *testing.T) {
	dir := t.TempDir()
	output, raw := filepath.Join(dir, "a_flv.mp4"), filepath.Join(dir, "a.flv")
	if got := KeptRawMessage(output, raw); got != "Conversion failed; raw capture kept: a.flv" {
		t.Errorf("no MP4: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := KeptRawMessage(output, raw); !strings.HasPrefix(got, "Saved a.mp4") || strings.Contains(got, "failed") {
		t.Errorf("MP4 saved: %q", got)
	}
	// The capture itself, left under an .mp4 name, is not a saved MP4.
	same := filepath.Join(dir, "a.mp4")
	if got := KeptRawMessage(same, same); !strings.HasPrefix(got, "Conversion failed") {
		t.Errorf("raw only: %q", got)
	}
}
