package updater

import "testing"

func TestSemVerCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"2.0.0", "1.9.9", 1},
		{"1.0.0-rc.1", "1.0.0", -1},
		{"1.0.0", "1.0.0-rc.1", 1},
		{"1.0.0-rc.2", "1.0.0-rc.1", 1},
		{"1.0.0-rc.1", "1.0.0-rc.1", 0},
		{"1.0.0-alpha", "1.0.0-beta", -1},
		{"1.0.0+build.2", "1.0.0+build.1", 0},
	}
	for _, c := range cases {
		va, oka := ParseSemVer(c.a)
		vb, okb := ParseSemVer(c.b)
		if !oka || !okb {
			t.Fatalf("parse failed: %s / %s", c.a, c.b)
		}
		if got := va.Compare(vb); got != c.want {
			t.Errorf("Compare(%s,%s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestUpgradeType(t *testing.T) {
	cases := []struct {
		cand, cur string
		want      string
	}{
		{"2.0.0", "1.0.0", "major"},
		{"1.1.0", "1.0.0", "minor"},
		{"1.0.1", "1.0.0", "patch"},
		{"1.0.0-rc.1", "1.0.0", "prerelease"},
	}
	for _, c := range cases {
		if got := UpgradeType(c.cand, c.cur); got != c.want {
			t.Errorf("UpgradeType(%s,%s) = %s, want %s", c.cand, c.cur, got, c.want)
		}
	}
}
