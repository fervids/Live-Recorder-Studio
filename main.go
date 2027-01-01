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
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo"

	"github.com/fervids/Live-Recorder-Studio/internal/paths"
	_ "github.com/fervids/Live-Recorder-Studio/internal/platforms/tiktok"
	"github.com/fervids/Live-Recorder-Studio/internal/server"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/stream"
	"github.com/fervids/Live-Recorder-Studio/internal/updater"
)

//go:embed all:web
var webEmbed embed.FS

// Bundled release notes so "See what's new" and the post-update welcome work
// offline or after a restart. CHANGELOG.md holds clean, versioned highlights
// (generated from docs/releases by scripts/release-notes.ps1 for MyGo too).
//
//go:embed CHANGELOG.md
var changelogMD string

//go:embed docs/releases/*.md
var releaseNotesFS embed.FS

var versionFileRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)

// previewOriginCount is the number of extra loopback listeners dedicated to
// preview media. Chromium allows 6 concurrent HTTP/1.1 connections per
// origin; 12 auxiliary origins yield 72 stream slots (36 tiles fit even with
// HLS playlist/segment bursts) without touching the main page/SSE origin.
const previewOriginCount = 12

func loadReleaseNotes(version string) string {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if !versionFileRe.MatchString(version) {
		return ""
	}
	// Prefer the curated "## <version>" section from CHANGELOG.md: no
	// download boilerplate inside the app, where the user already has it.
	var out []string
	found := false
	for _, line := range strings.Split(strings.ReplaceAll(changelogMD, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "## ") {
			if found {
				break
			}
			fields := strings.Fields(strings.TrimPrefix(line, "## "))
			if len(fields) > 0 && strings.TrimPrefix(fields[0], "v") == version {
				found = true
			}
			continue
		}
		if found {
			out = append(out, line)
		}
	}
	notes := strings.TrimSpace(strings.Join(out, "\n"))
	if notes != "" {
		return notes
	}
	data, err := fs.ReadFile(releaseNotesFS, "docs/releases/v"+version+".md")
	if err != nil {
		return ""
	}
	return string(data)
}

// trayIconPNG is the 32x32 tray icon. Without TrayOptions.Icon, Windows
// shows a blank slot in the overflow tray.
//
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

// takeSilentRelaunchMarker reads and clears the markers set before a post-update
// relaunch; a silent one starts tray-only and skips What's New.
func takeSilentRelaunchMarker() (silent, relaunch bool) {
	silent = os.Getenv("TLR_AUTO_UPDATE") == "1"
	relaunch = os.Getenv("TLR_RELAUNCH") == "1"
	_ = os.Unsetenv("TLR_AUTO_UPDATE")
	_ = os.Unsetenv("TLR_RELAUNCH")
	return silent, relaunch
}

// silentRelaunchStale reports whether a silently relaunched process came back
// without a new version, so the update did not apply and it must not try to
// auto-relaunch again.
func silentRelaunchStale(silent bool, seenVersion, current string) bool {
	return silent && (seenVersion == "" || seenVersion == current)
}

