"""Launcher: start the local API server and open a native WebView2 window."""
from __future__ import annotations

import os
import shutil
import subprocess
import sys
import threading
import time
import urllib.request
import webbrowser
from pathlib import Path

from gui.webapp.paths import ensure_app_data_dir
from gui.webapp.server import (
    VERSION,
    serve_background,
    stop_cookie_import,
    test_build,
    ui_alive,
)
from gui.webapp.updater import UPDATER
from utils.logger_manager import logger

WINDOW_TITLE = "TikTok Live Recorder — Studio"
BROWSER_FALLBACK_ENV = "TLR_ALLOW_BROWSER_FALLBACK"
TEST_BUILD_SUFFIX = " — TEST BUILD"

# Rendered into the boot page ("Starting Studio…") when the running app is a
# test build, so the notice is visible before the Studio itself loads.
_BOOT_TEST_NOTE = (
    '<div class="boot-test" role="status" aria-live="polite">'
    "&#9888; TEST BUILD — experimental build from the testing branch, expect bugs"
    "</div>"
)


def _wait_for_server(base_url: str, timeout: float = 20.0) -> bool:
    """Poll the loopback API until it answers before opening any window.

    A cold start can take a moment to enter the server's accept loop. Opening
    the window first produces an ugly "127.0.0.1 refused to connect" page,
    which looks like a broken or malicious app.
    """
    health = base_url.rstrip("/") + "/api/health"
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            with urllib.request.urlopen(health, timeout=1.0) as response:
                if getattr(response, "status", 200) == 200:
                    return True
        except Exception:
            pass
        time.sleep(0.15)
    return False


def _runtime_dir() -> Path:
    """Stable, per-user folder for browser profiles and the boot page.

    Never use ``%TEMP%`` here: Windows SilentCleanup deletes idle temp files,
    and WebView2 profiles stored in Temp are a well-known source of
    ``ERR_FILE_NOT_FOUND`` / cache failures on first run.
    """
    path = ensure_app_data_dir() / "runtime"
    path.mkdir(parents=True, exist_ok=True)
    return path


def _sweep_old_runtime_files(root: Path, prefix: str, keep: Path | None, max_age_s: float) -> None:
    cutoff = time.time() - max_age_s
    for path in root.glob(prefix + "*"):
        if path == keep:
            continue
        try:
            if path.stat().st_mtime < cutoff:
                if path.is_dir():
                    shutil.rmtree(path, ignore_errors=True)
                else:
                    path.unlink(missing_ok=True)
        except OSError:
            pass


def _boot_url(api_url: str) -> tuple[str, Path]:
    """Write a self-contained startup page into the stable runtime folder.

    A failed top-level navigation makes Chromium render its own error page.
    Loading a local page keeps our own startup screen visible while the window
    probes the loopback API itself. The API base and favicon are baked in: some
    WebView2 builds drop the query string from ``file://`` URLs, and a plain
    image load works where cross-origin ``fetch`` is blocked.

    The file is deliberately **not** deleted on shutdown — a browser process
    may load it slightly later than our window call returns. Old boot pages
    are swept on the next launch instead.
    """
    web_dir = Path(__file__).resolve().parent / "web"
    template = web_dir / "loading.html"
    banner = web_dir / "banner.png"
    html = (template.read_text(encoding="utf-8")
            .replace("__API_BASE__", api_url.rstrip("/"))
            .replace("__FAVICON__", (web_dir / "favicon.svg").as_uri())
            .replace("__BANNER__", banner.as_uri() if banner.is_file()
                     else (web_dir / "favicon.svg").as_uri()))
    # Bake the test-build notice into the boot page as well: the Studio page
    # cannot show its banner until the API answers inside the window.
    if test_build():
        html = (html.replace("__BOOT_TEST__", TEST_BUILD_SUFFIX)
                    .replace("__BOOT_TEST_NOTE__", _BOOT_TEST_NOTE))
    else:
        html = html.replace("__BOOT_TEST__", "").replace("__BOOT_TEST_NOTE__", "")
    runtime = _runtime_dir()
    path = runtime / f"boot-{os.getpid()}.html"
    path.write_text(html, encoding="utf-8")
    _sweep_old_runtime_files(runtime, "boot-", path, 2 * 24 * 3600)
    return path.as_uri(), path


