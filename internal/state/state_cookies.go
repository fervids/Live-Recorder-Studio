package state

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Cookie profile CRUD — port of state.py's module-level helpers
// (_resolve_profile_source, _profile_list_position, _profile_still_at,
// add/update/delete_cookie_profile, cookie_profile_secrets,
// assign_cookie_profile_to_all). All guarded by s.cookieMu like Python's
// _COOKIE_PROFILE_LOCK.

type cookieSourceFile struct {
	path  string
	value any
}

func (s *State) cookieSources() []cookieSourceFile {
	files := cookieSourceFiles(s.cookiesPath)
	out := make([]cookieSourceFile, 0, len(files))
	for _, p := range files {
		var v any = map[string]any{}
		if raw, err := os.ReadFile(p); err == nil {
			var parsed any
			if json.Unmarshal(raw, &parsed) == nil && parsed != nil {
				v = parsed
			}
		}
		out = append(out, cookieSourceFile{path: p, value: v})
	}
	return out
}

// expandSourceEntries mirrors the entry expansion in read_cookie_profiles /
// _profile_list_position: dict-with-cookies → [value]; list → raw entries;
// anything else → [{"cookies": value}].
func expandSourceEntries(value any) []any {
	if m, ok := value.(map[string]any); ok {
		if _, has := m["cookies"].(map[string]any); has {
			return []any{m}
		}
		return []any{map[string]any{"cookies": m}}
	}
	if lst, ok := value.([]any); ok {
		return lst
	}
	return []any{map[string]any{"cookies": value}}
}

func entryCookies(entry map[string]any) map[string]any {
	if c, ok := entry["cookies"].(map[string]any); ok {
		return c
	}
	if _, has := entry["cookies"]; has {
		return nil
	}
	return entry
}

// profileListPosition mirrors _profile_list_position: returns the raw list
// position when the source file holds a JSON list, else (-1,false).
func (s *State) profileListPosition(index int) (int, bool) {
	seen := 0
	for _, src := range s.cookieSources() {
		entries := expandSourceEntries(src.value)
		_, isList := src.value.([]any)
		for pos, rawEntry := range entries {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				continue
			}
			cookies := entryCookies(entry)
			if len(cookies) == 0 {
				continue
			}
			if seen == index {
				if isList {
					return pos, true
				}
				return -1, false
			}
			seen++
		}
	}
	return -1, false
}

func (s *State) resolveProfileSource(index int) (int, string, CookieProfile, bool) {
	profiles := ReadCookieProfiles(s.cookiesPath)
	if index < 0 || index >= len(profiles) {
		return 0, "", CookieProfile{}, false
	}
	p := profiles[index]
	return index, p.Source, p, true
}

func resolveForCompare(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func (s *State) profileStillAt(index int, source string, rawPos *int) bool {
	profiles := ReadCookieProfiles(s.cookiesPath)
	if index < 0 || index >= len(profiles) {
		return false
	}
	if resolveForCompare(profiles[index].Source) != resolveForCompare(source) {
		return false
	}
	if rawPos == nil {
		return true
	}
	pos, ok := s.profileListPosition(index)
	return ok && pos == *rawPos
}

func atomicWriteJSON(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp-" + randomHex(4)
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", nBytes*2)
	}
	return hex.EncodeToString(b)
}

// rewriteCookieFile saves a profile file with its old modification time:
// profiles are ordered by it, and accounts refer to them by position.
func rewriteCookieFile(path string, v any) error {
	st, statErr := os.Stat(path)
	if err := atomicWriteJSON(path, v); err != nil {
		return err
	}
	if statErr != nil {
		return nil
	}
	return os.Chtimes(path, st.ModTime(), st.ModTime())
}