func main() {
	log.SetFlags(log.LstdFlags)

	headless := os.Getenv("TLR_HEADLESS") == "1"
	silentRelaunch, relaunchRequested := takeSilentRelaunchMarker()

	dataDir := paths.EnsureAppDataDir()
	// Single instance per data dir: a second launch signals the running
	// instance to show its window instead of opening another window (and
	// a second writer on the same database). Post-update relaunches may
	// overlap the old process's exit, so they retry briefly for the lock.
	releaseLock, acquired, lockErr := acquireInstanceLock(dataDir)
	if lockErr != nil {
		log.Printf("single-instance lock unavailable (%v); continuing without it", lockErr)
		releaseLock, acquired = nil, false
	}
	if releaseLock == nil && !acquired && lockErr == nil {
		if relaunchRequested {
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) && !acquired {
				time.Sleep(250 * time.Millisecond)
				releaseLock, acquired, _ = acquireInstanceLock(dataDir)
			}
		}
		if !acquired {
			signalExistingInstance(dataDir)
			return
		}
	}
	if releaseLock != nil {
		defer releaseLock()
	}
	st, err := store.Open(paths.StateDBPath())
	if err != nil {
		log.Fatalf("open state store: %v", err)
	}
	defer st.Close()

	appState := state.New(st, dataDir, paths.CookiesPath())
	// Test builds never contribute telemetry to the production collector.
	appState.SetTelemetryDisabledByBuild(testBuild())
	seenVersion := appState.SettingString("update_last_seen_version")
	staleSilentRelaunch := silentRelaunchStale(silentRelaunch, seenVersion, state.Version)
	webFS, err := fs.Sub(webEmbed, "web")
	if err != nil {
		log.Fatalf("web assets: %v", err)
	}
	srv := server.New(appState, webFS, testBuild(), appRoot())
	var showWindowFn func()
	if !headless {
		srv.OnShowWindow = func() {
			if showWindowFn != nil {
				showWindowFn()
			}
		}
	}
	upd := updater.NewManager(state.Version)
	upd.OnBroadcast = func(kind string, payload map[string]any) {
		appState.Broadcast(kind, payload)
	}
	upd.OnSaveLastCheck = func(ts string) { appState.SetUpdateLastCheck(ts) }
	upd.OnSaveUpdateField = appState.SetUpdateMeta
	upd.OnActiveRecordings = srv.ActiveRecordingNames
	upd.ReleaseNotes = loadReleaseNotes
	var mainWin *mygo.Window
	var windowMu sync.RWMutex
	var relaunchMu sync.Mutex
	autoRelaunchPending := false // guarded by relaunchMu
	userQuitting := false        // guarded by relaunchMu
	clearAutoMarkersLocked := func() {
		_ = os.Unsetenv("TLR_AUTO_UPDATE")
		_ = os.Unsetenv("TLR_RELAUNCH")
	}
	clearAutoMarkers := func() {
		relaunchMu.Lock()
		clearAutoMarkersLocked()
		relaunchMu.Unlock()
	}
	if !headless && !staleSilentRelaunch {
		upd.OnWindowHidden = func() bool {
			windowMu.RLock()
			w := mainWin
			windowMu.RUnlock()
			return w != nil && !w.IsVisible()
		}
		upd.OnSilentRelaunch = func(string) {
			// Decide on the UI thread so a tray Quit click and this relaunch
			// can't interleave.
			mygo.RunOnMain(func() {
				relaunchMu.Lock()
				defer relaunchMu.Unlock()
				if userQuitting {
					return
				}
				_ = os.Setenv("TLR_AUTO_UPDATE", "1")
				_ = os.Setenv("TLR_RELAUNCH", "1")
				autoRelaunchPending = true
				mygo.App.Relaunch()
			})
		}
	}
	srv.ReleaseNotes = loadReleaseNotes
	srv.NativeMica = !headless && nativeMicaSupported()
	// showAppearance gives the window the light or dark title bar and the
	// Windows material that match the saved settings.
	showAppearance := func(settings map[string]any) {
		theme, _ := settings["theme"].(string)
		source := mygo.ThemeDark
		if state.Themes[theme] {
			source = mygo.ThemeLight
		}
		mygo.Theme.SetSource(source)
		windowMu.Lock()
		win := mainWin
		windowMu.Unlock()
		if win == nil || !srv.NativeMica {
			return
		}
		if settings["window_material"] == "mica" {
			win.SetVibrancy(mygo.VibrancyMica)
		} else {
			win.SetVibrancy(mygo.VibrancyNone)
		}
	}
	srv.OnSettingsSaved = func(settings map[string]any) {
		if !headless {
			showAppearance(settings)
		}
		upd.SetAutoCheckEnabled(settings["update_check_enabled"] != false)
	}
	upd.RestoreMeta(
		appState.SettingString("update_staged_version"),
		appState.SettingString("update_notes"),
		appState.SettingString("update_notes_version"),
	)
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
	upd.OnInstalled = func() {
		if !headless {
			// A manual install/restart is never vetoed by the auto-apply guard.
			relaunchMu.Lock()
			autoRelaunchPending = false
			_ = os.Unsetenv("TLR_AUTO_UPDATE")
			// The relaunched instance may start before this process has
			// released the single-instance lock; the marker tells it to wait.
			_ = os.Setenv("TLR_RELAUNCH", "1")
			relaunchMu.Unlock()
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
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		writeInstanceInfo(dataDir, tcpAddr.Port)
		defer removeInstanceInfo(dataDir)
	}
	go func() {
		if err := httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("http serve: %v", err)
		}
	}()
	// Dedicated loopback origins for preview streams so many tiles are not
	// capped by Chromium's 6-connections-per-origin limit (one connection is
	// held by the main origin's SSE stream).
	previewHandler := srv.PreviewOriginHandler()
	auxServers := make([]*http.Server, 0, previewOriginCount)
	auxOrigins := make([]string, 0, previewOriginCount)
	for i := 0; i < previewOriginCount; i++ {
		pln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			for _, ps := range auxServers {
				_ = ps.Close()
			}
			_ = ln.Close()
			log.Fatalf("listen preview origin: %v", err)
		}
		ps := &http.Server{
			Handler:           previewHandler,
			ReadHeaderTimeout: 12 * time.Second,
		}
		auxOrigins = append(auxOrigins, "http://"+pln.Addr().String())
		auxServers = append(auxServers, ps)
		go func(s *http.Server, l net.Listener) {
			if err := s.Serve(l); err != nil && err != http.ErrServerClosed {
				log.Printf("preview http serve: %v", err)
			}
		}(ps, pln)
	}
	srv.SetPreviewOrigins("http://"+ln.Addr().String(), auxOrigins)
	shutdownHTTP := func() {
		srv.ClosePhone()
		for _, ps := range auxServers {
			_ = ps.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			_ = httpServer.Close()
		}
	}
	log.Printf("TikTok Live Recorder UI running at %s", url)
	appState.Start()
	srv.StartPhoneAccess()
	// Show release notes once after a version change (an update was applied).
	if silentRelaunch {
		// The update applied itself in the background; don't ambush the user
		// later with the popup. Notes stay under Settings -> What's new.
		appState.SetUpdateMeta("update_last_seen_version", state.Version)
	} else if seenVersion == "" {
		appState.SetUpdateMeta("update_last_seen_version", state.Version)
	} else if seenVersion != state.Version {
		appState.SetUpdateMeta("update_last_seen_version", state.Version)
		srv.SetWhatsNew(map[string]any{
			"version":          state.Version,
			"previous_version": seenVersion,
			"notes":            upd.NotesFor(state.Version),
		})
	}
	autoCheckEnabled := appState.SettingBool("update_check_enabled", true)
	// Sync the saved setting before checks start so silent auto-apply honors it.
	upd.SetAutoCheckEnabled(autoCheckEnabled)
	if autoCheckEnabled {
		// SetAutoCheckEnabled(true) already starts the ticker and, because
		// NewManager defaults to on, skips the immediate check.
		upd.StartCheck(state.Version, true)
	}

	if headless {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		<-ctx.Done()
		appState.Shutdown()
		stream.SignalShutdown()
		stream.CloseSessions()
		shutdownHTTP()
		return
	}

	title := "TikTok Live Recorder — Studio"
	if srv.TestBuild {
		title += " — TEST BUILD"
	}
	mygo.App.WhenReady(func() {
		material := mygo.VibrancyNone
		if srv.NativeMica {
			// Windows only shows a material in a window created with one, so it
			// is always created with Mica and showAppearance turns it off.
			material = mygo.VibrancyMica
		}
		win := mygo.NewWindow(mygo.WindowOptions{
			Vibrancy:        material,
			Title:           title,
			URL:             url,
			Width:           1480,
			Height:          940,
			MinWidth:        900,
			MinHeight:       600,
			BackgroundColor: "#101827",
			Hidden:          silentRelaunch,
		})
		windowMu.Lock()
		mainWin = win
		windowMu.Unlock()
		showAppearance(appState.SettingsSnapshot())
		showWindowFn = func() { win.Show(); win.Focus() }
		quitting := false
		win.OnClose(func(e *mygo.CloseEvent) {
			if !quitting {
				e.PreventDefault()
				win.Hide()
			}
		})
		// An app quit must close windows for real, not hide them: MyGo
		// runs OnBeforeQuit before closing windows as part of Quit and
		// Relaunch (the post-update restart). Without this, the
		// hide-on-close handler above vetoes the quit, Relaunch silently
		// does nothing, and the old version keeps running in the tray
		// with the new binary sitting unlaunched on disk. A cancelled
		// quit restores hide-on-close.
		mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
			if e.SessionEnding {
				relaunchMu.Lock()
				autoRelaunchPending = false
				relaunchMu.Unlock()
				quitting = true
				return
			}
			// An auto relaunch re-checks right before quitting: a recording
			// that just started (or a window the user reopened) cancels the
			// quit, and the updater retries once hidden and idle again.
			relaunchMu.Lock()
			pending := autoRelaunchPending
			autoRelaunchPending = false
			userQuit := userQuitting
			relaunchMu.Unlock()
			if pending && !userQuit && !quitting && !upd.AutoApplyAllowed() {
				clearAutoMarkers()
				e.PreventDefault()
				go upd.RetryAutoApply()
				return
			}
			quitting = true
		})
		mygo.App.OnQuitCanceled(func() {
			quitting = false
			relaunchMu.Lock()
			autoRelaunchPending = false
			userQuitting = false
			clearAutoMarkersLocked()
			relaunchMu.Unlock()
		})
		tray, err := mygo.NewTray(mygo.TrayOptions{
			Icon:    trayIconPNG,
			ToolTip: "TikTok Live Recorder — running in background",
			Menu: mygo.NewMenu([]*mygo.MenuItem{
				{Label: "Open", Click: func(item *mygo.MenuItem, w *mygo.Window) { win.Show(); win.Focus() }},
				mygo.Separator(),
				{Label: "Quit", Click: func(item *mygo.MenuItem, w *mygo.Window) {
					quitting = true
					relaunchMu.Lock()
					userQuitting = true
					autoRelaunchPending = false
					clearAutoMarkersLocked()
					relaunchMu.Unlock()
					upd.CancelAutoApply()
					mygo.App.Quit()
				}},
			}),
		})
		if err != nil {
			log.Println("tray:", err)
		} else {
			tray.OnClick(func() { win.Show(); win.Focus() })
		}
		if silentRelaunch {
			// A tray-only start may never show a window, so confirm the update
			// here instead of letting MyGo roll it back on the next start.
			mygo.Updater.ConfirmStart()
		}
		mygo.App.OnQuit(func() {
			appState.Shutdown()
			stream.SignalShutdown()
			stream.CloseSessions()
			shutdownHTTP()
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
