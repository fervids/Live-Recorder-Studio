package updater

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// SemVer is a parsed semantic version. Pre is the pre-release identifier
// (without the leading '-') and Build is the build metadata (without the
// leading '+'). Build metadata never affects ordering.
type SemVer struct {
	Major, Minor, Patch int
	Pre                 string
	Build               string
}

var semverRe = regexp.MustCompile(
	`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.\-]+))?(?:\+([0-9A-Za-z.\-]+))?$`,
)

// ParseSemVer parses a version string into a SemVer. It accepts an optional
// leading 'v', a pre-release suffix ('-rc.1') and build metadata ('+build').
func ParseSemVer(value string) (SemVer, bool) {
	m := semverRe.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return SemVer{}, false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	return SemVer{Major: maj, Minor: min, Patch: pat, Pre: m[4], Build: m[5]}, true
}

// String renders the version without a leading 'v'. Build metadata is included.
func (v SemVer) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	if v.Build != "" {
		s += "+" + v.Build
	}
	return s
}

// Compare returns -1, 0 or 1 depending on whether v is less than, equal to
// or greater than other, following SemVer 2.0.0 precedence rules.
func (v SemVer) Compare(other SemVer) int {
	if v.Major != other.Major {
		if v.Major < other.Major {
			return -1
		}
		return 1
	}
	if v.Minor != other.Minor {
		if v.Minor < other.Minor {
			return -1
		}
		return 1
	}
	if v.Patch != other.Patch {
		if v.Patch < other.Patch {
			return -1
		}
		return 1
	}
	// A version without a pre-release has higher precedence than one with.
	if v.Pre == "" && other.Pre != "" {
		return 1
	}
	if v.Pre != "" && other.Pre == "" {
		return -1
	}
	if v.Pre == other.Pre {
		return 0
	}
	// Lexical comparison of dot-separated identifiers, numeric identifiers
	// compared numerically.
	va := strings.Split(v.Pre, ".")
	vb := strings.Split(other.Pre, ".")
	n := len(va)
	if len(vb) < n {
		n = len(vb)
	}
	for i := 0; i < n; i++ {
		a, aNum := asIdent(va[i])
		b, bNum := asIdent(vb[i])
		switch {
		case aNum && bNum:
			if a < b {
				return -1
			}
			if a > b {
				return 1
			}
		case aNum && !bNum:
			return -1 // numeric < non-numeric
		case !aNum && bNum:
			return 1
		default:
			if va[i] < vb[i] {
				return -1
			}
			if va[i] > vb[i] {
				return 1
			}
		}
	}
	if len(va) < len(vb) {
		return -1
	}
	if len(va) > len(vb) {
		return 1
	}
	return 0
}

func asIdent(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// IsNewerSemVer reports whether candidate is strictly newer than current.
func IsNewerSemVer(candidate, current string) bool {
	cv, cok := ParseSemVer(candidate)
	ov, ook := ParseSemVer(current)
	if !cok || !ook {
		return false
	}
	return cv.Compare(ov) > 0
}

// UpgradeType classifies the difference between candidate and current.
// Returns one of "major", "minor", "patch", "prerelease" or "".
func UpgradeType(candidate, current string) string {
	cv, cok := ParseSemVer(candidate)
	ov, ook := ParseSemVer(current)
	if !cok || !ook {
		return ""
	}
	if cv.Major != ov.Major {
		return "major"
	}
	if cv.Minor != ov.Minor {
		return "minor"
	}
	if cv.Patch != ov.Patch {
		return "patch"
	}
	if cv.Pre != ov.Pre {
		return "prerelease"
	}
	return ""
}
