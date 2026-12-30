package server

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/fervids/Live-Recorder-Studio/internal/naming"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
	"github.com/fervids/Live-Recorder-Studio/internal/videoedit"
)

// Recordings mutation routes: delete / optimize / optimize-all / repair /
// trim / video-job / retention / backup / reveal / play / open-folder
// (mirror server.py handlers).

func (s *Server) isActiveRecording(p string) bool {
	if s.ActiveRecordingPaths != nil {
		return s.ActiveRecordingPaths()[resolvePathForCompare(p)]
	}
	return s.State.IsActiveRecordingPath(p)
}

func (s *Server) recordingDeleteHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	lib := s.recordingsLib()
	pVal, _ := data["path"].(string)
	rec, ok := lib.SafePath(pVal, true)
	if !ok || !isMP4Path(rec) {
		s.writeError(w, r, "File not found", 404)
		return
	}
	if s.isActiveRecording(rec) {
		s.writeError(w, r, "Recording is currently in progress", 409)
		return
	}
	if s.isActiveRecording(rec) {
		s.writeError(w, r, "Recording is currently in progress", 409)
		return
	}
	result, err := lib.Delete(rec, func(p string) bool { return s.isActiveRecording(p) })
	if err != nil {
		s.writeError(w, r, "Could not delete recording", 503)
		return
	}
	switch result {
	case recordings.Pending:
		s.State.Log("warn", fmt.Sprintf("%s is still in use by another program; deletion will finish automatically.", filepath.Base(rec)))
		s.writeJSON(w, r, 200, map[string]any{"ok": true, "pending": true})
	case recordings.Deleted:
		s.State.Log("info", fmt.Sprintf("Deleted %s", filepath.Base(rec)))
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case recordings.Active:
		s.writeError(w, r, "Recording is currently in progress", 409)
	default:
		s.writeError(w, r, "File not found", 404)
	}
}

func (s *Server) ffmpegSetting() string {
	if v := s.State.SettingString("ffmpeg_path"); v != "" {
		return v
	}
	return "ffmpeg"
}

var (
	optimizeMu       sync.Mutex
	optimizeInflight = map[string]chan struct{}{}
)

// claimOptimize gives one recording exclusively to a faststart remux across
// single-file and optimize-all handlers. wait=true lets a single-file request
// wait for an already-running optimize-all on the same path.
func claimOptimize(path string, wait bool) (func(), bool) {
	key := resolvePathForCompare(path)
	deadline := time.Now().Add(10 * time.Second)
	for {
		optimizeMu.Lock()
		if ch, busy := optimizeInflight[key]; busy {
			optimizeMu.Unlock()
			if !wait || !time.Now().Before(deadline) {
				return nil, false
			}
			select {
			case <-ch:
			case <-time.After(time.Until(deadline)):
				return nil, false
			}
			continue
		}
		done := make(chan struct{})
		optimizeInflight[key] = done
		optimizeMu.Unlock()
		return func() {
			optimizeMu.Lock()
			delete(optimizeInflight, key)
			close(done)
			optimizeMu.Unlock()
		}, true
	}
}

func (s *Server) recordingOptimizeHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	lib := s.recordingsLib()
	pVal, _ := data["path"].(string)
	rec, ok := lib.SafePath(pVal, true)
	if !ok || !isMP4Path(rec) {
		s.writeError(w, r, "File not found", 404)
		return
	}
	if s.isActiveRecording(rec) {
		s.writeError(w, r, "Recording is currently in progress", 409)
		return
	}
	if lib.IsPendingDelete(rec) {
		s.writeError(w, r, "Recording is being deleted", 409)
		return
	}
	ffmpegPath := s.ffmpegSetting()
	snap, token, _ := s.submitHeavy("optimize:"+rec, func() map[string]any {
		if s.isActiveRecording(rec) {
			return map[string]any{"ok": false, "status": "error", "error": "Recording is currently in progress"}
		}
		release, claimed := claimOptimize(rec, true)
		if !claimed {
			return map[string]any{"ok": false, "status": "error", "error": "Recording is being optimized"}
		}
		defer release()
		if err := videoedit.Optimize(context.Background(), ffmpegPath, rec); err != nil {
			return map[string]any{
				"ok": false, "status": "error",
				"error": "Optimize failed: " + s.scrubText(err.Error()),
			}
		}
		return map[string]any{"ok": true, "status": "done"}
	})
	statusStr, _ := snap["status"].(string)
	s.writeJSON(w, r, 202, map[string]any{"ok": true, "status": statusStr, "job": token})
}