def _browser_fallback_disabled() -> bool:
    """True only when the user explicitly opts out of an Edge/Chrome window.

    A downloaded zip can carry Windows Mark-of-the-Web onto DLLs such as
    pythonnet's Python.Runtime.dll, which stops the native WebView2 window from
    starting. Falling back automatically keeps the app usable without asking
    people to unblock files they downloaded from the internet.
    """
    return os.environ.get(BROWSER_FALLBACK_ENV, "").strip().lower() in {
        "0", "false", "no", "off",
    }


def _edge_path() -> str | None:
    candidates = [
        shutil.which("msedge"),
        r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe",
        r"C:\Program Files\Microsoft\Edge\Application\msedge.exe",
        os.path.expandvars(r"%LOCALAPPDATA%\Microsoft\Edge\Application\msedge.exe"),
    ]
    for c in candidates:
        if c and Path(c).exists():
            return c
    return None


def _chrome_path() -> str | None:
    candidates = [
        shutil.which("chrome"),
        r"C:\Program Files\Google\Chrome\Application\chrome.exe",
        r"C:\Program Files (x86)\Google\Chrome\Application\chrome.exe",
    ]
    for c in candidates:
        if c and Path(c).exists():
            return c
    return None


def _cleanup_old_profiles(root: Path, keep: Path) -> None:
    """Remove UI profile folders left behind by earlier launches."""
    _sweep_old_runtime_files(root, "ui-", keep, 7 * 24 * 3600)


def _open_default_browser(url: str) -> bool:
    """Open the URL in the registered default browser; report real failure."""
    try:
        return bool(webbrowser.open(url))
    except Exception as exc:
        logger.warning("Default browser could not be opened: %s", exc)
        return False


def _shutdown(httpd, proc, profile: Path | None, boot_file: Path | None = None) -> None:
    """Release state, HTTP server, browser process and temp files.

    Every failure is logged rather than silently swallowed, and one failed
    step never prevents the remaining cleanup steps from running.
    """
    try:
        from gui.webapp.state import STATE

        shutdown = getattr(STATE, "shutdown", None)
        if callable(shutdown):
            shutdown()
    except Exception as exc:
        logger.warning("State shutdown failed: %s", exc)

    try:
        from gui.webapp.stream import signal_shutdown as _signal_stream_shutdown

        # Preview pipes poll this flag at every loop iteration; setting it
        # before closing the server makes in-flight previews stop promptly
        # instead of lingering in socket reads until their timeouts.
        _signal_stream_shutdown()
    except Exception as exc:
        logger.warning("Preview stream shutdown signal failed: %s", exc)

    try:
        httpd.shutdown()
    except Exception as exc:
        logger.warning("HTTP server shutdown failed: %s", exc)
    try:
        httpd.server_close()
    except Exception as exc:
        logger.warning("HTTP server socket close failed: %s", exc)

    try:
        if proc is not None and proc.poll() is None:
            proc.terminate()
    except Exception as exc:
        logger.warning("Browser process termination failed: %s", exc)

    try:
        if profile is not None and profile.exists():
            shutil.rmtree(profile, ignore_errors=True)
    except Exception as exc:
        logger.warning("Browser profile cleanup failed: %s", exc)

    # The boot page is intentionally left in place. A browser process can
    # finish navigating after our window call returns; deleting the file here
    # produced ERR_FILE_NOT_FOUND on first run. Old boot pages are swept at
    # the next startup instead.

    try:
        stop_cookie_import()
    except Exception as exc:
        logger.warning("Cookie helper cleanup failed: %s", exc)


