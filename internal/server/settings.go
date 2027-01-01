package server

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/naming"
	"github.com/fervids/Live-Recorder-Studio/internal/paths"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/webhook"
)

// PUT /api/settings validation port (server.py do_PUT + helpers).

var stringSettings = map[string]bool{
	"output_dir": true, "bitrate": true, "ffmpeg_path": true, "theme": true,
	"preview_quality": true, "proxy": true, "webhook_url": true, "encoder": true,
	"fingerprint_profile": true, "locale": true, "tls_version": true,
	"jitter_profile": true, "telemetry_endpoint": true, "window_material": true,
	"discord_client_id": true, "filename_template": true,
}

var encoderChoices = map[string]bool{
	"auto": true, "libx264": true, "h264_nvenc": true, "h264_qsv": true,
	"h264_amf": true, "h264_mf": true,
}

var boolSettingKeys = map[string]bool{
	"auto_record": true, "notify_all_live": true,
	"use_tikrec": true, "notify_on_live": true, "notify_on_start": true,
	"notify_on_finish": true, "notify_on_error": true, "notify_sound": true,
	"rate_saver": true, "update_check_enabled": true, "telemetry_enabled": true,
	"liquid_glass": true, "discord_presence": true,
}

var humanKeys = map[string]bool{
	"fingerprint_profile": true, "locale": true, "http2_enabled": true,
	"tls_version": true, "request_timeout_s": true, "min_request_gap_ms": true,
	"gap_jitter_ms": true, "jitter_profile": true, "jitter_cv": true,
	"jitter_min_s": true, "jitter_max_s": true, "phase_spread": true,
	"scheduler_tick_s": true, "respect_retry_after": true,
	"adaptive_enabled": true, "max_detect_delay_s": true, "human_window_enabled": true,
}

// Chrome majors the Python build offers (curl_cffi-filtered; fixed here to
// the same set the current Python build reports).
var fingerprintChoices = []string{
	"chrome136", "chrome142", "chrome145", "chrome146",
	"chrome150", "chrome151", "chrome152",
}

var binaryNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,80}$`)
var integerStringRe = regexp.MustCompile(`^[+-]?[0-9]+$`)
var localeRe = regexp.MustCompile(`^[A-Za-z]{2}-[A-Za-z]{2}$`)
var discordIDRe = regexp.MustCompile(`^\d{17,20}$`)

var sensitiveDirs = []string{
	`C:\Windows`, `C:\Program Files`, `C:\Program Files (x86)`,
	"/etc", "/usr", "/bin", "/sbin", "/sys", "/proc", "/boot",
}

// Shell/user roots that are too broad for retention to own every old .mp4
// inside them. Dedicated subfolders (e.g. ~/Videos/TikTokRecorder) stay valid.
var broadOutputRoots = []string{"/", "/root", "/home"}

var shellMediaFolders = []string{
	"videos", "desktop", "documents", "downloads", "music", "pictures", "onedrive",
}

// --- raw JSON token helpers --------------------------------------------------

func rawIsBool(raw json.RawMessage) bool {
	t := strings.TrimSpace(string(raw))
	return t == "true" || t == "false"
}

func rawString(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// strictIntRaw mirrors _strict_integer on a JSON token: booleans and
// non-integer number tokens (1.0, 1e2) are rejected; integer strings ok.
func strictIntRaw(raw json.RawMessage) (int64, bool) {
	t := strings.TrimSpace(string(raw))
	if t == "true" || t == "false" || t == "null" {
		return 0, false
	}
	if strings.HasPrefix(t, "\"") {
		s, ok := rawString(raw)
		if !ok || !integerStringRe.MatchString(s) {
			return 0, false
		}
		n, err := strconv.ParseInt(normalizeIntString(s), 10, 64)
		return n, err == nil
	}
	if !integerStringRe.MatchString(t) {
		return 0, false
	}
	n, err := strconv.ParseInt(normalizeIntString(t), 10, 64)
	return n, err == nil
}

func normalizeIntString(s string) string {
	sign := ""
	if strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") {
		sign = s[:1]
		s = s[1:]
	}
	digits := strings.TrimLeft(s, "0")
	if digits == "" {
		digits = "0"
	}
	return sign + digits
}

// strictIntAny is for already-decoded current values (Python ints arrive as
// float64 through Go's decoder; integral floats are accepted here — the
// token-level strictness lives in strictIntRaw for payload values).
func strictIntAny(v any) (int64, bool) {
	switch t := v.(type) {
	case bool:
		return 0, false
	case int:
		return int64(t), true
	case int64:
		return t, true
	case float64:
		if t == math.Trunc(t) && !math.IsInf(t, 0) {
			return int64(t), true
		}
		return 0, false
	case string:
		if !integerStringRe.MatchString(t) {
			return 0, false
		}
		n, err := strconv.ParseInt(normalizeIntString(t), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// floatFromRaw mirrors the float branch of _coerce_setting_number /
// _validate_human_settings for a JSON token (number or numeric string).
func floatFromRaw(raw json.RawMessage) (float64, bool) {
	t := strings.TrimSpace(string(raw))
	if t == "true" || t == "false" || t == "null" {
		return 0, false
	}
	if strings.HasPrefix(t, "\"") {
		s, ok := rawString(raw)
		if !ok || strings.Contains(s, "_") {
			return 0, false
		}
		return parseFiniteFloat(s)
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

func floatFromAny(v any) (float64, bool) {
	switch t := v.(type) {
	case bool:
		return 0, false
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case float64:
		if math.IsInf(t, 0) || math.IsNaN(t) {
			return 0, false
		}
		return t, true
	case string:
		if strings.Contains(t, "_") {
			return 0, false
		}
		return parseFiniteFloat(t)
	}
	return 0, false
}

func parseFiniteFloat(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

// --- path validators ---------------------------------------------------------

func (s *Server) validFFmpegPath(value string) bool {
	raw := strings.TrimSpace(value)
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
		return false
	}
	if binaryNameRe.MatchString(raw) {
		return true
	}
	candidate := raw
	if !filepath.IsAbs(candidate) {
		root := s.AppRoot
		if root == "" {
			root = paths.ExeDir()
		}
		candidate = filepath.Join(root, candidate)
	}
	resolved := paths.UserPath(candidate)
	root := paths.UserPath(s.AppRoot)
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	st, err := os.Stat(resolved)
	return err == nil && !st.IsDir()
}

func validOutputDir(value string) bool {
	if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\x00\r\n") {
		return false
	}
	folder := paths.UserPath(value)
	if st, err := os.Stat(folder); err == nil && !st.IsDir() {
		return false
	}
	for _, sensitive := range sensitiveDirs {
		if isWithin(folder, sensitive) {
			return false
		}
	}
	if isBroadOutputDir(folder) {
		return false
	}
	return true
}

func sameDir(a, b string) bool {
	return isWithin(a, b) && isWithin(b, a)
}

func isBroadOutputDir(folder string) bool {
	roots := append([]string{}, broadOutputRoots...)
	if vol := filepath.VolumeName(folder); vol != "" {
		roots = append(roots, vol+string(filepath.Separator))
		if strings.HasPrefix(vol, `\\`) {
			parts := strings.Split(strings.TrimPrefix(vol, `\\`), string(filepath.Separator))
			if len(parts) > 0 && parts[0] != "" {
				roots = append(roots, `\\`+parts[0])
			}
		}
	} else if strings.HasPrefix(folder, `\\`) {
		// A UNC path outside Windows volume handling: refuse the server and share roots.
		parts := strings.Split(strings.TrimPrefix(folder, `\\`), string(filepath.Separator))
		if len(parts) > 0 && parts[0] != "" {
			roots = append(roots, `\\`+parts[0])
			if len(parts) > 1 && parts[1] != "" {
				roots = append(roots, `\\`+parts[0]+`\`+parts[1])
			}
		}
	}
	profiles := map[string]bool{}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		home = filepath.Clean(home)
		profiles[home] = true
		if parent := filepath.Dir(home); parent != home && parent != filepath.VolumeName(home)+string(filepath.Separator) {
			roots = append(roots, parent)
			if des, err := os.ReadDir(parent); err == nil {
				for _, de := range des {
					if de.IsDir() {
						profiles[filepath.Join(parent, de.Name())] = true
					}
				}
			}
		}
	}
	for profile := range profiles {
		roots = append(roots, profile)
		for _, name := range shellMediaFolders {
			roots = append(roots, filepath.Join(profile, name))
		}
	}
	for _, broad := range roots {
		if sameDir(folder, broad) {
			return true
		}
	}
	// OneDrive for Business uses "OneDrive - <tenant>" names that cannot be
	// enumerated without the folder existing.
	if strings.HasPrefix(strings.ToLower(filepath.Base(folder)), "onedrive") {
		for profile := range profiles {
			if sameDir(filepath.Dir(folder), profile) {
				return true
			}
		}
	}
	return false
}

func isWithin(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	// Case-insensitive fallback (Windows paths compare case-insensitively).
	p := strings.ToLower(filepath.ToSlash(path))
	rt := strings.TrimSuffix(strings.ToLower(filepath.ToSlash(root)), "/")
	return p == rt || strings.HasPrefix(p, rt+"/")
}

// --- human-settings validation ------------------------------------------------

var humanNumbers = map[string]struct {
	low, high float64
	integer   bool
}{
	"request_timeout_s":  {1, 120, false},
	"min_request_gap_ms": {0, 5000, true},
	"gap_jitter_ms":      {0, 5000, true},
	"jitter_cv":          {0, 2, false},
	"jitter_min_s":       {0, 300, false},
	"jitter_max_s":       {0, 3600, false},
	"scheduler_tick_s":   {1, 120, true},
	"max_detect_delay_s": {65, 600, false},
}

var humanBools = map[string]bool{
	"http2_enabled": true, "phase_spread": true, "respect_retry_after": true,
	"adaptive_enabled": true, "human_window_enabled": true,
}

func formatBound(f float64) string {
	if f == math.Trunc(f) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// validateHumanSettings returns (normalized values, error message).
func validateHumanSettings(raw map[string]json.RawMessage, current map[string]any) (map[string]any, string) {
	normalized := map[string]any{}
	choices := map[string][]string{
		"fingerprint_profile": fingerprintChoices,
		"tls_version":         {"auto", "1.2", "1.3"},
		"jitter_profile":      {"lognormal", "uniform"},
	}
	for key, rawVal := range raw {
		if opts, isChoice := choices[key]; isChoice {
			s, ok := rawString(rawVal)
			found := false
			for _, o := range opts {
				if s == o {
					found = true
				}
			}
			if !ok || !found {
				return nil, key + " must be one of: " + strings.Join(opts, ", ")
			}
		} else if key == "locale" {
			s, ok := rawString(rawVal)
			if !ok || !localeRe.MatchString(s) {
				return nil, "locale must be in xx-YY format (e.g. en-US)"
			}
		} else if spec, isNum := humanNumbers[key]; isNum {
			msg := key + " must be a number"
			var num float64
			var isInt bool
			if spec.integer {
				if iv, ok := strictIntRaw(rawVal); ok {
					num = float64(iv)
					isInt = true
					normalized[key] = iv
				} else {
					return nil, msg
				}
			} else {
				fv, ok := floatFromRaw(rawVal)
				if !ok {
					return nil, msg
				}
				num = fv
				normalized[key] = fv
			}
			_ = isInt
			if !(num >= spec.low && num <= spec.high) {
				return nil, key + " must be between " + formatBound(spec.low) + " and " + formatBound(spec.high)
			}
		} else if humanBools[key] {
			if !rawIsBool(rawVal) {
				return nil, key + " must be a boolean"
			}
		}
	}
	if _, hasMax := raw["jitter_max_s"]; hasMax {
		// (mirrors the Python cross-check trigger condition)
	}
	if _, hasMax := raw["jitter_max_s"]; hasMax {
		if errStr := jitterCrossCheck(raw, normalized, current); errStr != "" {
			return nil, errStr
		}
	} else if _, hasMin := raw["jitter_min_s"]; hasMin {
		if errStr := jitterCrossCheck(raw, normalized, current); errStr != "" {
			return nil, errStr
		}
	}
	return normalized, ""
}

func jitterCrossCheck(raw map[string]json.RawMessage, normalized, current map[string]any) string {
	const msg = "jitter_max_s must be greater than or equal to jitter_min_s"
	get := func(key string, def float64) (float64, bool) {
		if rawVal, present := raw[key]; present {
			if v, ok := normalized[key]; ok {
				if iv, ok2 := v.(int64); ok2 {
					return float64(iv), true
				}
				if fv, ok2 := v.(float64); ok2 {
					return fv, true
				}
			}
			if fv, ok := floatFromAny(current[key]); ok {
				return fv, true
			}
			_ = rawVal
			return def, false
		}
		if fv, ok := floatFromAny(current[key]); ok {
			return fv, true
		}
		return def, true
	}
	maxS, okMax := get("jitter_max_s", 25)
	minS, okMin := get("jitter_min_s", 3)
	if !okMax || !okMin || maxS < minS {
		return msg
	}
	return ""
}

// --- numeric settings coercion ------------------------------------------------

type numericSpec struct {
	key     string
	def     int64
	min     float64
	max     float64
	hasMax  bool
	integer bool
}

var numericSpecs = []numericSpec{
	{"poll_interval", 90, 65, 0, false, true},
	{"check_concurrency", 3, 1, 8, true, true},
	{"grid_max_tiles", 16, 1, 36, true, true},
	{"offline_backoff_max", 900, 65, 7200, true, true},
	{"min_free_gb", 0, 0, 0, false, false},
	{"retention_days", 0, 0, 0, false, true},
	{"max_recording_seconds", 0, 0, 0, false, true},
	{"max_concurrent", 9, 1, 0, false, true},
}

func coerceNumeric(spec numericSpec, raw map[string]json.RawMessage, current map[string]any) (any, *requestError) {
	msg := spec.key + " must be a number"
	rawVal, present := raw[spec.key]
	if spec.integer {
		var v int64
		var ok bool
		if present {
			v, ok = strictIntRaw(rawVal)
		} else {
			cur := current[spec.key]
			if cur == nil || cur == "" {
				v, ok = spec.def, true
			} else {
				v, ok = strictIntAny(cur)
			}
		}
		if !ok {
			return nil, errf(400, "%s", msg)
		}
		fv := float64(v)
		if fv < spec.min {
			fv = spec.min
		}
		if spec.hasMax && fv > spec.max {
			fv = spec.max
		}
		return int64(fv), nil
	}
	var fv float64
	var ok bool
	if present {
		fv, ok = floatFromRaw(rawVal)
	} else {
		cur := current[spec.key]
		if cur == nil || cur == "" {
			fv, ok = 0, true
		} else {
			fv, ok = floatFromAny(cur)
		}
	}
	if !ok {
		return nil, errf(400, "%s", msg)
	}
	if fv < spec.min {
		fv = spec.min
	}
	if spec.hasMax && fv > spec.max {
		fv = spec.max
	}
	return fv, nil
}

// --- PUT handler ----------------------------------------------------------------

func (s *Server) doPut(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	if r.URL.Path != "/api/settings" {
		s.writeError(w, r, "Not found", 404)
		return
	}
	// _body() semantics first (malformed / non-object / non-finite).
	dataAny, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	raw := map[string]json.RawMessage{}
	if len(ctx.body) > 0 {
		if err := json.Unmarshal(ctx.body, &raw); err != nil {
			s.fail(w, r, errf(400, "Malformed JSON body"))
			return
		}
	}
	current := s.State.SettingsSnapshot()

	for key, value := range dataAny {
		if stringSettings[key] {
			if _, isStr := value.(string); !isStr {
				s.writeError(w, r, key+" must be a string", 400)
				return
			}
		}
		if str, isStr := value.(string); isStr && strings.ContainsAny(str, "\x00\r\n") {
			s.writeError(w, r, key+" contains invalid characters", 400)
			return
		}
	}
	if v, present := dataAny["webhook_url"]; present {
		if str, _ := v.(string); str != "" && !webhook.ValidURL(str) {
			s.writeError(w, r, "Invalid webhook_url", 400)
			return
		}
	}
	if v, present := dataAny["discord_client_id"]; present {
		if str, _ := v.(string); str != "" {
			if !discordIDRe.MatchString(strings.TrimSpace(str)) {
				s.writeError(w, r, "discord_client_id must be the numeric Discord Application ID", 400)
				return
			}
		}
	}
	if v, present := dataAny["ffmpeg_path"]; present {
		str, _ := v.(string)
		if !s.validFFmpegPath(str) {
			s.writeError(w, r, "ffmpeg_path must be a PATH name such as ffmpeg.exe or a binary inside the app folder", 400)
			return
		}
	}
	if v, present := dataAny["encoder"]; present {
		str, _ := v.(string)
		if !encoderChoices[str] {
			s.writeError(w, r, "encoder must be a supported encoder name", 400)
			return
		}
	}
	if v, present := dataAny["filename_template"]; present {
		str, _ := v.(string)
		if err := naming.ValidateTemplate(str); err != nil {
			s.writeError(w, r, "File name "+err.Error(), 400)
			return
		}
		if str = strings.TrimSpace(str); str == "" {
			str = naming.DefaultTemplate
		}
		dataAny["filename_template"] = str
	}
	if v, present := dataAny["output_dir"]; present {
		str, _ := v.(string)
		if !validOutputDir(str) {
			s.writeError(w, r, "output_dir is not an acceptable directory", 400)
			return
		}
	}
	normalized, humanErr := validateHumanSettings(raw, current)
	if humanErr != "" {
		s.writeError(w, r, humanErr, 400)
		return
	}
	numeric := map[string]any{}
	for _, spec := range numericSpecs {
		val, nerr := coerceNumeric(spec, raw, current)
		if nerr != nil {
			s.fail(w, r, nerr)
			return
		}
		numeric[spec.key] = val
	}

	updates := map[string]any{}
	for key, rawVal := range raw {
		_, inCurrent := current[key]
		// The Euler key is saved only by /api/euler-key, once it is verified.
		if key == "euler_api_key" || !inCurrent && !humanKeys[key] {
			continue
		}
		var v any
		if nv, ok := normalized[key]; ok {
			v = nv
		} else {
			v = dataAny[key]
		}
		if boolSettingKeys[key] && !rawIsBool(rawVal) {
			v = pythonStrBool(dataAny[key])
		}
		updates[key] = v
	}
	for k, v := range numeric {
		updates[k] = v
	}
	themeVal, themePresent := updates["theme"]
	if !themePresent {
		themeVal = current["theme"]
	}
	themeName, _ := themeVal.(string)
	if _, known := state.Themes[themeName]; !known {
		updates["theme"] = "dark"
	}
	_, hasWM := updates["window_material"]
	_, hasLG := updates["liquid_glass"]
	if hasWM || hasLG {
		merged := make(map[string]any, len(current))
		for k, v := range current {
			merged[k] = v
		}
		for k, v := range updates {
			merged[k] = v
		}
		if !hasWM {
			delete(merged, "window_material")
		}
		state.NormaliseWindowMaterial(merged)
		updates["window_material"] = merged["window_material"]
		updates["liquid_glass"] = merged["liquid_glass"]
	}
	settings := s.State.ApplySettings(updates)
	s.State.Log("info", "Settings saved.")
	s.State.RefreshTelemetry()
	s.State.RefreshDiscordPresence()
	if s.OnSettingsSaved != nil {
		s.OnSettingsSaved(settings)
	}
	s.State.Broadcast("settings", map[string]any{}) // the PC and phones stay in step
	s.writeJSON(w, r, 200, map[string]any{"settings": visibleSettings(r, settings)})
}