func (s *State) cookieProfilePath(name string) string {
	slugSrc := strings.TrimSpace(name)
	if slugSrc == "" {
		slugSrc = "account"
	}
	var b strings.Builder
	for _, r := range slugSrc {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	runes := []rune(slug)
	if len(runes) > 48 {
		slug = string(runes[:48])
	}
	if slug == "" {
		slug = "account"
	}
	stem := "cookies-" + slug + "-" + randomHex(8)
	return filepath.Join(filepath.Dir(s.cookiesPath), stem+".json")
}

// AddCookieProfile mirrors add_cookie_profile. Returns (public profiles, ok).
func (s *State) AddCookieProfile(name string, cookies map[string]any) ([]map[string]any, bool) {
	if len(cookies) == 0 {
		return nil, false
	}
	s.cookieMu.Lock()
	defer s.cookieMu.Unlock()
	path := s.cookieProfilePath(name)
	displayName := name
	if displayName == "" {
		displayName = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	displayName = truncateRunes(displayName, 80)
	payload := map[string]any{"name": displayName, "cookies": cookies}
	if err := atomicWriteJSON(path, payload); err != nil {
		return nil, false
	}
	// Ensure the new profile sorts last by mtime.
	var newest int64
	for _, other := range cookieSourceFiles(s.cookiesPath) {
		if resolveForCompare(other) == resolveForCompare(path) {
			continue
		}
		if st, err := os.Stat(other); err == nil {
			if ns := st.ModTime().UnixNano(); ns > newest {
				newest = ns
			}
		}
	}
	if st, err := os.Stat(path); err == nil && newest > 0 && st.ModTime().UnixNano() <= newest {
		atime := st.ModTime()
		_ = os.Chtimes(path, atime, time.Unix(0, newest+1))
	}
	return s.CookieProfilesPublic(), true
}

// UpdateCookieProfile mirrors update_cookie_profile.
// Returns (profiles, errMsg, found): errMsg non-empty → 400 with that text;
// found=false → 404.
func (s *State) UpdateCookieProfile(index int, data map[string]any) ([]map[string]any, string, bool) {
	s.cookieMu.Lock()
	defer s.cookieMu.Unlock()
	idx, path, profile, ok := s.resolveProfileSource(index)
	if !ok {
		return nil, "", false
	}
	listPos, isList := s.profileListPosition(idx)
	raw := readJSONFileValue(path)
	if isList {
		lst, _ := raw.([]any)
		if !isList || listPos < 0 || listPos >= len(lst) {
			return nil, "", false
		}
		entry := asStringMap(lst[listPos])
		var newEntry map[string]any
		if entry == nil {
			newEntry = map[string]any{"name": profile.Name, "cookies": profile.Cookies}
		} else if _, has := entry["cookies"]; !has {
			newEntry = map[string]any{"name": profile.Name, "cookies": entry}
		} else {
			newEntry = copyMap(entry)
		}
		if v, present := data["name"]; present {
			newEntry["name"] = truncateRunes(strValue(v), 80)
		}
		if v, present := data["device_id"]; present {
			newEntry["device_id"] = truncateRunes(strValue(v), 80)
		}
		if v, present := data["cookies"]; present {
			cm, isMap := v.(map[string]any)
			if !isMap || len(cm) == 0 {
				return nil, "cookies must be a non-empty object", true
			}
			newEntry["cookies"] = cm
		}
		lst[listPos] = newEntry
		if !s.profileStillAt(idx, path, &listPos) {
			return nil, "", false
		}
		if err := rewriteCookieFile(path, lst); err != nil {
			return nil, "", false
		}
		return s.CookieProfilesPublic(), "", true
	}
	rawMap := asStringMap(raw)
	if rawMap == nil {
		rawMap = map[string]any{}
	}
	if _, has := rawMap["cookies"]; !has {
		rawMap = map[string]any{"name": profile.Name, "cookies": rawMap}
	}
	if v, present := data["name"]; present {
		rawMap["name"] = truncateRunes(strValue(v), 80)
	}
	if v, present := data["device_id"]; present {
		rawMap["device_id"] = truncateRunes(strValue(v), 80)
	}
	if v, present := data["cookies"]; present {
		cm, isMap := v.(map[string]any)
		if !isMap || len(cm) == 0 {
			return nil, "cookies must be a non-empty object", true
		}
		rawMap["cookies"] = cm
	}
	if !s.profileStillAt(idx, path, nil) {
		return nil, "", false
	}
	if err := rewriteCookieFile(path, rawMap); err != nil {
		return nil, "", false
	}
	return s.CookieProfilesPublic(), "", true
}

func asStringMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func readJSONFileValue(path string) any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return map[string]any{}
	}
	if v == nil {
		return map[string]any{}
	}
	return v
}

