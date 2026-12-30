// Package naming builds the file and folder names used for recordings and
// clips, so the recorder, the trimmer and settings validation share one set
// of rules.
package naming

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

const (
	// DefaultTemplate sorts chronologically within a creator's folder.
	DefaultTemplate = "{creator} - {date} {time}"

	// MaxStem bounds a rendered name in UTF-16 units (what NTFS counts),
	// leaving room for collision, clip and sidecar suffixes.
	MaxStem = 120

	maxTemplate = 120
	maxTitle    = 60
)

var (
	tokenRe      = regexp.MustCompile(`\{[^{}]*\}`)
	dashRunRe    = regexp.MustCompile(` -(?: +-)+ `)
	clipSuffixRe = regexp.MustCompile(`^(.+) - clip(?:[ -](\d{1,4}))?$`)
	reservedRe   = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)
	legacyNameRe = regexp.MustCompile(`^TK_(.+)_\d{4}\.\d{2}\.\d{2}_\d{2}-\d{2}-\d{2}`)
)

// allowedRune rejects what Windows forbids in file names, control and
// invisible format characters (including text-direction overrides), and
// "%", "[" and "]", which FFmpeg output patterns and globs interpret.
func allowedRune(r rune) bool {
	if strings.ContainsRune(`<>:"/\|?*%[]`, r) || r == unicode.ReplacementChar {
		return false
	}
	return !unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// ValidStem reports whether a user-typed name (without extension) is usable
// as is.
func ValidStem(stem string) bool {
	for _, r := range stem {
		if !allowedRune(r) {
			return false
		}
	}
	return stem != "" && !reservedRe.MatchString(stem)
}

// ValidateTemplate checks a user-supplied template. Blank means the default.
func ValidateTemplate(template string) error {
	template = strings.TrimSpace(template)
	if template == "" {
		return nil
	}
	if len([]rune(template)) > maxTemplate {
		return fmt.Errorf("must be at most %d characters", maxTemplate)
	}
	known := false
	for _, token := range tokenRe.FindAllString(template, -1) {
		switch token {
		case "{creator}", "{title}", "{date}", "{time}":
			known = true
		default:
			return fmt.Errorf("has an unknown placeholder %s", token)
		}
	}
	if !known {
		return fmt.Errorf("must use at least one of {creator}, {title}, {date} or {time}")
	}
	rest := tokenRe.ReplaceAllString(template, "")
	if strings.ContainsAny(rest, "{}") {
		return fmt.Errorf("has an unmatched brace")
	}
	for _, r := range rest {
		if !allowedRune(r) {
			return fmt.Errorf("contains a character that is not allowed in file names")
		}
	}
	return nil
}

// Render returns the file stem for a recording. creator must already be a
// safe component (see CreatorFolder). An unusable template falls back to the
// default so a bad setting can never stop a recording.
func Render(template, creator, title string, at time.Time) string {
	template = strings.TrimSpace(template)
	if template == "" || ValidateTemplate(template) != nil {
		template = DefaultTemplate
	}
	stem := tidy(strings.NewReplacer(
		"{creator}", creator,
		"{title}", truncate(clean(title), maxTitle),
		"{date}", at.Format("2006-01-02"),
		"{time}", at.Format("15-04-05"),
	).Replace(template))
	stem = tidy(truncate(stem, MaxStem))
	if stem == "" { // e.g. "{title}" on an untitled live
		stem = creator + " - " + at.Format("2006-01-02 15-04-05")
	}
	if reservedRe.MatchString(stem) {
		stem = "_" + stem
	}
	// These endings mark in-progress or helper files, which the library hides.
	lower := strings.ToLower(stem)
	for _, suffix := range []string{"_flv", ".tmp", ".partial", ".scrub", ".scrub-v2", ".scrub-v3", ".scrub-v4"} {
		if strings.HasSuffix(lower, suffix) {
			return stem + "_"
		}
	}
	return stem
}

// ClipStem names a clip after its source: "x" becomes "x - clip", and a clip
// of a clip counts up ("x - clip 2") instead of stacking suffixes.
func ClipStem(source string) string {
	if m := clipSuffixRe.FindStringSubmatch(source); m != nil {
		n := 1
		if m[2] != "" {
			n, _ = strconv.Atoi(m[2])
		}
		return fmt.Sprintf("%s - clip %d", m[1], n+1)
	}
	return source + " - clip"
}

// CreatorFolder reduces a username to a safe single path component.
func CreatorFolder(user string) (string, error) {
	raw := strings.TrimSpace(user)
	if raw == "" || strings.Contains(raw, "..") || strings.ContainsAny(raw, `/\`) || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("unsafe username for output path: %q", user)
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	safe := b.String()
	if safe == "" || safe == "." {
		return "", fmt.Errorf("unsafe username for output path: %q", user)
	}
	return safe, nil
}

// LegacyCreator extracts the username from a pre-template name
// (TK_<user>_2006.01.02_15-04-05...), or "".
func LegacyCreator(name string) string {
	if m := legacyNameRe.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if !allowedRune(r) {
			return ' '
		}
		return r
	}, s)
}

// tidy collapses whitespace and the separators an empty placeholder leaves
// behind, and trims endings Windows would drop.
func tidy(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = dashRunRe.ReplaceAllString(s, " - ")
	return strings.Trim(s, " .-")
}

func truncate(s string, units int) string {
	n := 0
	for i, r := range s {
		n += max(1, utf16.RuneLen(r))
		if n > units {
			return s[:i]
		}
	}
	return s
}
