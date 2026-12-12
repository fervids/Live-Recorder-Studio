# -*- mode: python ; coding: utf-8 -*-
"""PyInstaller spec: Windows one-folder (onedir), windowed build.

Build with:  python -m PyInstaller --noconfirm --clean build.spec
SPECPATH is injected by PyInstaller and points at the directory of this spec.
"""

import os
import sys
import tempfile

from PyInstaller.utils.hooks import collect_all


spec_dir = os.path.abspath(SPECPATH)
src_dir = os.path.join(spec_dir, "src")

# server.py resolves WEB_DIR as Path(__file__).parent / "web", so the web
# assets must land at exactly gui/webapp/web under the bundle root.
datas = []
web_dir = os.path.join(src_dir, "gui", "webapp", "web")
if os.path.isdir(web_dir):
    datas.append((web_dir, os.path.join("gui", "webapp", "web")))
# Only the .ico belongs in the bundle: the launcher loads it for the native
# window and tray. The web favicon ships with the web assets, and the SVG/PNG
# logos are repo/README art, not runtime files.
assets_dir = os.path.join(spec_dir, "assets")
icon_asset = os.path.join(assets_dir, "app.ico")
if os.path.isfile(icon_asset):
    datas.append((icon_asset, "assets"))

binaries = []
hiddenimports = ["upload.telegram", "webview.platforms.winforms"]

# pywebview supports several backends; this app always opens the native
# Windows/WebView2 window. Dropping the other platforms keeps both the PYZ and
# _internal free of modules that can never run on a Windows build.
UNUSED_WEBVIEW_PREFIXES = (
    "webview.platforms.android",
    "webview.platforms.cef",
    "webview.platforms.cocoa",
    "webview.platforms.gtk",
    "webview.platforms.qt",
    "webview.__pyinstaller",
)

# collect_all() copies package sources, tests and metadata into the bundle even
# though compiled modules already live in the PYZ. Keep _internal focused on
# runtime data: no duplicate .py files, tests, type stubs or build hooks, and
# only the metadata/licenses that importlib and license notices need.
DROP_DATA_SUFFIXES = (
    ".py", ".pyc", ".pyo", ".pyi", ".pyx", ".pxd",
    ".pyd", ".dll", ".exe", ".so", ".dylib", ".typed",
)


def tidy_data_files(entries):
    kept = []
    for entry in entries:
        # PyInstaller 6 uses (dest, source, typecode); older versions use
        # (source, dest). The destination is always first.
        dest = entry[0]
        parts = [part for part in dest.replace("\\", "/").split("/") if part]
        lower_parts = [part.lower() for part in parts]
        leaf = lower_parts[-1] if lower_parts else ""
        if "__pycache__" in lower_parts:
            continue
        if leaf.endswith(DROP_DATA_SUFFIXES):
            continue
        if "tests" in lower_parts:
            continue
        if leaf == "pywebview-android.jar":
            continue
        if lower_parts[:3] == ["webview", "platforms", "android"]:
            continue
        if any(part.endswith(".dist-info") for part in lower_parts):
            if leaf != "metadata" and "licenses" not in lower_parts:
                continue
        kept.append(entry)
    return kept


def tidy_binaries(entries):
    kept = []
    for entry in entries:
        parts = entry[0].replace("\\", "/").lower().split("/")
        if "__pycache__" in parts or "tests" in parts:
            continue
        if parts[:3] == ["webview", "platforms", "android"]:
            continue
        kept.append(entry)
    return kept


# These packages ship native DLLs, lazily imported submodules and (for certifi)
# the CA bundle. collect_all keeps all of them in the frozen application.
for package in ("curl_cffi", "telethon", "certifi", "webview"):
    package_datas, package_binaries, package_imports = collect_all(package)
    datas.extend(package_datas)
    binaries.extend(package_binaries)
    hiddenimports.extend(package_imports)

hiddenimports = [
    name for name in hiddenimports
    if not name.startswith(UNUSED_WEBVIEW_PREFIXES)
    and not any(part in {"test", "tests", "__main__"} for part in name.split("."))
]

# Bundle ffmpeg/ffprobe when a build machine provides them. Set
# TIKTOK_BUILD_FFMPEG_DIR to the directory containing the two .exe files.
# Set SKIP_FFMPEG=1 to build without bundled binaries. If ffmpeg.exe is absent
# the build still succeeds, but recording conversion requires an external
# ffmpeg (on PATH or configured in Settings).
def _winget_ffmpeg_dir() -> str:
    """Find the newest Gyan.FFmpeg WinGet install without pinning a version."""
    packages_dir = os.path.join(
        os.environ.get("LOCALAPPDATA", ""),
        "Microsoft",
        "WinGet",
        "Packages",
    )
    try:
        packages = sorted(os.scandir(packages_dir), key=lambda e: e.name)
    except OSError:
        return ""
    for package in reversed(packages):
        if not package.is_dir() or not package.name.startswith("Gyan.FFmpeg"):
            continue
        try:
            builds = sorted(os.scandir(package.path), key=lambda e: e.name)
        except OSError:
            continue
        for build in reversed(builds):
            bin_dir = os.path.join(build.path, "bin")
            if os.path.isfile(os.path.join(bin_dir, "ffmpeg.exe")):
                return bin_dir
    return ""


