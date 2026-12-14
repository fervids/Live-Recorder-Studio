// Package paths mirrors src/gui/webapp/paths.py: per-user app-data locations.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const AppName = "TikTokLiveRecorder"
const DataDirEnv = "TIKTOK_RECORDER_DATA_DIR"

// AppDataDir returns the live app-data directory, honouring the
// TIKTOK_RECORDER_DATA_DIR override exactly like paths.py.
func AppDataDir() string {
	if override := strings.TrimSpace(os.Getenv(DataDirEnv)); override != "" {
		return expandUserAbs(override)
	}
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			home, _ := os.UserHomeDir()
			base = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(base, AppName)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", AppName)
}

func EnsureAppDataDir() string {
	dir := AppDataDir()
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// StateDBPath is the live embedded SQLite state database.
func StateDBPath() string { return filepath.Join(AppDataDir(), "gui_state.sqlite3") }

// AvatarCacheDir holds cached account avatar images (base64 text files).
func AvatarCacheDir() string {
	dir := filepath.Join(AppDataDir(), "avatar_cache")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// CookiesPath mirrors paths.cookies_path(): an explicit data-dir override
// always wins; otherwise a source-checkout cookie file stays in use.
// The Go build has no source tree beside the exe, so the legacy check looks
// under the working directory (repo root during development runs).
func CookiesPath() string {
	dataDir := AppDataDir()
	if strings.TrimSpace(os.Getenv(DataDirEnv)) != "" {
		return filepath.Join(dataDir, "cookies.json")
	}
	legacy := filepath.Join("src", "cookies.json")
	if fileExists(legacy) {
		return legacy
	}
	if matches, _ := filepath.Glob(filepath.Join("src", "cookies-*.json")); len(matches) > 0 {
		return legacy
	}
	return filepath.Join(dataDir, "cookies.json")
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// UserPath mirrors paths.user_path(): expand ~ and make absolute without
// resolving symlinks (preserving the spelling the user configured).
func UserPath(value string) string { return expandUserAbs(value) }

func expandUserAbs(value string) string {
	v := strings.TrimSpace(value)
	if v == "~" || strings.HasPrefix(v, "~/") || strings.HasPrefix(v, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			if v == "~" {
				v = home
			} else {
				v = filepath.Join(home, v[2:])
			}
		}
	}
	abs, err := filepath.Abs(v)
	if err != nil {
		return v
	}
	return abs
}

// ExeDir is the directory of the running executable (app-folder root for
// bundled-binary lookups), falling back to the working directory.
func ExeDir() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	wd, _ := os.Getwd()
	return wd
}