def _app_icon() -> str | None:
    """Return the logo .ico path in either a source checkout or a bundle."""
    bases: list[Path] = []
    if getattr(sys, "frozen", False):
        meipass = getattr(sys, "_MEIPASS", None)
        if meipass:
            bases.append(Path(meipass))
        bases.append(Path(sys.executable).resolve().parent / "_internal")
    bases.append(Path(__file__).resolve().parents[3])  # source checkout root
    for base in bases:
        candidate = base / "assets" / "app.ico"
        if candidate.is_file():
            return str(candidate)
    return None


# Background (system-tray) mode state. Closing the window hides it instead of
# quitting; the tray icon restores it. Quitting is only ever done from the tray.
_quitting = False
_main_window = None
_hwnd_ref = {"value": None}
_NOTIFYICONDATAW_TYPE = None
_TRAY_STOP = None


def _start_background_tray() -> None:
    """Install a Windows system-tray icon that can restore or quit the app.

    Runs on a daemon thread and owns its own message loop. The tray is the
    only way to fully terminate a backgrounded app, so it is always installed
    for native (WebView2) windows.
    """
    if sys.platform != "win32":
        return

    import ctypes
    from ctypes import wintypes

    user32 = ctypes.windll.user32
    shell32 = ctypes.windll.shell32

    user32.CreateWindowExW.argtypes = [
        wintypes.DWORD, wintypes.LPCWSTR, wintypes.LPCWSTR, wintypes.DWORD,
        ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_int,
        wintypes.HWND, wintypes.HMENU, wintypes.HINSTANCE, wintypes.LPVOID,
    ]
    user32.CreateWindowExW.restype = wintypes.HWND
    user32.SetWindowLongPtrW.argtypes = [wintypes.HWND, ctypes.c_int, ctypes.c_void_p]
    user32.SetWindowLongPtrW.restype = ctypes.c_ssize_t
    user32.DefWindowProcW.argtypes = [wintypes.HWND, wintypes.UINT, wintypes.WPARAM, wintypes.LPARAM]
    user32.DefWindowProcW.restype = ctypes.c_ssize_t
    user32.GetMessageW.argtypes = [ctypes.POINTER(wintypes.MSG), wintypes.HWND, wintypes.UINT, wintypes.UINT]
    user32.GetMessageW.restype = ctypes.c_int
    user32.TranslateMessage.argtypes = [ctypes.POINTER(wintypes.MSG)]
    user32.TranslateMessage.restype = wintypes.BOOL
    user32.DispatchMessageW.argtypes = [ctypes.POINTER(wintypes.MSG)]
    user32.DispatchMessageW.restype = wintypes.LPARAM
    user32.LoadImageW.argtypes = [wintypes.HINSTANCE, wintypes.LPCWSTR, wintypes.UINT, ctypes.c_int, ctypes.c_int, wintypes.UINT]
    user32.LoadImageW.restype = wintypes.HANDLE
    user32.LoadIconW.argtypes = [wintypes.HINSTANCE, wintypes.LPCWSTR]
    user32.LoadIconW.restype = wintypes.HICON
    user32.CreatePopupMenu.argtypes = []
    user32.CreatePopupMenu.restype = wintypes.HMENU
    user32.AppendMenuW.argtypes = [wintypes.HMENU, wintypes.UINT, ctypes.c_size_t, wintypes.LPCWSTR]
    user32.AppendMenuW.restype = wintypes.BOOL
    user32.GetCursorPos.argtypes = [ctypes.POINTER(wintypes.POINT)]
    user32.GetCursorPos.restype = wintypes.BOOL
    user32.SetForegroundWindow.argtypes = [wintypes.HWND]
    user32.SetForegroundWindow.restype = wintypes.BOOL
    user32.TrackPopupMenu.argtypes = [wintypes.HMENU, wintypes.UINT, ctypes.c_int, ctypes.c_int, ctypes.c_int, wintypes.HWND, ctypes.c_void_p]
    user32.TrackPopupMenu.restype = wintypes.BOOL
    user32.DestroyMenu.argtypes = [wintypes.HMENU]
    user32.DestroyMenu.restype = wintypes.BOOL
    user32.PostQuitMessage.argtypes = [ctypes.c_int]
    user32.PostQuitMessage.restype = None
    user32.ShowWindow.argtypes = [wintypes.HWND, ctypes.c_int]
    user32.ShowWindow.restype = wintypes.BOOL

    WM_USER = 0x0400
    WM_TRAYICON = WM_USER + 1
    WM_LBUTTONUP = 0x0202
    WM_RBUTTONUP = 0x0205
    WM_COMMAND = 0x0111
    WM_DESTROY = 0x0002
    WM_QUIT = 0x0012

    ID_OPEN = 1001
    ID_QUIT = 1002
    NIM_ADD = 0
    NIM_MODIFY = 1
    NIM_DELETE = 2
    NIF_MESSAGE = 0x01
    NIF_ICON = 0x02
    NIF_TIP = 0x04
    NIF_INFO = 0x10
    IDI_APPLICATION = 32512
    IMAGE_ICON = 1
    LR_LOADFROMFILE = 0x00000010
    LR_DEFAULTSIZE = 0x00000040
    HWND_MESSAGE = wintypes.HWND(-3)

    class NOTIFYICONDATAW(ctypes.Structure):
        _fields_ = [
            ("cbSize", wintypes.DWORD),
            ("hWnd", wintypes.HWND),
            ("uID", wintypes.UINT),
            ("uFlags", wintypes.UINT),
            ("uCallbackMessage", wintypes.UINT),
            ("hIcon", wintypes.HICON),
            ("szTip", wintypes.WCHAR * 128),
            ("dwState", wintypes.DWORD),
            ("dwStateMask", wintypes.DWORD),
            ("szInfo", wintypes.WCHAR * 256),
            ("uVersion", wintypes.UINT),
            ("szInfoTitle", wintypes.WCHAR * 64),
            ("dwInfoFlags", wintypes.DWORD),
        ]

    global _NOTIFYICONDATAW_TYPE
    _NOTIFYICONDATAW_TYPE = NOTIFYICONDATAW
    shell32.Shell_NotifyIconW.argtypes = [wintypes.DWORD, ctypes.POINTER(NOTIFYICONDATAW)]
    shell32.Shell_NotifyIconW.restype = wintypes.BOOL

    WNDPROC = ctypes.WINFUNCTYPE(
        wintypes.LPARAM, wintypes.HWND, wintypes.UINT, wintypes.WPARAM, wintypes.LPARAM
    )

    def _restore():
        global _main_window
        w = _main_window
        if w is None:
            return
        try:
            w.restore()
            w.show()
            # pywebview exposes show(); some backends also expose focus/activate.
            focus = getattr(w, "focus", None) or getattr(w, "activate", None)
            if callable(focus):
                focus()
        except Exception as exc:
            logger.warning("Could not restore the window: %s", exc)

    def _quit():
        global _quitting, _main_window
        _quitting = True
        w = _main_window
        try:
            nid_type = _NOTIFYICONDATAW_TYPE
            if nid_type is not None:
                nid = nid_type()
                nid.cbSize = ctypes.sizeof(nid_type)
                nid.hWnd = hwnd_ref["value"]
                nid.uID = 1
                shell32.Shell_NotifyIconW(NIM_DELETE, ctypes.byref(nid))
        except Exception as exc:
            logger.warning("Could not remove the system-tray icon: %s", exc)
        try:
            if w is not None:
                w.destroy()
        except Exception as exc:
            logger.warning("Could not destroy the window: %s", exc)
        try:
            user32.PostQuitMessage(0)
        except Exception:
            pass

    def _balloon(title: str, text: str) -> None:
        try:
            nid = NOTIFYICONDATAW()
            nid.cbSize = ctypes.sizeof(NOTIFYICONDATAW)
            nid.hWnd = hwnd_ref["value"]
            nid.uID = 1
            nid.uFlags = NIF_INFO
            nid.szInfoTitle = title[:63]
            nid.szInfo = text[:255]
            nid.dwInfoFlags = 0x01  # NIIF_INFO
            shell32.Shell_NotifyIconW(NIM_MODIFY, ctypes.byref(nid))
        except Exception as exc:
            logger.warning("Could not show the background notice: %s", exc)

    global _hwnd_ref, _TRAY_STOP
    _hwnd_ref = {"value": None}
    hwnd_ref = _hwnd_ref
    _TRAY_STOP = _quit

    def wndproc(hwnd, msg, wparam, lparam):
        if msg == WM_TRAYICON:
            if lparam == WM_LBUTTONUP:
                _restore()
            elif lparam == WM_RBUTTONUP:
                menu = user32.CreatePopupMenu()
                user32.AppendMenuW(menu, 0, ID_OPEN, "Open")
                user32.AppendMenuW(menu, 0, ID_QUIT, "Quit")
                pt = wintypes.POINT()
                user32.GetCursorPos(ctypes.byref(pt))
                user32.SetForegroundWindow(hwnd)
                user32.TrackPopupMenu(menu, 0, pt.x, pt.y, 0, hwnd, None)
                user32.DestroyMenu(menu)
            return 0
        if msg == WM_COMMAND:
            cmd = wparam & 0xFFFF
            if cmd == ID_OPEN:
                _restore()
            elif cmd == ID_QUIT:
                _quit()
            return 0
        if msg == WM_DESTROY:
            user32.PostQuitMessage(0)
            return 0
        return user32.DefWindowProcW(hwnd, msg, wparam, lparam)

    proc = WNDPROC(wndproc)

    def thread_main():
        hwnd = user32.CreateWindowExW(
            0, "Static", "TikTokLiveRecorderTray", 0, 0, 0, 0, 0,
            HWND_MESSAGE, None, None, None,
        )
        if not hwnd:
            logger.warning("Could not create the tray message window.")
            return
        hwnd_ref["value"] = hwnd
        user32.SetWindowLongPtrW(hwnd, -4, proc)  # GWLP_WNDPROC

        icon_path = _app_icon()
        hicon = None
        if icon_path:
            hicon = user32.LoadImageW(
                None, icon_path, IMAGE_ICON, 16, 16,
                LR_LOADFROMFILE | LR_DEFAULTSIZE,
            )
        if not hicon:
            hicon = user32.LoadIconW(None, IDI_APPLICATION)

        nid = NOTIFYICONDATAW()
        nid.cbSize = ctypes.sizeof(NOTIFYICONDATAW)
        nid.hWnd = hwnd
        nid.uID = 1
        nid.uFlags = NIF_MESSAGE | NIF_ICON | NIF_TIP
        nid.uCallbackMessage = WM_TRAYICON
        nid.hIcon = hicon
        nid.szTip = "TikTok Live Recorder — running in background"
        if not shell32.Shell_NotifyIconW(NIM_ADD, ctypes.byref(nid)):
            logger.warning("Could not install the system-tray icon.")
            return

        msg = wintypes.MSG()
        while user32.GetMessageW(ctypes.byref(msg), None, 0, 0) > 0:
            user32.TranslateMessage(ctypes.byref(msg))
            user32.DispatchMessageW(ctypes.byref(msg))

    t = threading.Thread(target=thread_main, name="system-tray", daemon=True)
    t.start()


