// TikTok Live Recorder Studio — Go port entry point (Phase 1).
//
// Embeds the existing web UI, serves the loopback HTTP API from the same
// SQLite state the Python app uses, and shows it in a MyGo window.
// TLR_HEADLESS=1 serves HTTP only (tests, parity oracle, development).
package main

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo"

	"github.com/fervids/Live-Recorder-Studio/internal/paths"
	"github.com/fervids/Live-Recorder-Studio/internal/server"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/stream"
	"github.com/fervids/Live-Recorder-Studio/internal/updater"
)

//go:embed all:src/gui/webapp/web
var webEmbed embed.FS

// trayIconPNG is the 32x32 tray icon (scripts/make_mygo_icon.py). Without
// TrayOptions.Icon, Windows shows a blank slot in the overflow tray.
//go:embed assets/tray-icon.png
var trayIconPNG []byte

func testBuild() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("TLR_TEST_BUILD")))
	switch v {
	case "1", "true", "yes", "on":
		return true
	}
	if _, err := os.Stat(filepath.Join(paths.ExeDir(), "test_build")); err == nil {
		return true
	}
	return false
}

func appRoot() string {
	if v := strings.TrimSpace(os.Getenv("TLR_APP_ROOT")); v != "" {
		return v
	}
	return paths.ExeDir()
}

func main() {
	log.SetFlags(log.LstdFlags)

	dataDir := paths.EnsureAppDataDir()
	st, err := store.Open(paths.StateDBPath())
	if err != nil {
		log.Fatalf("open state store: %v", err)
	}
	defer st.Close()

	appState := state.New(st, dataDir, paths.CookiesPath())
	webFS, err := fs.Sub(webEmbed, "src/gui/webapp/web")
	if err != nil {
		log.Fatalf("web assets: %v", err)
	}
	srv := server.New(appState, webFS, testBuild(), appRoot())
	upd := updater.NewManager(state.Version)
	upd.OnBroadcast = func(kind string, payload map[string]any) {
		appState.Broadcast(kind, payload)
	}
	upd.OnSaveLastCheck = func(ts string) { appState.SetUpdateLastCheck(ts) }
	// Signed updates (packaged builds only; MyGo's Enabled is false for
	// plain `go build` binaries, which keep the GitHub check-only path).
	mygo.App.SetVersion(state.Version)
	var pendingMu sync.Mutex
	var pendingUpdate *mygo.Update
	upd.SignedEnabled = mygo.Updater.Enabled
	upd.SignedCheck = func(ctx context.Context) (*updater.SignedUpdate, error) {
		u, err := mygo.Updater.Check(ctx)
		pendingMu.Lock()
		pendingUpdate = u
		pendingMu.Unlock()
		if err != nil || u == nil {
			return nil, err
		}
		return &updater.SignedUpdate{Version: u.Version, Notes: u.Notes, Date: u.Date}, nil
	}
	upd.SignedInstall = func(ctx context.Context, progress func(downloaded, total int64)) error {
		pendingMu.Lock()
		u := pendingUpdate
		pendingMu.Unlock()
		if u == nil {
			return errors.New("no signed update staged; check for updates again")
		}
		if err := u.Install(ctx, progress); err != nil {
			return err
		}
		pendingMu.Lock()
		pendingUpdate = nil
		pendingMu.Unlock()
		return nil
	}
	headless := os.Getenv("TLR_HEADLESS") == "1"
	upd.OnInstalled = func() {
		if !headless {
			mygo.App.Relaunch()
		}
	}
	srv.Updater = upd
	if rolled := mygo.Updater.RolledBack(); rolled != "" {
		appState.Log("warn", "The previous update to v"+rolled+" failed to start and was rolled back.")
	}
	stream.ResetShutdown()
	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 12 * time.Second,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	url := "http://" + ln.Addr().String() + "/"
	go func() {
		if err := httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("http serve: %v", err)
		}
	}()
	log.Printf("TikTok Live Recorder UI running at %s", url)
	appState.Start()
	if appState.SettingBool("update_check_enabled", true) {
		upd.StartCheck(state.Version, true)
	}

	if os.Getenv("TLR_HEADLESS") == "1" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		<-ctx.Done()
		appState.Shutdown()
		stream.SignalShutdown()
		stream.CloseSessions()
		_ = httpServer.Shutdown(context.Background())
		return
	}

	title := "TikTok Live Recorder — Studio"
	if srv.TestBuild {
		title += " — TEST BUILD"
	}
	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           title,
			URL:             url,
			Width:           1480,
			Height:          940,
			MinWidth:        900,
			MinHeight:       600,
			BackgroundColor: "#101827",
		})
		quitting := false
		win.OnClose(func(e *mygo.CloseEvent) {
			if !quitting {
				e.PreventDefault()
				win.Hide()
			}
		})
		tray, err := mygo.NewTray(mygo.TrayOptions{
			Icon:    trayIconPNG,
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
			tray.OnClick(func() { win.Show(); win.Focus() })
		}
		mygo.App.OnQuit(func() {
			appState.Shutdown()
			stream.SignalShutdown()
			stream.CloseSessions()
			_ = httpServer.Shutdown(context.Background())
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
