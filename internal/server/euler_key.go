package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/eulerchat"
)

// eulerKeyHandler saves an Euler Stream key only after Euler accepts it, so a
// stored key is always a verified one. An empty key removes it.
func (s *Server) eulerKeyHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	key, ok := data["key"].(string)
	key = strings.TrimSpace(key)
	if !ok || strings.ContainsAny(key, "\x00\r\n") {
		s.writeError(w, r, "key must be a single line of text", 400)
		return
	}
	if key != "" {
		if s.State.SettingString("proxy") != "" {
			s.writeError(w, r, "Chat does not work with a proxy. Clear the proxy first.", 400)
			return
		}
		if err := eulerchat.CheckKey(r.Context(), key); err != nil {
			status := 502
			if errors.Is(err, eulerchat.ErrRejected) {
				status = 400
			}
			s.writeError(w, r, err.Error(), status)
			return
		}
	}
	s.writeJSON(w, r, 200, map[string]any{"settings": visibleSettings(r, s.State.ApplySettings(map[string]any{"euler_api_key": key}))})
}

// eulerUsageHandler reports what is left of the saved key's plan.
func (s *Server) eulerUsageHandler(w http.ResponseWriter, r *http.Request) {
	key := s.State.SettingString("euler_api_key")
	if key == "" || s.State.SettingString("proxy") != "" {
		s.writeError(w, r, "Chat is not set up", 400)
		return
	}
	usage, err := eulerchat.GetUsage(r.Context(), key)
	if err != nil {
		s.writeError(w, r, err.Error(), 502)
		return
	}
	s.writeJSON(w, r, 200, usage)
}
