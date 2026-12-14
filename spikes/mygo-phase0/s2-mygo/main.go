// S2 spike: minimal MyGo window in front of the existing Python backend.
// Proves the pywebview half of launcher.py can be replaced: window, tray,
// hide-on-close. The page/backend are untouched.
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
)

func backendURL() string {
	if v := os.Getenv("SPIKE_URL"); v != "" {
		return v
	}
	portFile := filepath.Join("..", "port.txt")
	data, err := os.ReadFile(portFile)
	if err != nil {
		log.Fatalf("read backend port (%s): %v", portFile, err)
	}
	return "http://127.0.0.1:" + strings.TrimSpace(string(data)) + "/"
}

func main() {
	url := backendURL()
	fmt.Println("S2 window URL:", url)

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "TikTok Live Recorder — Studio",
			URL:             url,
			Width:           1480,
			Height:          940,
			MinWidth:        900,
			MinHeight:       600,
			BackgroundColor: "#101827",
		})

		// Hide-to-tray on close, tray Quit really quits: replaces the
		// ctypes tray + closing handler in launcher.py.
		quitting := false
		var tray *mygo.Tray
		win.OnClose(func(e *mygo.CloseEvent) {
			if !quitting {
				e.PreventDefault()
				win.Hide()
			}
		})
		t, err := mygo.NewTray(mygo.TrayOptions{
			ToolTip: "TikTok Live Recorder — running in background",
			Menu: mygo.NewMenu([]*mygo.MenuItem{
				{Label: "Open", Click: func(item *mygo.MenuItem, w *mygo.Window) { win.Show(); win.Focus() }},
				mygo.Separator(),
				{Label: "Quit", Click: func(item *mygo.MenuItem, w *mygo.Window) {
					quitting = true
					mygo.App.Quit()
				}},
			}),
		})
		if err != nil {
			log.Println("tray:", err)
		} else {
			tray = t
			t.OnClick(func() { win.Show(); win.Focus() })
		}
		_ = tray
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
