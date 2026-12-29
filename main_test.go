package main

import (
	"os"
	"strings"
	"testing"
)

func TestLoadReleaseNotes(t *testing.T) {
	notes := loadReleaseNotes("8.2.8")
	if !strings.Contains(notes, "Removed the X (Twitter) broadcast recorder") {
		t.Fatalf("expected curated 8.2.8 highlights, got %q", notes[:min(120, len(notes))])
	}
	if strings.Contains(notes, "## 8.2.7") || strings.Contains(notes, "## Download") {
		t.Fatal("release notes leaked another section or download boilerplate")
	}
	if got := loadReleaseNotes("v8.2.7"); !strings.Contains(got, "Anonymous telemetry") {
		t.Fatalf("expected 8.2.7 highlights, got %q", got)
	}
	for _, bad := range []string{"", "nope", "../../etc/passwd", "8.2"} {
		if got := loadReleaseNotes(bad); got != "" {
			t.Errorf("loadReleaseNotes(%q) = %q, want empty", bad, got)
		}
	}
}

func TestTakeSilentRelaunchMarker(t *testing.T) {
	t.Setenv("TLR_AUTO_UPDATE", "1")
	t.Setenv("TLR_RELAUNCH", "1")
	silent, relaunch := takeSilentRelaunchMarker()
	if !silent || !relaunch {
		t.Fatal("markers not detected")
	}
	for _, key := range []string{"TLR_AUTO_UPDATE", "TLR_RELAUNCH"} {
		if _, ok := os.LookupEnv(key); ok {
			t.Fatalf("%s was not cleared", key)
		}
	}
	silent, relaunch = takeSilentRelaunchMarker()
	if silent || relaunch {
		t.Fatal("cleared markers detected again")
	}
}

func TestSilentRelaunchStale(t *testing.T) {
	cases := []struct {
		silent        bool
		seen, current string
		want          bool
	}{
		{false, "8.2.8", "8.2.8", false},
		{true, "8.2.8", "8.2.8", true},
		{true, "", "8.2.8", true},
		{true, "8.2.8", "8.3.0", false},
	}
	for _, c := range cases {
		if got := silentRelaunchStale(c.silent, c.seen, c.current); got != c.want {
			t.Errorf("silentRelaunchStale(%v, %q, %q) = %v, want %v", c.silent, c.seen, c.current, got, c.want)
		}
	}
}
