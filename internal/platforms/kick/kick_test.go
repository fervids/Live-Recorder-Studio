package kickplatform

import (
	"testing"
)

func TestParseInput(t *testing.T) {
	cases := []struct {
		in   string
		user string
		ok   bool
	}{
		{"trainwreckstv", "trainwreckstv", true},
		{"https://kick.com/trainwreckstv", "trainwreckstv", true},
		{"kick.com/xqc/livestreams", "xqc", true},
		{"", "", false},
		{"has space", "", false},
	}
	for _, c := range cases {
		u, _, ok := KickProvider{}.ParseInput(c.in)
		if ok != c.ok || u != c.user {
			t.Errorf("ParseInput(%q) = (%q,%v), want (%q,%v)", c.in, u, ok, c.user, c.ok)
		}
	}
}
