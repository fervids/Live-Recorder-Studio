package server

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/rangefile"
	"github.com/fervids/Live-Recorder-Studio/internal/eulerchat"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
)

// Phase 3 recordings routes (mirror server.py recordings handlers).

func (s *Server) recordingsLib() *recordings.Library {
	return s.State.RecordingsLibrary()
}

// recordingEntries lists recordings and flags files an active capture job is
// still writing so the UI can lock them behind a "Recording" status.
func (s *Server) recordingEntries() []recordings.Entry {
	entries := s.recordingsLib().List()
	if entries == nil {
		entries = []recordings.Entry{}
	}
	// Snapshot active paths once (same keys as isActiveRecording) rather than
	// rebuilding the map for every entry.
	var active map[string]bool
	if s.ActiveRecordingPaths != nil {
		active = s.ActiveRecordingPaths()
	} else {
		active = s.State.ActiveRecordingPaths()
	}
	for i := range entries {
		entries[i].Recording = active[resolvePathForCompare(entries[i].Path)]
	}
	return entries
}

func (s *Server) recordingsListHandler(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, r, 200, map[string]any{"recordings": s.recordingEntries()})
}

func (s *Server) recordingThumbHandler(w http.ResponseWriter, r *http.Request) {
	lib := s.recordingsLib()
	rec, ok := lib.SafePath(r.URL.Query().Get("path"), true)
	if !ok {
		s.writeError(w, r, "Thumbnail not found", 404)
		return
	}
	if s.isActiveRecording(rec) {
		s.writeError(w, r, "Recording is currently in progress", 409)
		return
	}
	data, ok := lib.ThumbnailJPEG(rec)
	if !ok {
		s.writeError(w, r, "Thumbnail not found", 404)
		return
	}
	s.writeBytes(w, r, 200, data, "image/jpeg", nil)
}

func (s *Server) recordingFilmstripHandler(w http.ResponseWriter, r *http.Request) {
	lib := s.recordingsLib()
	rec, ok := lib.SafePath(r.URL.Query().Get("path"), true)
	if !ok {
		s.writeError(w, r, "Filmstrip not found", 404)
		return
	}
	if s.isActiveRecording(rec) {
		s.writeError(w, r, "Recording is currently in progress", 409)
		return
	}
	data, ok := lib.FilmstripJPEG(rec)
	if !ok {
		s.writeError(w, r, "Filmstrip not found", 404)
		return
	}
	s.writeBytes(w, r, 200, data, "image/jpeg", nil)
}

func (s *Server) recordingMetadataHandler(w http.ResponseWriter, r *http.Request) {
	lib := s.recordingsLib()
	rec, ok := lib.SafePath(r.URL.Query().Get("path"), true)
	if !ok {
		s.writeError(w, r, "File not found", 404)
		return
	}
	s.writeJSON(w, r, 200, lib.Metadata(rec))
}

func (s *Server) recordingChatHandler(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.recordingsLib().SafePath(r.URL.Query().Get("path"), true)
	if !ok {
		s.writeError(w, r, "File not found", 404)
		return
	}
	messages := []eulerchat.Message{}
	chat := recordings.CompanionPath(rec, recordings.ChatSuffix)
	if !isSymlink(chat) {
		if saved, err := eulerchat.Read(chat); err == nil {
			messages = saved
		}
	}
	s.writeJSON(w, r, 200, map[string]any{"messages": messages})
}

func isMP4Path(p string) bool {
	return strings.EqualFold(filepath.Ext(p), ".mp4")
}

func (s *Server) recordingFileHandler(w http.ResponseWriter, r *http.Request) {
	lib := s.recordingsLib()
	rec, ok := lib.SafePath(r.URL.Query().Get("path"), true)
	if !ok || !isMP4Path(rec) {
		s.writeError(w, r, "File not found", 404)
		return
	}
	st, err := os.Stat(rec)
	if err != nil {
		s.writeError(w, r, "Unable to read recording", 500)
		return
	}
	ctype := mime.TypeByExtension(filepath.Ext(rec))
	if ctype == "" {
		ctype = "video/mp4"
	}
	if err := rangefile.Serve(w, r, rec, st.Size(), ctype); err != nil {
		s.writeError(w, r, "Unable to read recording", 500)
	}
}

func (s *Server) scrubProxyGetHandler(w http.ResponseWriter, r *http.Request) {
	lib := s.recordingsLib()
	rec, ok := lib.SafePath(r.URL.Query().Get("path"), true)
	if !ok || !isMP4Path(rec) {
		s.writeError(w, r, "File not found", 404)
		return
	}
	proxy := recordings.ScrubProxyPath(rec)
	if isSymlink(proxy) || !lib.ScrubProxyReady(rec) {
		s.writeError(w, r, "Smooth scrub preview is not ready", 404)
		return
	}
	st, err := os.Stat(proxy)
	if err != nil {
		s.writeError(w, r, "Unable to read scrub preview", 500)
		return
	}
	if err := rangefile.Serve(w, r, proxy, st.Size(), "video/mp4"); err != nil {
		s.writeError(w, r, "Unable to read scrub preview", 500)
	}
}

func (s *Server) scrubProxyPostHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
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
	proxy := recordings.ScrubProxyPath(rec)
	if !isSymlink(proxy) && lib.ScrubProxyReady(rec) {
		s.writeJSON(w, r, 200, map[string]any{"ready": true})
		return
	}
	st, err := os.Stat(rec)
	if err != nil {
		s.writeError(w, r, "File not found", 404)
		return
	}
	key := fmt.Sprintf("scrub-proxy:%s|%d|%d", rec, st.ModTime().UnixNano(), st.Size())
	snap, token, _ := s.submitHeavy(key, func() map[string]any {
		ready := lib.EnsureScrubProxy(context.Background(), rec) == nil
		var errVal any
		status := "done"
		if !ready {
			errVal = "Could not prepare scrub preview"
			status = "error"
		}
		return map[string]any{"ready": ready, "error": errVal, "status": status}
	})
	statusStr, _ := snap["status"].(string)
	s.writeJSON(w, r, 202, map[string]any{"ready": false, "job": token, "status": statusStr})
}

func (s *Server) heavyJobHandler(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("id")
	snap, ok := s.heavySnapshot(token)
	if token == "" || !ok {
		s.writeError(w, r, "Job not found", 404)
		return
	}
	s.writeJSON(w, r, 200, map[string]any{"job": snap})
}

func isSymlink(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}