def _notify_background() -> None:
    """Show a tray balloon so it is obvious the app is still running."""
    if sys.platform != "win32":
        return
    try:
        import ctypes
        from ctypes import wintypes

        shell32 = ctypes.windll.shell32
        nid_type = _NOTIFYICONDATAW_TYPE
        if nid_type is None:
            return

        hwnd = _hwnd_ref.get("value") if isinstance(_hwnd_ref, dict) else None
        if not hwnd:
            return
        nid = nid_type()
        nid.cbSize = ctypes.sizeof(nid_type)
        nid.hWnd = hwnd
        nid.uID = 1
        nid.uFlags = 0x10  # NIF_INFO
        nid.szInfoTitle = "TikTok Live Recorder"
        nid.szInfo = "Still running in the background. Click the tray icon to reopen."
        nid.dwInfoFlags = 0x01  # NIIF_INFO
        shell32.Shell_NotifyIconW(1, ctypes.byref(nid))  # NIM_MODIFY
    except Exception as exc:
        logger.warning("Could not show the background notice: %s", exc)


def _stop_background_tray() -> None:
    """Remove an installed tray icon and stop its message loop, best effort."""
    callback = _TRAY_STOP
    if callable(callback):
        try:
            callback()
        except Exception as exc:
            logger.warning("Could not stop the system-tray helper: %s", exc)