func (s *Server) recordingOptimizeAllHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	lib := s.recordingsLib()
	ffmpegPath := s.ffmpegSetting()
	snap, token, _ := s.submitHeavy("optimize-all", func() map[string]any {
		fixed := 0
		skippedActive := []string{}
		failed := []string{}
		entries := lib.List()
		for _, e := range entries {
			rawPath := e.Path
			if e.Faststart {
				continue
			}
			rec, ok := lib.SafePath(rawPath, true)
			if !ok || !isMP4Path(rec) {
				failed = append(failed, rawPath)
				continue
			}
			if s.isActiveRecording(rec) {
				skippedActive = append(skippedActive, rec)
				continue
			}
			release, claimed := claimOptimize(rec, false)
			if !claimed {
				skippedActive = append(skippedActive, rec)
				continue
			}
			err := videoedit.Optimize(context.Background(), ffmpegPath, rec)
			release()
			if err == nil {
				fixed++
			} else {
				failed = append(failed, rec)
				s.State.Log("error", s.scrubText(fmt.Sprintf("Could not optimize %s: %s", filepath.Base(rec), err.Error())))
			}
		}
		if len(skippedActive) > 0 || len(failed) > 0 {
			msg := "One or more recordings could not be optimized"
			if len(skippedActive) > 0 && len(failed) == 0 {
				msg = "One or more recordings are currently in progress"
			}
			return map[string]any{
				"ok": false, "deleted": 0, "fixed": fixed, "status": "error",
				"error": msg, "skipped_active": skippedActive, "failed": failed,
			}
		}
		if fixed > 0 {
			s.State.Broadcast("recordings", map[string]any{})
		}
		return map[string]any{"ok": true, "deleted": 0, "fixed": fixed, "status": "done"}
	})
	statusStr, _ := snap["status"].(string)
	s.writeJSON(w, r, 202, map[string]any{"ok": true, "status": statusStr, "job": token})
}

func (s *Server) recordingRepairHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	lib := s.recordingsLib()
	pVal, _ := data["path"].(string)
	rec, ok := lib.SafePath(pVal, true)
	if !ok || !isMP4Path(rec) {
		s.writeError(w, r, "File not found", 404)
		return
	}
	if s.isActiveRecording(rec) {
		s.writeError(w, r, "Recording is currently in progress", 409)
		return
	}
	if lib.IsPendingDelete(rec) {
		s.writeError(w, r, "Recording is being deleted", 409)
		return
	}
	ffmpegPath := s.ffmpegSetting()
	snap, token, _ := s.submitHeavy("repair:"+rec, func() map[string]any {
		if s.isActiveRecording(rec) {
			return map[string]any{"ok": false, "status": "error", "error": "Recording is currently in progress"}
		}
		release, claimed := claimOptimize(rec, true)
		if !claimed {
			return map[string]any{"ok": false, "status": "error", "error": "Recording is being optimized"}
		}
		defer release()
		if _, err := videoedit.Repair(context.Background(), ffmpegPath, rec); err != nil {
			return map[string]any{
				"ok": false, "status": "error",
				"error": "Repair failed: " + s.scrubText(err.Error()),
			}
		}
		return map[string]any{"ok": true, "status": "done"}
	})
	statusStr, _ := snap["status"].(string)
	s.writeJSON(w, r, 202, map[string]any{"ok": true, "status": statusStr, "job": token})
}

// --- trim ----------------------------------------------------------------------

// trimHeavyKey distinguishes concurrent trims of the same source by range,
// mode and output; identical requests still coalesce via submitHeavy dedupe.
func trimHeavyKey(source string, start, end float64, mode, outputPath, outputName string) string {
	return fmt.Sprintf("trim:%s|%.6f|%.6f|%s|%s|%s", source, start, end, mode, outputPath, outputName)
}

// maxVideoName fits a full-length recording name plus its clip suffix.
const maxVideoName = naming.MaxStem + 30

var videoStrippedExts = []string{".mov", ".avi", ".mkv", ".webm", ".flv", ".m4v", ".wmv", ".mpg", ".mpeg", ".ts", ".3gp"}

