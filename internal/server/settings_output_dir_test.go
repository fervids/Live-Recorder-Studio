package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidOutputDirRejectsBroadFolders(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("user home dir unavailable")
	}
	home = filepath.Clean(home)
	vol := filepath.VolumeName(home)
	driveRoot := vol + string(filepath.Separator)
	usersRoot := filepath.Dir(home)

	rejected := []string{
		driveRoot,
		home,
		usersRoot,
		filepath.Join(home, "Videos"),
		filepath.Join(home, "Desktop"),
		filepath.Join(home, "Documents"),
		filepath.Join(home, "Downloads"),
		filepath.Join(home, "Music"),
		filepath.Join(home, "Pictures"),
		filepath.Join(home, "OneDrive"),
		filepath.Join(home, "OneDrive - Work"),
	}
	for _, dir := range rejected {
		if validOutputDir(dir) {
			t.Errorf("validOutputDir(%q) = true, want false", dir)
		}
	}

	accepted := []string{
		filepath.Join(home, "Videos", "TikTokRecorder"),
		t.TempDir(),
		filepath.Join(t.TempDir(), "recordings"),
	}
	for _, dir := range accepted {
		if !validOutputDir(dir) {
			t.Errorf("validOutputDir(%q) = false, want true", dir)
		}
	}

	// HTTP contract stays unchanged.
	ts := newTestServer(t)
	code, out, _ := call(t, ts, "PUT", "/api/settings", `{"output_dir":"`+filepath.ToSlash(filepath.Join(home, "Videos"))+`"}`)
	if code != 400 || out["error"] != "output_dir is not an acceptable directory" {
		t.Errorf("broad PUT = %d %v, want 400", code, out)
	}
	dedicated := filepath.Join(home, "Videos", "TikTokRecorder")
	code, out, _ = call(t, ts, "PUT", "/api/settings", `{"output_dir":"`+filepath.ToSlash(dedicated)+`"}`)
	if code != 200 {
		t.Errorf("dedicated PUT = %d %v, want 200", code, out)
	}
}
