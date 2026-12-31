package recordings

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// CompanionDir is the hidden folder, beside each recording, that holds the
// files the app makes for it: metadata, thumbnail, filmstrip and scrub proxy.
const CompanionDir = ".recorder-data"

// ChatSuffix names a recording's saved chat; ChatSpoolSuffix one still being captured.
const (
	ChatSuffix      = ".chat.jsonl"
	ChatSpoolSuffix = ".chat.part"
)

// maxScrubProxies bounds the seek copies kept across the library; each can be
// as big as its recording and is rebuilt on demand.
// shortcut: caps by count, switch to total size if three get too large.
const maxScrubProxies = 3

// CompanionPath returns where the app keeps recording's file with this suffix.
func CompanionPath(recording, suffix string) string {
	return filepath.Join(filepath.Dir(recording), CompanionDir, filepath.Base(withExt(recording, suffix)))
}

// ExistingCompanion is CompanionPath, or the file beside the recording when
// only that one exists (made by an older version and not moved yet).
func ExistingCompanion(recording, suffix string) string {
	path := CompanionPath(recording, suffix)
	if !lexistsPath(path) {
		if old := withExt(recording, suffix); lexistsPath(old) {
			return old
		}
	}
	return path
}

// EnsureCompanionDir creates recording's hidden companion folder.
func EnsureCompanionDir(recording string) error {
	dir := filepath.Join(filepath.Dir(recording), CompanionDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	hideDir(dir)
	return nil
}

// IsRawCapture reports whether path holds the raw FLV of a recording that was
// never converted, whatever its extension says.
func IsRawCapture(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 3)
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == "FLV"
}

// Tidy cleans up after older versions: it moves the app's files from beside
// each recording into CompanionDir, and removes empty failed captures,
// abandoned encodes and surplus scrub proxies.
func (l *Library) Tidy() {
	for _, entry := range l.List() {
		rec := entry.Path
		move := []string{FilmstripSuffix}
		// Same ownership rule as retention: a same-named .json/.jpg may be the user's.
		legacyName := strings.HasPrefix(entry.Name, "TK_") && !lexistsPath(withExt(rec, ".json"))
		if ReadSidecar(rec).File == entry.Name || legacyName {
			move = append(move, ".jpg", ".json")
		}
		for _, suffix := range move {
			old := withExt(rec, suffix)
			if st, err := os.Lstat(old); err != nil || !st.Mode().IsRegular() {
				continue
			}
			if EnsureCompanionDir(rec) == nil {
				_ = os.Rename(old, CompanionPath(rec, suffix))
			}
		}
		for _, suffix := range []string{LegacyScrubProxyV3Suffix, LegacyScrubProxyV2Suffix, LegacyScrubProxySuffix, LegacyFilmstripV2Suffix, LegacyFilmstripSuffix} {
			_ = os.Remove(withExt(rec, suffix))
		}
	}
	root := l.outputFolder()
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		age := time.Since(info.ModTime())
		name := strings.ToLower(d.Name())
		inCompanions := filepath.Base(filepath.Dir(p)) == CompanionDir
		emptyCapture := info.Size() == 0 && strings.HasSuffix(name, ".flv") && age > time.Hour && !pathEq(filepath.Dir(p), root)
		abandoned := inCompanions && strings.HasSuffix(name, scrubTempSuffix) && age > ScrubProxyTimeout
		outdated := inCompanions && strings.HasSuffix(name, LegacyScrubProxyV3Suffix)
		if (emptyCapture || abandoned || outdated || (inCompanions && strings.HasSuffix(name, ChatSpoolSuffix) && age > 24*time.Hour)) && os.Remove(p) == nil {
			l.removeEmptyDirs(p)
		}
		return nil
	})
	l.pruneScrubProxies()
}

// pruneScrubProxies walks the disk, not List, so it also finds proxies whose
// recording was deleted in Explorer.
func (l *Library) pruneScrubProxies() {
	type proxy struct {
		path string
		made time.Time
	}
	var found []proxy
	_ = filepath.WalkDir(l.outputFolder(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(filepath.Dir(p)) != CompanionDir || !strings.HasSuffix(d.Name(), ScrubProxySuffix) {
			return nil
		}
		if info, err := d.Info(); err == nil {
			found = append(found, proxy{p, info.ModTime()})
		}
		return nil
	})
	sort.Slice(found, func(i, j int) bool { return found[i].made.After(found[j].made) })
	for i := maxScrubProxies; i < len(found); i++ {
		_ = os.Remove(found[i].path)
	}
}

// removeEmptyDirs drops the companion folder and creator folder that held a
// removed file, if nothing is left in them. os.Remove refuses non-empty ones.
func (l *Library) removeEmptyDirs(removed string) {
	dir := filepath.Dir(removed)
	_ = os.Remove(filepath.Join(dir, CompanionDir))
	root := l.outputFolder()
	// A junction is not IsDir, so a creator folder linked elsewhere stays.
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() || pathEq(dir, root) || !isWithin(root, dir) {
		return
	}
	_ = os.Remove(dir)
}
