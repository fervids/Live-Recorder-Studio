// Package recordings ports the recordings-library surface of
// src/gui/webapp/state.py (recordings, safe_recording_path,
// recording_metadata, create_recording_sidecar's thumbnail step,
// build_scrub_proxy, and the pending-delete helpers) plus the matching
// route shapes in src/gui/webapp/server.py.
//
// Deviations forced by the Go API contract (details at each call site):
//   - SafePath also rejects pending-delete files and final-component
//     symlinks; Python's safe_recording_path (state.py:3925) does neither
//     (callers/routes check separately, server.py:390-396).
//   - The legacy app-root scan base (Python ROOT, paths.py:41) is the
//     executable directory (paths.ExeDir), matching internal/server's
//     AppRoot fallback.
package recordings

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/fervids/Live-Recorder-Studio/internal/paths"
)

// Suffix constants mirroring state.py:564-575.
const (
	// ScrubProxySuffix is the cached short-GOP scrub proxy of a recording.
	// v3 preserves the recording's timestamps exactly; v2 and older proxies
	// were re-timed by the video-only re-encode and are ignored.
	ScrubProxySuffix          = ".scrub-v4.mp4"
	LegacyScrubProxyV3Suffix  = ".scrub-v3.mp4" // all-intra, several times the recording's size
	LegacyScrubProxyV2Suffix  = ".scrub-v2.mp4"
	LegacyScrubProxySuffix    = ".scrub.mp4" // state.py:567 (pre-v2, never served)
	PendingDeleteMarkerSuffix = ".deleting"  // state.py:575
)

// Entry mirrors one dict emitted by AppState.recordings() (state.py:3893).
// JSON keys and their semantics match Python exactly; notably Status is
// always "completed" (state.py:3898), MTime is float seconds since the epoch
// (state.py:3897) and Metadata is the raw .json sidecar dict or {}.
type Entry struct {
	Name      string          `json:"name"`
	Path      string          `json:"path"`
	Size      int64           `json:"size"`
	MTime     float64         `json:"mtime"`
	Status    string          `json:"status"`
	Extension string          `json:"extension"`
	Faststart bool            `json:"faststart"`
	Recording bool            `json:"recording,omitempty"`
	Metadata  json.RawMessage `json:"metadata"`
	Thumbnail string          `json:"thumbnail"`
	HasChat   bool            `json:"has_chat,omitempty"` // saved chat that can be exported
}

// Library is the recordings library. OutputDir is a func so callers can
// supply live settings; a nil/blank result falls back to the Python default
// ~/Videos/TikTokRecorder (state.py:431, output_folder at state.py:3914).
type Library struct {
	OutputDir func() string

	ffmpegPath string // guarded by mu; use SetFFmpegPath to update

	// appRootOverride is the legacy app-root scan base (Python ROOT).
	// Empty means paths.ExeDir(). Unexported: New() users get the default;
	// tests in this package set it to isolate the flat legacy scan.
	appRootOverride string

	mu      sync.Mutex
	pending map[string]struct{} // resolved paths queued for deferred delete (state.py:1305)

	fsCacheMu  sync.Mutex
	fsCache    map[string]faststartCacheEntry
	fsCacheSeq uint64

	imageMu   sync.Mutex
	imageJobs map[string]chan struct{} // per-cache-path single-flight
	imageSem  chan struct{}            // bounds concurrent ffmpeg image jobs
}

// New returns a Library reading its output directory from outputDir on every
// call and using ffmpegPath ("" means "ffmpeg") for ffprobe/ffmpeg work.
func New(outputDir func() string, ffmpegPath string) *Library {
	return &Library{
		OutputDir:  outputDir,
		ffmpegPath: ffmpegPath,
		pending:    map[string]struct{}{},
		fsCache:    map[string]faststartCacheEntry{},
		imageJobs:  map[string]chan struct{}{},
		imageSem:   make(chan struct{}, maxImageJobs),
	}
}

// SetFFmpegPath updates the ffmpeg path used by thumbnails, filmstrips and
// conversions. Settings changes can race with background handlers, so the
// field is guarded by mu.
func (l *Library) SetFFmpegPath(path string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.ffmpegPath = path
	l.mu.Unlock()
}