// DeleteCookieProfile mirrors delete_cookie_profile.
func (s *State) DeleteCookieProfile(index int) ([]map[string]any, bool) {
	s.cookieMu.Lock()
	idx, path, _, ok := s.resolveProfileSource(index)
	if !ok {
		s.cookieMu.Unlock()
		return nil, false
	}
	listPos, isList := s.profileListPosition(idx)
	raw := readJSONFileValue(path)
	lst, rawIsList := raw.([]any)
	var posArg *int
	if rawIsList {
		if !isList || listPos < 0 || listPos >= len(lst) {
			s.cookieMu.Unlock()
			return nil, false
		}
		p := listPos
		posArg = &p
	}
	if !s.profileStillAt(idx, path, posArg) {
		s.cookieMu.Unlock()
		return nil, false
	}
	if rawIsList {
		remaining := append(append([]any{}, lst[:listPos]...), lst[listPos+1:]...)
		if len(remaining) > 0 {
			_ = rewriteCookieFile(path, remaining)
		} else {
			_ = atomicWriteJSON(path, map[string]any{"name": "cookie-1", "cookies": map[string]any{}})
		}
	} else if resolveForCompare(path) == resolveForCompare(s.cookiesPath) {
		_ = atomicWriteJSON(path, map[string]any{"name": "cookie-1", "cookies": map[string]any{}})
	} else {
		_ = os.Remove(path)
	}
	s.cookieMu.Unlock()
	// Shift account assignments down (Python policy).
	s.mu.Lock()
	for _, acc := range s.accounts {
		if acc.CookieProfile == nil {
			continue
		}
		cur := *acc.CookieProfile
		if cur == int64(idx) {
			zero := int64(0)
			acc.CookieProfile = &zero
		} else if cur > int64(idx) {
			v := cur - 1
			acc.CookieProfile = &v
		}
	}
	s.mu.Unlock()
	s.Save()
	return s.CookieProfilesPublic(), true
}

// CookieProfileSecrets mirrors cookie_profile_secrets (guarded reveal).
func (s *State) CookieProfileSecrets(index int) (map[string]any, bool) {
	s.cookieMu.Lock()
	defer s.cookieMu.Unlock()
	idx, _, profile, ok := s.resolveProfileSource(index)
	if !ok {
		return nil, false
	}
	cookies := make(map[string]any, len(profile.Cookies))
	for k, v := range profile.Cookies {
		cookies[k] = v
	}
	return map[string]any{
		"index":     idx,
		"name":      profile.Name,
		"device_id": profile.DeviceID,
		"cookies":   cookies,
	}, true
}

// CookieSecrets harvests every cookie value and device_id across all
// profiles (the secret set Python's _scrub_log_text replaces in log text).
func (s *State) CookieSecrets() []string {
	var out []string
	for _, p := range ReadCookieProfiles(s.cookiesPath) {
		if p.DeviceID != "" {
			out = append(out, p.DeviceID)
		}
		for _, v := range p.Cookies {
			if str := strValue(v); str != "" {
				out = append(out, str)
			}
		}
	}
	return out
}

// AssignCookieProfileToAll mirrors assign_cookie_profile_to_all.
func (s *State) AssignCookieProfileToAll(index int) int {
	s.mu.Lock()
	v := int64(index)
	if v < 0 {
		v = 0
	}
	for _, acc := range s.accounts {
		cp := v
		acc.CookieProfile = &cp
	}
	count := len(s.accounts)
	s.mu.Unlock()
	s.Save()
	s.broadcastAccounts()
	return count
}
