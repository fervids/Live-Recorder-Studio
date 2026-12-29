//go:build windows

package server

import "testing"

func TestRevealCommandLine(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{
			path: `C:\Videos\dir with space\recording.mp4`,
			want: `explorer.exe /select,"C:\Videos\dir with space\recording.mp4"`,
		},
		{
			path: `C:\Videos\recording.mp4`,
			want: `explorer.exe /select,"C:\Videos\recording.mp4"`,
		},
	}
	for _, tt := range tests {
		if got := revealCommandLine(tt.path); got != tt.want {
			t.Errorf("revealCommandLine(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}