func videoNumber(v any, field string) (float64, *requestError) {
	switch t := v.(type) {
	case bool:
		return 0, errf(400, "%s must be a number", field)
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return 0, errf(400, "%s must be a finite number", field)
		}
		return t, nil
	case nil:
		return 0, errf(400, "%s must be a number", field)
	}
	return 0, errf(400, "%s must be a number", field)
}

func videoDuration(raw any) (float64, bool) {
	// Mirror _video_duration over a probe dict.
	switch t := raw.(type) {
	case map[string]any:
		return videoDuration(t["duration"])
	case float64:
		if !math.IsNaN(t) && !math.IsInf(t, 0) && t > 0 {
			return t, true
		}
	}
	return 0, false
}

func videoOutputName(raw any, source string) (string, *requestError) {
	var stem string
	if raw == nil {
		stem = naming.ClipStem(strings.TrimSuffix(filepath.Base(source), filepath.Ext(source)))
	} else {
		str, isStr := raw.(string)
		if !isStr {
			return "", errf(400, "name must be a string")
		}
		stem = strings.TrimSpace(str)
		if stem == "" {
			return "", errf(400, "name must not be empty")
		}
		if len(utf16.Encode([]rune(stem))) > maxVideoName {
			return "", errf(400, "name must be at most %d characters", maxVideoName)
		}
		if !naming.ValidStem(stem) {
			return "", errf(400, "name contains characters that are not allowed in file names")
		}
		if strings.HasPrefix(stem, ".") {
			return "", errf(400, "name must not start with a dot")
		}
		if !strings.HasSuffix(strings.ToLower(stem), ".mp4") {
			lower := strings.ToLower(stem)
			for _, ext := range videoStrippedExts {
				if strings.HasSuffix(lower, ext) {
					stem = stem[:strings.LastIndex(stem, ".")]
					break
				}
			}
			stem = strings.TrimRight(stem, ".")
			if stem == "" {
				return "", errf(400, "name must not be empty")
			}
		}
	}
	name := stem + ".mp4"
	if strings.HasSuffix(strings.ToLower(stem), ".mp4") {
		name = stem[:len(stem)-4] + ".mp4"
	}
	if strings.EqualFold(name, filepath.Base(source)) {
		return "", errf(400, "name must differ from the source recording")
	}
	return name, nil
}

func videoOutputPath(folder, name string) (string, string, *requestError) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
		return "", "", errf(400, "Output name must not contain path separators")
	}
	if !strings.HasSuffix(strings.ToLower(name), ".mp4") {
		return "", "", errf(400, "Output name must end in .mp4")
	}
	stem := name[:len(name)-4]
	folderResolved := resolvePathForCompare(folder)
	resolve := func(p string) string { return resolvePathForCompare(p) }
	for index := 1; index <= 99; index++ {
		candidate := stem + ".mp4"
		if index > 1 {
			candidate = fmt.Sprintf("%s-%d.mp4", stem, index)
		}
		path := filepath.Join(folder, candidate)
		resolved := resolve(path)
		parentResolved := resolve(filepath.Dir(path))
		if !isWithinResolved(resolved, folderResolved) || !isWithinResolved(parentResolved, folderResolved) {
			return "", "", errf(400, "Output path escapes the output folder")
		}
		conflict := false
		for _, sib := range []string{path, withExtPath(path, ".json"), withExtPath(path, ".jpg")} {
			if _, err := os.Lstat(sib); err == nil {
				if isSymlink(sib) {
					return "", "", errf(400, "Output name conflicts with a symlink")
				}
				if sib == path {
					conflict = true
				}
			}
		}
		if conflict {
			continue
		}
		return path, candidate, nil
	}
	return "", "", errf(400, "Could not find a free output name")
}

func withExtPath(p, ext string) string {
	return strings.TrimSuffix(p, filepath.Ext(p)) + ext
}

