package recordings

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CleanupRetention ports AppState.cleanup_retention (state.py:4336) with an
// explicit retention window: recordings older than retentionDays are
// deleted (file + provenance-proven sidecars + scrub proxies); 0 or
// negative days is a no-op returning (0, nil), like Python's days<=0.
//
// Python reads the active-recording set from app state; Library holds no
// such registry, so this entry point performs no active check (pending
// files are still skipped — List/SafePath hide them). Callers that know
// which recordings are live should use CleanupRetentionActive. The error
// return is reserved and currently always nil: per-file failures are
// skipped with the count unaffected, as in Python.
func (l *Library) CleanupRetention(retentionDays int) (int, error) {
	return l.CleanupRetentionActive(retentionDays, nil)
}

// CleanupRetentionActive is CleanupRetention with an active predicate
// (nil means nothing is active). Active paths are skipped both during the
// scan and again immediately before unlinking (the TOCTOU recheck at
// state.py:4379). A recording whose delete lands in the pending queue
// still counts as deleted, matching Python's unconditional increment.
func (l *Library) CleanupRetentionActive(retentionDays int, isActive func(string) bool) (int, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	cutoff := float64(time.Now().Unix()) - float64(retentionDays)*86400
	outputRoot := resolvePath(l.outputFolder())
	appRoot := resolvePath(l.appRootDir())
	deleted := 0
	for _, rec := range l.List() {
		path, ok := l.SafePath(rec.Path, true)
		if !ok || !strings.EqualFold(filepath.Ext(path), ".mp4") {
			continue
		}
		canonical := resolvePath(path)
		// Retention may only remove app-generated recordings: anything
		// under the output folder, or a TK_-prefixed legacy app-root
		// recording (state.py:4360-4363).
		inOutput := isWithin(outputRoot, canonical)
		legacyRecorder := pathEq(filepath.Dir(canonical), appRoot) &&
			strings.HasPrefix(filepath.Base(canonical), "TK_")
		if !inOutput && !legacyRecorder {
			continue
		}
		if strings.HasSuffix(strings.ToLower(filepath.Base(path)), ".tmp.mp4") {
			continue
		}
		if isActive != nil && isActive(path) {
			continue
		}
		sidecar := ReadSidecar(path)
		// Only a sidecar that actually describes this recording may
		// supply its age or authorize .json/.jpg removal
		// (state.py:4366-4373, 4382-4384).
		validSidecar := sidecar.File == filepath.Base(path)
		if inOutput {
			// Retention may own creator subfolders and app-named TK_ files,
			// but a loose unproven MP4 directly in the output root may be
			// unrelated user media — never delete it.
			rel, err := filepath.Rel(outputRoot, canonical)
			if err == nil && filepath.Dir(rel) == "." &&
				!validSidecar && !strings.HasPrefix(strings.ToLower(filepath.Base(canonical)), "tk_") {
				continue
			}
		}
		age := recordingAge(path, rec.MTime, sidecar, validSidecar)
		if age <= 0 || age >= cutoff {
			continue // unknown age: never guess and delete user media
		}
		if isActive != nil && isActive(path) {
			continue
		}
		var sidecarArg *Sidecar
		if validSidecar {
			s := sidecar
			sidecarArg = &s
		} else {
			sidecarArg = &Sidecar{}
		}
		l.deleteRecordingFile(path, sidecarArg, 750*time.Millisecond)
		deleted++
	}
	return deleted, nil
}

// recordingAge mirrors _recording_age (state.py:4310): a plausible valid
// sidecar recorded_at wins; otherwise the listing mtime; otherwise the
// file's mtime; 0 when nothing trustworthy exists.
func recordingAge(path string, listedMTime float64, sidecar Sidecar, valid bool) float64 {
	if valid {
		if at, ok := plausibleRecordedAt(sidecar.RecordedAt); ok {
			return at
		}
	}
	if listedMTime > 0 && !math.IsNaN(listedMTime) && !math.IsInf(listedMTime, 0) {
		return listedMTime
	}
	if st, err := os.Stat(path); err == nil {
		return float64(st.ModTime().UnixNano()) / 1e9
	}
	return 0
}

// plausibleRecordedAt applies _recording_age's sanity window
// (state.py:4319-4327): positive, not pre-1980 (315532800), not more than
// five minutes in the future. (Python also rejects booleans; a JSON bool
// cannot unmarshal into Go's float64 field, so it reads as 0 = implausible.)
func plausibleRecordedAt(v float64) (float64, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	now := float64(time.Now().Unix())
	if v <= 0 || v < 315532800.0 || v > now+300.0 {
		return 0, false
	}
	return v, true
}
