package recorder

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscardEmptyOutput(t *testing.T) {
	for _, tc := range []struct {
		body string
		kept bool
	}{{"", false}, {"footage", true}} {
		out := t.TempDir()
		dir := filepath.Join(out, "creator")
		file := filepath.Join(dir, "rec.flv")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		j := &Job{OutputDir: out}
		j.stats.OutputFile = file
		j.discardEmptyOutput()
		_, fileErr := os.Stat(file)
		_, dirErr := os.Stat(dir)
		if (fileErr == nil) != tc.kept || (dirErr == nil) != tc.kept || (j.Stats().OutputFile != "") != tc.kept {
			t.Errorf("body %q: file err %v, folder err %v, output %q; want kept=%v", tc.body, fileErr, dirErr, j.Stats().OutputFile, tc.kept)
		}
	}
}