func (l *Library) ffmpegConfig() string {
	if l == nil {
		return "ffmpeg"
	}
	l.mu.Lock()
	path := l.ffmpegPath
	l.mu.Unlock()
	if strings.TrimSpace(path) != "" {
		return path
	}
	return "ffmpeg"
}

// outputFolder mirrors AppState.output_folder() (state.py:3914): the
// configured dir via user_path, defaulting to ~/Videos/TikTokRecorder.
func (l *Library) outputFolder() string {
	raw := ""
	if l != nil && l.OutputDir != nil {
		raw = l.OutputDir()
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			raw = filepath.Join(home, "Videos", "TikTokRecorder")
		} else {
			raw = filepath.Join("Videos", "TikTokRecorder")
		}
	}
	return paths.UserPath(raw)
}

// appRootDir is the resolved legacy app root (Python ROOT, paths.py:41).
func (l *Library) appRootDir() string {
	raw := ""
	if l != nil {
		raw = l.appRootOverride
	}
	if strings.TrimSpace(raw) == "" {
		raw = paths.ExeDir()
	}
	return resolvePath(paths.UserPath(raw))
}

// --- path helpers -----------------------------------------------------------

// resolvePath best-effort equivalent of Path.resolve(strict=False): resolves
// symlinks/junctions in the longest existing prefix, then appends the rest.
func resolvePath(p string) string { return resolvePathDepth(p, 0) }

func resolvePathDepth(p string, depth int) string {
	abs := filepath.Clean(p)
	if depth > 40 {
		return abs
	}
	// Component-wise walk: filepath.EvalSymlinks is unusable here because
	// on Windows it silently leaves junctions unresolved (and errors on
	// paths through them), while os.Readlink yields junction and symlink
	// targets alike. Each link found restarts resolution at its target
	// plus the remaining tail; nonexistent tails pass through verbatim.
	vol := filepath.VolumeName(abs)
	rest := abs[len(vol):]
	cur := vol
	if strings.HasPrefix(rest, string(filepath.Separator)) {
		cur = vol + string(filepath.Separator)
	}
	var comps []string
	for _, c := range strings.Split(rest, string(filepath.Separator)) {
		if c != "" && c != "." {
			comps = append(comps, c)
		}
	}
	for i, comp := range comps {
		next := filepath.Join(cur, comp)
		if target, err := os.Readlink(next); err == nil && target != "" {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(next), target)
			}
			parts := append([]string{target}, comps[i+1:]...)
			return resolvePathDepth(filepath.Join(parts...), depth+1)
		}
		cur = next
	}
	if cur == "" {
		return abs
	}
	return filepath.Clean(cur)
}