def _open_native_window(url: str, title: str = WINDOW_TITLE):
    """Open a chromeless WebView2 window; block until it is closed.

    pywebview's Windows backend hosts Microsoft's WebView2 control in a plain
    Win32 window: no browser toolbar, tabs, or Edge/Chrome app window. The
    WebView2 Runtime is required and is preinstalled on most Windows 10/11
    systems. ``gui='edgechromium'`` prevents a silent MSHTML (IE) fallback,
    which cannot run the app's JavaScript. ``title`` carries the test-build
    suffix so the window says so from the first frame.

    Closing the window hides it to the system tray instead of quitting; the
    tray icon is the only way to fully terminate the app.
    """
    try:
        import webview
    except Exception as exc:
        logger.warning("pywebview could not be imported: %s", exc)
        return None
    try:
        window = webview.create_window(
            title,
            url,
            width=1480,
            height=940,
            min_size=(900, 600),
            background_color="#101827",
            resizable=True,
        )

        global _quitting, _main_window
        # A freshly created window is never mid-quit: a previous tray "Quit"
        # lives only for that window's destruction and must not carry over.
        _quitting = False
        _main_window = window

        def on_closing():
            if _quitting:
                return True
            # Hide on a short delay so the FormClosing handler can return and
            # cancel the close before we touch the window again.
            def _hide_later():
                time.sleep(0.15)
                if _quitting:
                    return
                try:
                    window.hide()
                except Exception as exc:
                    logger.warning("Could not hide the window: %s", exc)
                if not _quitting:
                    _notify_background()
            threading.Thread(target=_hide_later, daemon=True).start()
            return False

        window.events.closing += on_closing

        # Install the tray before entering webview.start() (which blocks).
        _start_background_tray()

        # Pin WebView2's user-data folder outside %TEMP%. pywebview's default
        # in private mode is a TemporaryDirectory, which Windows cleanup tools
        # delete mid-session and which causes cache/navigation failures.
        webview.start(
            gui="edgechromium",
            icon=_app_icon(),
            storage_path=str(_runtime_dir() / "webview2"),
        )
        return True
    except Exception as exc:
        logger.warning("Native WebView2 window failed: %s", exc)
        _stop_background_tray()
        return False


