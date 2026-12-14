package state

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
)

// resolveFFmpeg mirrors utils.ffmpeg.resolve_ffmpeg (simplified candidate
// list: PATH, then beside the executable / its _internal folder — the
// Phase 5 packaging step owns the full standard-location search).
func resolveFFmpeg(configured string) string {
	raw := strings.TrimSpace(configured)
	if raw == "" {
		raw = "ffmpeg"
	}
	if isExplicitPath(raw) {
		return raw
	}
	if found, err := osexec.LookPath(raw); err == nil {
		return found
	}
	if !isDefaultFFmpegName(raw) {
		return raw
	}
	for _, candidate := range bundledFFmpegCandidates() {
		if fileExists(candidate) {
			return candidate
		}
	}
	return raw
}

func isExplicitPath(raw string) bool {
	return strings.Contains(raw, "/") || strings.Contains(raw, "\\") || filepath.IsAbs(raw)
}

func isDefaultFFmpegName(raw string) bool {
	switch strings.ToLower(raw) {
	case "ffmpeg", "ffmpeg.exe":
		return true
	}
	return false
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func bundledFFmpegCandidates() []string {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	dir := filepath.Dir(exe)
	return []string{
		filepath.Join(dir, "ffmpeg.exe"),
		filepath.Join(dir, "_internal", "ffmpeg.exe"),
		filepath.Join(dir, "ffmpeg"),
		filepath.Join(dir, "_internal", "ffmpeg"),
	}
}

// ffmpegAvailable mirrors is_ffmpeg_available (launchability approximated by
// resolvability in Phase 1; the Python version also only checks existence /
// PATH, not a probe run).
func ffmpegAvailable(configured string) bool {
	raw := strings.TrimSpace(configured)
	if raw == "" {
		raw = "ffmpeg"
	}
	if isExplicitPath(raw) {
		st, err := os.Stat(raw)
		return err == nil && !st.IsDir()
	}
	if _, err := osexec.LookPath(raw); err == nil {
		return true
	}
	if isDefaultFFmpegName(raw) {
		for _, candidate := range bundledFFmpegCandidates() {
			if fileExists(candidate) {
				return true
			}
		}
	}
	return false
}
