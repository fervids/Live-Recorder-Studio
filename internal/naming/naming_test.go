package naming

import (
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

var at = time.Date(2026, 12, 30, 14, 5, 9, 0, time.UTC)

func TestRender(t *testing.T) {
	cases := []struct{ template, title, want string }{
		{"", "ignored", "alice - 2026-12-30 14-05-09"},
		{"{nope}", "", "alice - 2026-12-30 14-05-09"},
		{"{date} {time} - {title}", "Q&A: ask / me?", "2026-12-30 14-05-09 - Q&A ask me"},
		{"{creator} - {title} - {date}", "", "alice - 2026-12-30"},
		{"{creator} - {title}", "夜のライブ 🎉", "alice - 夜のライブ 🎉"},
		{"{title}", " ... ", "alice - 2026-12-30 14-05-09"},
		{"{title}", "100% [new]", "100 new"},
		{"{title}", "CON", "_CON"},
		{"{title}", "take.tmp", "take.tmp_"},
		{"{title}", "raw_flv", "raw_flv_"},
		{"{title}", "abc\u202egpj\x00\r\n", "abc gpj"},
		{"{title}", "{date}", "{date}"}, // titles are never expanded
	}
	for _, tc := range cases {
		if got := Render(tc.template, "alice", tc.title, at); got != tc.want {
			t.Errorf("Render(%q, %q) = %q, want %q", tc.template, tc.title, got, tc.want)
		}
	}
	long := Render("{title} {title} {title} {title}", "alice", strings.Repeat("🎉", 200), at)
	if n := len(utf16.Encode([]rune(long))); n > MaxStem {
		t.Errorf("long name = %d UTF-16 units, want <= %d", n, MaxStem)
	}
}

func TestValidateTemplate(t *testing.T) {
	for _, ok := range []string{"", DefaultTemplate, "{date}_{time}_{creator}", "Live {title}"} {
		if err := ValidateTemplate(ok); err != nil {
			t.Errorf("ValidateTemplate(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"fixed", "{user}", "{creator}/{date}", `..\{date}`, "{creator", "{date}%d", "{date}" + strings.Repeat("x", 200)} {
		if ValidateTemplate(bad) == nil {
			t.Errorf("ValidateTemplate(%q) accepted", bad)
		}
	}
}

func TestClipStem(t *testing.T) {
	for in, want := range map[string]string{
		"alice":            "alice - clip",
		"alice - clip":     "alice - clip 2",
		"alice - clip-2":   "alice - clip 3",
		"alice - clip 9":   "alice - clip 10",
		"TK_alice_x_trim":  "TK_alice_x_trim - clip",
		"alice - clipping": "alice - clipping - clip",
	} {
		if got := ClipStem(in); got != want {
			t.Errorf("ClipStem(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLegacyCreator(t *testing.T) {
	if got := LegacyCreator("TK_a_b.c_2026.12.30_01-02-03_trim.mp4"); got != "a_b.c" {
		t.Errorf("LegacyCreator = %q", got)
	}
	if got := LegacyCreator("holiday.mp4"); got != "" {
		t.Errorf("LegacyCreator(unrelated) = %q", got)
	}
}
