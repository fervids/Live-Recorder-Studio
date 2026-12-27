package main

import (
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