def _wait_for_ui_exit(proc: subprocess.Popen | None, grace_s: float = 20.0) -> None:
    """Block until the Studio window is really gone.

    Edge frequently hands an ``--app=`` launch to an already-running browser:
    the process we spawned exits at once while the real window opens in the
    other process. Waiting on ``proc`` alone shut the API down mid-navigation,
    producing the "127.0.0.1 refused to connect" page. The page heartbeats
    while it is alive, so use that as the authoritative signal and give a
    handed-off window a grace period to connect and start heartbeating.
    """
    deadline = time.monotonic() + grace_s
    while True:
        if _quitting:
            if proc is not None and proc.poll() is None:
                try:
                    proc.terminate()
                except Exception as exc:
                    logger.warning("Could not stop fallback browser: %s", exc)
            return
        if ui_alive():
            deadline = time.monotonic() + grace_s
        elif proc is None or proc.poll() is not None:
            if time.monotonic() >= deadline:
                return
        time.sleep(1)


def _open_browser_window(url: str) -> tuple[bool, subprocess.Popen | None, Path | None]:
    """Automatic fallback: open an Edge/Chrome app window and wait on it."""
    # The native-failure path stops the tray through its Quit callback,
    # which sets _quitting for that (failed) window's teardown. That flag
    # must not leak into the fallback: _wait_for_ui_exit would terminate
    # the browser spawned below immediately. A user-initiated tray Quit
    # only exists for a native window, so clearing it here is safe.
    global _quitting
    _quitting = False
    proc: subprocess.Popen | None = None
    profile: Path | None = None
    opened = False
    try:
        try:
            runtime = _runtime_dir()
            profile = runtime / f"ui-{os.getpid()}-{int(time.time())}"
            profile.mkdir(parents=True, exist_ok=True)
            _cleanup_old_profiles(runtime, profile)
        except OSError as exc:
            logger.warning("Could not create browser profile (%s).", exc)

        browser = _edge_path() or _chrome_path()
        if browser and profile is not None:
            args = [
                browser,
                f"--app={url}",
                "--window-size=1480,940",
                f"--user-data-dir={profile}",
                "--no-first-run",
                "--no-default-browser-check",
                "--disable-extensions",
                "--disable-background-networking",
                "--autoplay-policy=no-user-gesture-required",
            ]
            try:
                proc = subprocess.Popen(args)
                opened = True
            except Exception as exc:
                logger.warning("Could not open app window (%s); using default browser.", exc)
                opened = _open_default_browser(url)
        else:
            print("[!] Edge/Chrome not found; opening in your default browser.")
            opened = _open_default_browser(url)

        if not opened:
            print(f"[!] Could not open a browser window. Open this URL manually: {url}")
            return False, proc, profile

        try:
            _wait_for_ui_exit(proc)
        except KeyboardInterrupt:
            print("\n[*] Shutting down…")
        return True, proc, profile
    except Exception as exc:
        logger.warning("Browser fallback failed: %s", exc)
        return False, proc, profile