func foldPath(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func pathEq(a, b string) bool { return foldPath(a) == foldPath(b) }

// isWithin reports p == root or root is an ancestor of p — Python's
// `path == root or root in path.parents` (state.py:3931, 3943).
func isWithin(root, p string) bool {
	root = foldPath(root)
	p = foldPath(p)
	if p == root {
		return true
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// withExt mirrors Path.with_suffix: replace the final suffix of path.
func withExt(path, ext string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ext
}

// --- SafePath ---------------------------------------------------------------

// SafePath mirrors AppState.safe_recording_path (state.py:3925), returning
// the cleaned absolute path in the caller's spelling (paths.UserPath) when
// ok. Two task-mandated tightenings over Python: pending-delete files are
// rejected here (Python routes check is_pending_delete separately), and an
// existing path must be a regular, non-symlink file (Python only checks
// is_file when mustExist, and _safe_sidecar in server.py:390 rejects
// symlinks). mustExist=false on a missing in-tree path is accepted, exactly
// like Python (state.py:3953).
func (l *Library) SafePath(value string, mustExist bool) (string, bool) {
	if strings.ContainsRune(value, '\x00') {
		return "", false
	}
	path := paths.UserPath(value)
	root := l.outputFolder()
	appRoot := l.appRootDir()

	// Spelling containment (state.py:3930-3938), kept in caller form so
	// paths round-trip; canonicalisation below is only a security check.
	allowed := isWithin(root, path)
	if !allowed && pathEq(filepath.Dir(path), appRoot) {
		// Legacy app-root recordings: only actual videos count
		// (state.py:3935-3936).
		allowed = strings.EqualFold(filepath.Ext(path), ".mp4")
	}
	if !allowed {
		return "", false
	}

	// Symlink/junction escape check on canonical paths (state.py:3941-3952).
	canonical := resolvePath(path)
	canonicalOK := isWithin(resolvePath(root), canonical)
	if !canonicalOK {
		canonicalOK = pathEq(filepath.Dir(canonical), appRoot) &&
			strings.EqualFold(filepath.Ext(canonical), ".mp4")
	}
	if !canonicalOK {
		return "", false
	}

	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&fs.ModeSymlink != 0 {
			return "", false // final-component symlink/junction (best effort)
		}
		if !st.Mode().IsRegular() {
			return "", false
		}
	} else if mustExist {
		return "", false
	}
	// mustExist=false + missing: accepted (state.py:3953-3955) provided the
	// canonical parent check above passed.

	if l.IsPendingDelete(path) {
		return "", false
	}
	return path, true
}

// --- List -------------------------------------------------------------------

// List ports AppState.recordings() (state.py:3861): recursive *.mp4 scan of
// the output folder (per-creator subdirs) plus a flat *.mp4 scan of the
// legacy app root, excluding intermediates (*.tmp.mp4), scrub proxies,
// *.partial captures and pending-delete files, sorted by mtime descending.
func (l *Library) List() []Entry {
	folder := l.outputFolder()
	appRoot := l.appRootDir()

	type baseSpec struct {
		dir       string
		recursive bool
	}
	// Python iterates the set {folder, ROOT} and recurses only when
	// base == folder and base != ROOT (state.py:3871-3879).
	bases := []baseSpec{{dir: folder, recursive: true}}
	if pathEq(folder, appRoot) {
		bases[0].recursive = false
	} else {
		bases = append(bases, baseSpec{dir: appRoot, recursive: false})
	}

	entries := []Entry{}
	seen := map[string]struct{}{} // dedupe by resolved path (see note below)
	for _, base := range bases {
		if _, err := os.Stat(base.dir); err != nil {
			continue
		}
		var candidates []string
		if base.recursive {
			_ = filepath.WalkDir(base.dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					if d != nil && d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if d.IsDir() && d.Name() == CompanionDir {
					return filepath.SkipDir
				}
				if !d.IsDir() {
					candidates = append(candidates, p)
				}
				return nil
			})
		} else if des, err := os.ReadDir(base.dir); err == nil {
			for _, de := range des {
				if !de.IsDir() {
					candidates = append(candidates, filepath.Join(base.dir, de.Name()))
				}
			}
		}
		for _, p := range candidates {
			if entry, keep := l.listEntry(p, seen); keep {
				entries = append(entries, entry)
			}
		}
	}

	// Python: sorted(..., key=mtime, reverse=True) (state.py:3912). The
	// path tiebreak only makes Go's order deterministic.
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].MTime != entries[j].MTime {
			return entries[i].MTime > entries[j].MTime
		}
		return entries[i].Path < entries[j].Path
	})
	return entries
}