func resolvePathForCompare(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	// EvalSymlinks fails for paths that do not exist yet (trim candidates
	// usually do not), while the folder beside them resolves fine. On
	// runners where a parent is a junction or differs in case, comparing
	// resolved-folder against unresolved-candidate then looks like an
	// escape. Resolve the longest existing prefix and rejoin the rest.
	rest := []string{}
	cur := abs
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, rest...)
			out := filepath.Join(parts...)
			// EvalSymlinks may return a \\?\ extended-length prefix.
			out = strings.TrimPrefix(out, `\\?\`)
			return out
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

func isWithinResolved(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// clipFolder keeps a clip in its creator's folder: beside the source, or, when
// the source sits loose in the output root or the legacy app folder, in the
// folder of the creator named by its sidecar or legacy file name.
func clipFolder(root, source string) string {
	rootResolved := resolvePathForCompare(root)
	dir := filepath.Dir(source)
	dirResolved := resolvePathForCompare(dir)
	if isWithinResolved(dirResolved, rootResolved) {
		if rel, err := filepath.Rel(rootResolved, dirResolved); err == nil && rel != "." {
			return dir
		}
	}
	creator := recordings.ReadSidecar(source).Username
	if creator == "" {
		creator = naming.LegacyCreator(filepath.Base(source))
	}
	safe, err := naming.CreatorFolder(creator)
	if err != nil {
		return root
	}
	folder := filepath.Join(root, safe)
	// The creator folder may be a junction leading elsewhere.
	if !isWithinResolved(resolvePathForCompare(folder), rootResolved) {
		return root
	}
	return folder
}

func (s *Server) trimHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	lib := s.recordingsLib()
	rawPath, isStr := data["path"].(string)
	if !isStr {
		s.writeError(w, r, "File not found", 404)
		return
	}
	source, ok := lib.SafePath(rawPath, true)
	if !ok || !isMP4Path(source) {
		s.writeError(w, r, "File not found", 404)
		return
	}
	if s.isActiveRecording(source) {
		s.writeError(w, r, "Recording is currently in progress", 409)
		return
	}
	if lib.IsPendingDelete(source) {
		s.writeError(w, r, "Recording is being deleted", 409)
		return
	}
	startSec, nerr := videoNumber(data["start"], "start")
	if nerr != nil {
		s.fail(w, r, nerr)
		return
	}
	endSec, nerr := videoNumber(data["end"], "end")
	if nerr != nil {
		s.fail(w, r, nerr)
		return
	}
	if startSec < 0 || endSec <= startSec {
		s.writeError(w, r, "start and end must satisfy 0 <= start < end", 400)
		return
	}
	mode := "precise"
	if v, present := data["mode"]; present {
		ms, _ := v.(string)
		mode = ms
	}
	if mode != "precise" && mode != "fast" {
		s.writeError(w, r, "mode must be precise or fast", 400)
		return
	}
	name, nameErr := videoOutputName(data["name"], source)
	if nameErr != nil {
		s.fail(w, r, nameErr)
		return
	}
	ffmpegPath := s.ffmpegSetting()
	if probe, perr := videoedit.Probe(source, ffmpegPath); perr == nil {
		if dur, has := videoDuration(probe.Duration); has {
			if startSec >= dur {
				s.writeError(w, r, "start is beyond the end of the recording", 400)
				return
			}
			if endSec > dur+1.0 {
				s.writeError(w, r, "end is beyond the end of the recording", 400)
				return
			}
			if endSec > dur {
				endSec = dur
			}
		}
	}
	if endSec-startSec < 0.1 {
		s.writeError(w, r, "Clip must be at least 0.1 seconds long", 400)
		return
	}
	folder := clipFolder(s.State.OutputFolder(), source)
	_ = os.MkdirAll(folder, 0o755)
	outputPath, outputName, pathErr := videoOutputPath(folder, name)
	if pathErr != nil {
		s.fail(w, r, pathErr)
		return
	}
	s.State.Log("info", fmt.Sprintf("Trimming %s [%.2fs → %.2fs] to %s (%s mode).",
		filepath.Base(source), startSec, endSec, outputName, mode))

	key := trimHeavyKey(source, startSec, endSec, mode, outputPath, outputName)
	snap, token, _ := s.submitHeavy(key, func() map[string]any {
		if s.isActiveRecording(source) {
			return map[string]any{"status": "error", "error": "Recording is currently in progress"}
		}
		doneCh := make(chan struct{}, 1)
		onComplete := func(job *videoedit.Job) {
			pub := job.Public()
			finished := pub["status"] == "done"
			label, _ := pub["output_name"].(string)
			if label == "" {
				label = "clip"
			}
			message, _ := pub["message"].(string)
			level := "error"
			if finished {
				level = "success"
			}
			s.State.Log(level, s.scrubText(fmt.Sprintf("Trim %s: %s", label, message)))
			s.State.Broadcast("recordings", map[string]any{})
			select {
			case doneCh <- struct{}{}:
			default:
			}
		}
		job, err := s.trimManager.Start(source, outputPath, outputName, startSec, endSec, mode, ffmpegPath, onComplete)
		if err != nil {
			return map[string]any{"status": "error", "error": err.Error()}
		}
		snapshot := func() map[string]any {
			pub := job.Public()
			return map[string]any{
				"status": pub["status"], "error": pub["error"],
				"job": pub, "path": outputPath, "name": outputName,
			}
		}
		// The UI needs the job id now to show progress, not when it is over.
		s.publishHeavy(key, snapshot())
		select {
		case <-doneCh:
		case <-time.After(7200 * time.Second):
		}
		return snapshot()
	})

	// Short poll for the job id to be published (mirror Python).
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if snap["job"] != nil || snap["status"] == "error" {
			break
		}
		time.Sleep(20 * time.Millisecond)
		if fresh, ok := s.heavySnapshot(token); ok {
			snap = fresh
		}
	}
	if jobMap, ok := snap["job"].(map[string]any); ok && jobMap != nil {
		pathOut := outputPath
		if v, ok := snap["path"].(string); ok && v != "" {
			pathOut = v
		}
		nameOut := outputName
		if v, ok := snap["name"].(string); ok && v != "" {
			nameOut = v
		}
		s.writeJSON(w, r, 202, map[string]any{
			"job": jobMap, "path": pathOut, "name": nameOut, "status": "accepted", "token": token,
		})
		return
	}
	if snap["status"] == "error" {
		msg, _ := snap["error"].(string)
		if msg == "" {
			msg = "Trim failed"
		}
		s.writeError(w, r, msg, 400)
		return
	}
	s.writeJSON(w, r, 202, map[string]any{"status": "queued", "token": token})
}

func (s *Server) videoJobHandler(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	job := s.trimManager.Get(id)
	if job == nil {
		s.writeError(w, r, "Job not found", 404)
		return
	}
	s.writeJSON(w, r, 200, map[string]any{"job": job.Public()})
}

// --- retention / backup / reveal / play / open-folder ---------------------------

func (s *Server) retentionHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	deleted := s.State.CleanupRetention()
	s.writeJSON(w, r, 200, map[string]any{"deleted": deleted})
}

func (s *Server) backupHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	if _, rerr := ctx.bodyObject(); rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	backup := filepath.Join(s.State.OutputFolder(), "tiktok-recorder-backup.json")
	_ = os.MkdirAll(filepath.Dir(backup), 0o755)
	meta, err := s.State.AtomicBackup(backup)
	if err != nil {
		s.State.Log("error", s.scrubText("Backup failed: "+err.Error()))
		s.writeError(w, r, "Backup failed", 500)
		return
	}
	out := map[string]any{"path": backup}
	for k, v := range meta {
		out[k] = v
	}
	s.writeJSON(w, r, 200, out)
}

func (s *Server) recordingRevealHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	lib := s.recordingsLib()
	pVal, _ := data["path"].(string)
	rec, ok := lib.SafePath(pVal, true)
	if !ok || !isMP4Path(rec) {
		s.writeError(w, r, "File not found", 404)
		return
	}
	revealInFolder(rec)
	s.writeJSON(w, r, 200, map[string]any{"ok": true})
}

func (s *Server) recordingPlayHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	lib := s.recordingsLib()
	pVal, _ := data["path"].(string)
	rec, ok := lib.SafePath(pVal, true)
	if !ok || !isMP4Path(rec) {
		s.writeError(w, r, "File not found", 404)
		return
	}
	openPathDefault(rec)
	s.writeJSON(w, r, 200, map[string]any{"ok": true})
}

func (s *Server) openFolderHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	if _, rerr := ctx.bodyObject(); rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	folder := s.State.OutputFolder()
	_ = os.MkdirAll(folder, 0o755)
	openPathDefault(folder)
	s.writeJSON(w, r, 200, map[string]any{"ok": true})
}