def launch() -> int:
    """Start state + server, open the native window, and block until it closes.

    Returns 0 on normal shutdown. A nonzero ``SystemExit`` is raised when the
    UI cannot be opened, so both ``gui.py`` and the console-script entry point
    report a real failure instead of hanging with no visible window.
    """
    from gui.webapp.state import STATE

    # Start the state store/scheduler *before* the server can accept requests.
    try:
        start = getattr(STATE, "start", None)
        if callable(start):
            start()
    except Exception as exc:
        logger.error("Failed to start application state: %s", exc)
        raise SystemExit(1) from exc

    try:
        # A prior run (or a test reusing this process) may have left the
        # preview-shutdown flag set; the new server must serve previews.
        from gui.webapp.stream import reset_shutdown as _reset_stream_shutdown

        _reset_stream_shutdown()
    except Exception:
        pass

    try:
        httpd, port = serve_background("127.0.0.1", 0)
    except Exception as exc:
        logger.error("Could not start the local server: %s", exc)
        raise SystemExit(1) from exc

    url = f"http://127.0.0.1:{port}/"
    window_title = WINDOW_TITLE + TEST_BUILD_SUFFIX if test_build() else WINDOW_TITLE
    boot_file: Path | None = None
    profile: Path | None = None
    proc = None
    try:
        if window_title != WINDOW_TITLE:
            print("[i] Test build: this is not a release build.")
        print(f"[*] TikTok Live Recorder UI running at {url}")
        print("[*] Close the app window to stop the server.")

        if not _wait_for_server(url):
            logger.error("Local server did not become ready in time")
            print("[!] The local server did not start. Check the Activity log for details.")
            raise SystemExit(1)

        if STATE.settings.get("update_check_enabled", True):
            UPDATER.start_check(VERSION)

        start_url, boot_file = _boot_url(url)
        exit_code = 0
        opened = False

        opened = _open_native_window(start_url, window_title)
        if not opened and not _browser_fallback_disabled():
            print("[i] Native window unavailable; opening an Edge/Chrome app window instead.")
            opened, proc, profile = _open_browser_window(start_url)
        if not opened:
            print("[!] Could not open the Studio window.")
            print("    Install the WebView2 Runtime, or check Edge/Chrome is installed.")
            print(f"    Set {BROWSER_FALLBACK_ENV}=0 to disable the automatic fallback.")
            exit_code = 1

        if exit_code:
            raise SystemExit(exit_code)
        return 0
    finally:
        _shutdown(httpd, proc, profile, boot_file)


if __name__ == "__main__":
    launch()
