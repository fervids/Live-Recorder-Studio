package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/cookiehelper"
)

// Cookie import + profile CRUD handlers (mirror server.py cookie routes).

func (s *Server) importPublic(st cookiehelper.Status, active bool, includeStart bool) map[string]any {
	out := map[string]any{
		"active":    active,
		"logged_in": false,
		"count":     0,
	}
	if st.Error != "" {
		out["error"] = s.scrubText(st.Error)
		return out
	}
	out["logged_in"] = st.LoggedIn
	out["count"] = st.Count
	if includeStart {
		if st.Port != 0 {
			out["port"] = st.Port
		}
		if st.URL != "" {
			out["url"] = st.URL
		}
	}
	return out
}

func (s *Server) cookieImportStatusHandler(w http.ResponseWriter, r *http.Request) {
	imp := s.cookieImporter
	if imp == nil || !imp.Active() {
		s.writeJSON(w, r, 200, s.importPublic(cookiehelper.Status{}, false, false))
		return
	}
	st := imp.Status()
	s.writeJSON(w, r, 200, s.importPublic(st, true, false))
}

func (s *Server) cookieImportStartHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	if _, rerr := ctx.bodyObject(); rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	s.importMu.Lock()
	defer s.importMu.Unlock()
	imp := s.cookieImporter
	if imp.Active() {
		st := imp.Status()
		s.writeJSON(w, r, 200, s.importPublic(st, true, true))
		return
	}
	st, err := imp.Start()
	if err != nil {
		s.writeError(w, r, s.scrubText(err.Error()), 500)
		return
	}
	s.writeJSON(w, r, 200, s.importPublic(st, true, true))
}

func (s *Server) cookieImportFinishHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	name := strings.TrimSpace(pythonLikeStr(data["name"]))
	if name == "" {
		name = "TikTok login"
	}
	name = truncateRunesServer(name, 60)
	s.importMu.Lock()
	imp := s.cookieImporter
	if imp == nil || !imp.Active() {
		s.importMu.Unlock()
		s.writeError(w, r, "The helper browser is not open", 400)
		return
	}
	// Gate on Status first: Python keeps the helper window open when not
	// logged in (no teardown), so Finish() (which always tears down) is
	// only called once login is confirmed.
	st := imp.Status()
	if st.Error != "" {
		s.importMu.Unlock()
		s.writeError(w, r, s.scrubText(st.Error), 500)
		return
	}
	if !st.LoggedIn {
		s.importMu.Unlock()
		s.writeError(w, r, "Log in to TikTok in the helper window first", 400)
		return
	}
	cookies, _, ferr := imp.Finish()
	s.importMu.Unlock()
	if ferr != nil {
		s.writeError(w, r, s.scrubText(ferr.Error()), 500)
		return
	}
	profiles, ok := s.State.AddCookieProfile(name, cookies)
	if !ok {
		s.writeError(w, r, "Could not save the cookies", 400)
		return
	}
	index := len(profiles) - 1
	assigned := s.State.AssignCookieProfileToAll(index)
	s.State.Log("success", s.scrubText(fmt.Sprintf("Imported TikTok cookies as '%s' for %d accounts.", name, assigned)))
	s.writeJSON(w, r, 200, map[string]any{"profiles": profiles, "assigned": assigned, "index": index})
}

func (s *Server) cookieImportCancelHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	if _, rerr := ctx.bodyObject(); rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	s.importMu.Lock()
	if s.cookieImporter != nil {
		s.cookieImporter.Cancel()
	}
	s.importMu.Unlock()
	s.writeJSON(w, r, 200, map[string]any{"active": false})
}

func truncateRunesServer(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (s *Server) cookieProfilesPostHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	name := pythonLikeStr(data["name"])
	cookies, _ := data["cookies"].(map[string]any)
	profiles, ok := s.State.AddCookieProfile(name, cookies)
	if !ok {
		s.writeError(w, r, "Invalid profile: provide a non-empty cookies object", 400)
		return
	}
	s.State.Log("info", "Added a cookie profile.")
	s.writeJSON(w, r, 200, map[string]any{"profiles": profiles})
}

func (s *Server) cookieProfilePatchHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx, rawIndex string) {
	index, err := strconv.Atoi(rawIndex)
	if err != nil {
		s.writeError(w, r, "Invalid profile index", 400)
		return
	}
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	profiles, errMsg, found := s.State.UpdateCookieProfile(index, data)
	if errMsg != "" {
		s.writeError(w, r, errMsg, 400)
		return
	}
	if !found {
		s.writeError(w, r, "Profile not found", 404)
		return
	}
	s.State.Log("info", fmt.Sprintf("Updated cookie profile %d.", index))
	s.writeJSON(w, r, 200, map[string]any{"profiles": profiles})
}

func (s *Server) cookieProfileDeleteHandler(w http.ResponseWriter, r *http.Request, rawIndex string) {
	index, err := strconv.Atoi(rawIndex)
	if err != nil {
		s.writeError(w, r, "Invalid profile index", 400)
		return
	}
	profiles, ok := s.State.DeleteCookieProfile(index)
	if !ok {
		s.writeError(w, r, "Profile not found", 404)
		return
	}
	s.State.Log("info", fmt.Sprintf("Deleted cookie profile %d.", index))
	s.writeJSON(w, r, 200, map[string]any{"profiles": profiles})
}

func (s *Server) cookieProfileRevealHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx, rawIndex string) {
	if _, rerr := ctx.bodyObject(); rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	index, err := strconv.Atoi(strings.Trim(rawIndex, "/"))
	if err != nil {
		s.writeError(w, r, "Invalid profile index", 400)
		return
	}
	secrets, ok := s.State.CookieProfileSecrets(index)
	if !ok {
		s.writeError(w, r, "Profile not found", 404)
		return
	}
	cookies, _ := secrets["cookies"].(map[string]any)
	if cookies == nil {
		cookies = map[string]any{}
	}
	s.writeJSON(w, r, 200, map[string]any{"profile": map[string]any{
		"cookies":   cookies,
		"device_id": secrets["device_id"],
	}})
}