skip_ffmpeg = os.environ.get("SKIP_FFMPEG", "").strip().lower() in {
    "1", "true", "yes", "on",
}
if skip_ffmpeg:
    ffmpeg_dir = ""
else:
    ffmpeg_dir = os.environ.get("TIKTOK_BUILD_FFMPEG_DIR", "").strip() or _winget_ffmpeg_dir()
for executable in ("ffmpeg.exe", "ffprobe.exe"):
    executable_path = os.path.join(ffmpeg_dir, executable) if ffmpeg_dir else ""
    if executable_path and os.path.isfile(executable_path):
        # Destination "." lands in _internal for onedir builds on PyInstaller 6.
        binaries.append((executable_path, "."))

# TLR_DEBUG_CONSOLE=1 builds with a console so frozen runtime errors are
# visible. Keep it off for release builds (the app is windowed).
debug_console = os.environ.get("TLR_DEBUG_CONSOLE", "").strip().lower() in {
    "1", "true", "yes", "on",
}

# TLR_TEST_BUILD=1 marks the output as a test build. scripts/build.bat sets it
# automatically when the current git branch is "testing" (those are exactly
# the builds CI ships as download artifacts, never to Releases). The marker
# file travels with the bundle next to gui/webapp/, where
# server.py::test_build() looks for it (same filename — keep in sync).
# Running from a source checkout cannot embed it, so dev test runs set the
# variable at runtime instead.
TEST_BUILD_MARKER = "test_build"
test_build = os.environ.get("TLR_TEST_BUILD", "").strip().lower() in {
    "1", "true", "yes", "on",
}
if test_build:
    marker = os.path.join(
        tempfile.mkdtemp(prefix="tlr-test-build-"), TEST_BUILD_MARKER
    )
    with open(marker, "w", encoding="utf-8") as fh:
        fh.write("test build")
    datas.append((marker, os.path.join("gui", "webapp")))

# curl_cffi ships an abi3t extension (_wrapper.pyd) that imports python3t.dll
# from CPython's abi3t-compat directory. PyInstaller bundles python315.dll but
# not that compatibility shim, so copy it (and python3.dll when present) into
# the contents directory; otherwise curl_cffi fails to import at runtime.
for compat_name in ("python3t.dll", "python3.dll"):
    for compat_dir in (sys.base_prefix, os.path.join(sys.base_prefix, "abi3t-compat")):
        compat_dll = os.path.join(compat_dir, compat_name)
        if os.path.isfile(compat_dll):
            binaries.append((compat_dll, "."))

version_file = os.path.join(spec_dir, "version_info.txt")
version = version_file if os.path.isfile(version_file) else None

icon_file = os.path.join(spec_dir, "assets", "app.ico")
icon = icon_file if os.path.isfile(icon_file) else None


# Use scripts/app_main.py as the entry point: the root gui.py would shadow the
# src/gui package during analysis (both are named "gui").
a = Analysis(
    [os.path.join(spec_dir, "scripts", "app_main.py")],
    pathex=[src_dir],
    binaries=binaries,
    datas=datas,
    hiddenimports=hiddenimports,
    hookspath=[],
    hooksconfig={},
    runtime_hooks=[],
    excludes=[
        "tests", "pytest", "unittest", "tkinter", "matplotlib",
        # Telethon imports Pillow only for sending photos; this app uploads
        # videos, and Pillow is a build-time icon dependency, not runtime.
        "PIL", "Pillow",
        # Packaging/importlib helpers are build-time only.
        "setuptools", "pkg_resources",
        # Never used on a Windows build (see UNUSED_WEBVIEW_PREFIXES).
        "webview.platforms.android", "webview.platforms.cef",
        "webview.platforms.cocoa", "webview.platforms.gtk",
        "webview.platforms.qt",
    ],
    noarchive=False,
    optimize=0,
)

# Trim the collected file list before COLLECT turns it into the visible
# _internal tree.
a.datas = tidy_data_files(a.datas)
a.binaries = tidy_binaries(a.binaries)

pyz = PYZ(a.pure)

exe = EXE(
    pyz,
    a.scripts,
    [],
    exclude_binaries=True,
    name="TikTokLiveRecorder",
    debug=False,
    bootloader_ignore_signals=False,
    strip=False,
    upx=False,
    upx_exclude=[],
    runtime_tmpdir=None,
    console=debug_console,  # windowed build: no console window (unless debugging)
    disable_windowed_traceback=False,
    argv_emulation=False,
    target_arch=None,
    codesign_identity=None,
    entitlements_file=None,
    version=version,
    icon=icon,
)

coll = COLLECT(
    exe,
    a.binaries,
    a.datas,
    strip=False,
    upx=False,
    upx_exclude=[],
    name="TikTokLiveRecorder",
)
