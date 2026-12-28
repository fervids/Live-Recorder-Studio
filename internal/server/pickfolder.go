package server

import (
	"net/http"
	"strings"
	"sync"
)

// pickFolderFn is replaced in tests so handler behavior can be checked without
// opening a native dialog.
var pickFolderFn = pickFolder

var pickFolderMu sync.Mutex

// pickFolderHandler shows the OS folder chooser and returns the selected path,
// or {cancelled:true} when the user closes it. The current output folder (or
// the value typed in Settings) is used as the initial directory.
func (s *Server) pickFolderHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	if !pickFolderMu.TryLock() {
		s.writeError(w, r, "A folder picker is already open.", 409)
		return
	}
	defer pickFolderMu.Unlock()

	initial, _ := data["initial"].(string)
	initial = strings.TrimSpace(initial)
	if initial == "" {
		initial = s.State.OutputFolder()
	}
	path, cancelled, err := pickFolderFn(initial)
	if err != nil {
		s.writeError(w, r, "Could not open the folder picker: "+err.Error(), 500)
		return
	}
	if cancelled || strings.TrimSpace(path) == "" {
		s.writeJSON(w, r, 200, map[string]any{"cancelled": true})
		return
	}
	s.writeJSON(w, r, 200, map[string]any{"path": path})
}
