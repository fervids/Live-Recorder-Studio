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
		{
			path: `C:\Videos\dir, with comma\rec,001.mp4`,
			want: `explorer.exe /select,"C:\Videos\dir, with comma\rec,001.mp4"`,
		},
		{
			path: `C:\Videos\café 日本語 🎬\rec_é_🎬.mp4`,
			want: `explorer.exe /select,"C:\Videos\café 日本語 🎬\rec_é_🎬.mp4"`,
		},
	}
	for _, tt := range tests {
		got := revealCommandLine(tt.path)
		if got != tt.want {
			t.Errorf("revealCommandLine(%q) = %q, want %q", tt.path, got, tt.want)
		}
		attr := revealSysProcAttr(got)
		if attr.HideWindow {
			t.Errorf("revealSysProcAttr(%q).HideWindow = true, want false (hides Explorer window)", got)
		}
		if attr.CmdLine != got {
			t.Errorf("revealSysProcAttr(%q).CmdLine = %q, want %q", got, attr.CmdLine, got)
		}
	}
}