func (l *Library) listEntry(p string, seen map[string]struct{}) (Entry, bool) {
	name := filepath.Base(p)
	lower := strings.ToLower(name)
	// Python glob("*.mp4") matched case-insensitively on Windows
	// (state.py:3876); the suffix excludes mirror state.py:3884, extended
	// with .partial (a *.mp4.partial name never matches *.mp4, but a
	// *.partial.mp4 capture remnant must not list either).
	if !strings.HasSuffix(lower, ".mp4") ||
		strings.HasSuffix(lower, ".partial") ||
		strings.HasSuffix(lower, ".partial.mp4") ||
		strings.HasSuffix(lower, ".tmp.mp4") ||
		strings.HasSuffix(lower, ScrubProxySuffix) ||
		strings.HasSuffix(lower, LegacyScrubProxyV3Suffix) ||
		strings.HasSuffix(lower, LegacyScrubProxyV2Suffix) ||
		strings.HasSuffix(lower, LegacyScrubProxySuffix) {
		return Entry{}, false
	}
	// Pending-delete set membership (state.py:3887-3888) — marker or queue.
	if l.IsPendingDelete(p) {
		return Entry{}, false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return Entry{}, false
	}
	// Python keys the dict by str(p); when ROOT sits inside the output
	// folder the same file could appear twice under different spellings.
	// Resolved-key dedupe keeps one entry (deliberate, saner deviation).
	key := foldPath(resolvePath(p))
	if _, dup := seen[key]; dup {
		return Entry{}, false
	}
	seen[key] = struct{}{}

	entry := Entry{
		Name:      name,
		Path:      p,
		Size:      st.Size(),
		MTime:     float64(st.ModTime().UnixNano()) / 1e9,        // state.py:3897 st_mtime
		Status:    "completed",                                   // state.py:3898
		Extension: strings.ToLower(filepath.Ext(name)),           // state.py:3899
		Faststart: l.faststart(p, st),                            // state.py:3900
		Metadata:  readSidecarRaw(ExistingCompanion(p, ".json")), // state.py:3901
	}
	// Thumbnail URL only when the .jpg sidecar is a file (state.py:3902-3906).
	// Python uses quote(str(p)) (safe='/'); QueryEscape is the Go query form
	// and round-trips through any standard query parser.
	if tst, err := os.Stat(ExistingCompanion(p, ".jpg")); err == nil && !tst.IsDir() {
		entry.Thumbnail = "/api/recordings/thumb?path=" + url.QueryEscape(p)
	}
	if cst, err := os.Lstat(CompanionPath(p, ChatSuffix)); err == nil && cst.Mode().IsRegular() {
		entry.HasChat = true
	}
	return entry, true
}

const faststartCacheCap = 5000

type faststartCacheEntry struct {
	size  int64
	mtime int64
	value bool
	seq   uint64
}

// faststart caches isFaststart by cleaned path + size + modtime so repeated
// List calls do not reopen unchanged files.
func (l *Library) faststart(p string, st os.FileInfo) bool {
	key := foldPath(p)
	size, mtime := st.Size(), st.ModTime().UnixNano()
	l.fsCacheMu.Lock()
	if l.fsCache == nil {
		l.fsCache = map[string]faststartCacheEntry{}
	}
	if e, ok := l.fsCache[key]; ok && e.size == size && e.mtime == mtime {
		l.fsCacheMu.Unlock()
		return e.value
	}
	l.fsCacheMu.Unlock()

	value := isFaststart(p)

	l.fsCacheMu.Lock()
	if len(l.fsCache) >= faststartCacheCap {
		type item struct {
			key string
			seq uint64
		}
		oldest := make([]item, 0, len(l.fsCache))
		for k, e := range l.fsCache {
			oldest = append(oldest, item{k, e.seq})
		}
		sort.Slice(oldest, func(i, j int) bool { return oldest[i].seq < oldest[j].seq })
		for _, it := range oldest[:len(oldest)/5] {
			delete(l.fsCache, it.key)
		}
	}
	l.fsCacheSeq++
	l.fsCache[key] = faststartCacheEntry{size: size, mtime: mtime, value: value, seq: l.fsCacheSeq}
	l.fsCacheMu.Unlock()
	return value
}

// isFaststart mirrors AppState._is_faststart (state.py:3588): true when the
// MP4 moov box appears before mdat, scanning only box headers (8 MiB cap).
func isFaststart(path string) bool {
	fh, err := os.Open(path)
	if err != nil {
		return false
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return false
	}
	size := st.Size()
	var off int64
	for off+8 <= size && off < 8*1024*1024 {
		if _, err := fh.Seek(off, io.SeekStart); err != nil {
			return false
		}
		head := make([]byte, 8)
		if _, err := io.ReadFull(fh, head); err != nil {
			break
		}
		boxSize := int64(binary.BigEndian.Uint32(head[:4]))
		typ := string(head[4:8])
		if boxSize == 1 {
			ext := make([]byte, 8)
			if _, err := io.ReadFull(fh, ext); err != nil {
				break
			}
			boxSize = int64(binary.BigEndian.Uint64(ext))
		}
		if boxSize < 8 {
			break
		}
		if typ == "moov" {
			return true
		}
		if typ == "mdat" {
			return false
		}
		off += boxSize
	}
	return false
}
