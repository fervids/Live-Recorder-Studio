"""App-data path resolution for the webapp.

In a source checkout the application historically kept its state and cookies
next to the code (``<root>/gui_state.sqlite3``, ``<root>/src/cookies.json``).
An installed wheel has no writable source tree, so all *live* state now lives
in a dedicated per-user app-data directory::

    %LOCALAPPDATA%\\TikTokLiveRecorder   (Windows)
    ~/.local/share/TikTokLiveRecorder    (POSIX)

``TIKTOK_RECORDER_DATA_DIR`` overrides that directory.  Tests (and launchers)
can set the variable **before importing** ``gui.webapp.state`` to redirect
every live path without patching module globals after the fact.

The old source-checkout files are still read as one-time migration sources;
they are never written by the app.  ``state.py`` guards that migration so it
only runs when the live DB is at its default app-data location.
"""
from __future__ import annotations

import os
import sys
from pathlib import Path

__all__ = [
    "APP_DATA_DIR",
    "ROOT",
    "avatar_cache_dir",
    "bundled_binary",
    "cookies_path",
    "ensure_app_data_dir",
    "legacy_state_db_path",
    "legacy_state_path",
    "state_db_path",
    "telemetry_state_path",
    "telegram_path",
    "user_path",
]

# <root>/src/gui/webapp/paths.py -> <root>
ROOT = Path(__file__).resolve().parents[3]

DATA_DIR_ENV = "TIKTOK_RECORDER_DATA_DIR"
_APP_NAME = "TikTokLiveRecorder"


def user_path(value) -> Path:
    """Expand ``~`` and make a user-supplied path absolute.

    Unlike ``Path.resolve()`` this deliberately preserves the spelling of the
    path the user/app configured.  On Windows ``resolve()`` canonicalises 8.3
    short names (and junctions), e.g. ``C:\\Users\\RUNNER~1`` becomes
    ``C:\\Users\\runneradmin``.  That breaks path round-trips: a recording
    listed from the configured output folder no longer matches the path the
    caller supplied, and the HTTP API echoes a different path than it received.

    ``os.path.abspath`` still expands ``~`` via ``expanduser``, collapses ``.``
    and ``..`` and resolves drive-relative paths, so callers get a safe,
    absolute path without the unwanted canonicalisation.
    """
    return Path(os.path.abspath(os.path.expanduser(str(value))))


def _default_app_data_dir() -> Path:
    override = os.environ.get(DATA_DIR_ENV)
    if override and str(override).strip():
        return Path(override).expanduser().resolve()
    if os.name == "nt":
        base = os.environ.get("LOCALAPPDATA") or (Path.home() / "AppData" / "Local")
        return (Path(base) / _APP_NAME).resolve()
    return (Path.home() / ".local" / "share" / _APP_NAME).resolve()


APP_DATA_DIR = _default_app_data_dir()


def bundled_binary(name: str) -> Path | None:
    """Return the path to a bundled binary, but only in a frozen build.

    PyInstaller's onedir layout extracts bundled data into a contents directory
    exposed as ``sys._MEIPASS`` (typically ``<bundle>/_internal``); onefile
    builds use the same attribute for their temporary extraction directory.
    Check that directory first, then the executable's own folder and its
    ``_internal`` sibling, which covers launchers that place binaries beside
    the executable.  Source checkouts return None and are unaffected.
    """
    if not getattr(sys, "frozen", False):
        return None
    bases: list[Path] = []
    meipass = getattr(sys, "_MEIPASS", None)
    if meipass:
        bases.append(Path(meipass))
    exe_dir = Path(sys.executable).resolve().parent
    bases.extend((exe_dir, exe_dir / "_internal"))
    for base in bases:
        candidate = base / name
        if candidate.is_file():
            return candidate
    return None


def ensure_app_data_dir() -> Path:
    """Create the per-user data directory if needed and return it."""
    APP_DATA_DIR.mkdir(parents=True, exist_ok=True)
    return APP_DATA_DIR


def avatar_cache_dir() -> Path:
    """Directory holding cached account avatar images (pfps).

    Avatars are stored as small base64 text files keyed by account + source
    URL, so the accounts panel can render the last known picture without a
    remote fetch even after a restart.
    """
    path = APP_DATA_DIR / "avatar_cache"
    path.mkdir(parents=True, exist_ok=True)
    return path


def state_db_path() -> Path:
    """Live embedded SQLite state database."""
    return APP_DATA_DIR / "gui_state.sqlite3"


def legacy_state_path() -> Path:
    """Legacy JSON state file, used only as a one-time migration source."""
    return ROOT / "gui_state.json"


def legacy_state_db_path() -> Path:
    """Legacy source-checkout database, used only as a one-time migration source."""
    return ROOT / "gui_state.sqlite3"


def cookies_path() -> Path:
    """Base cookie file.

    An explicit app-data override always wins, which also keeps tests away
    from real cookies.  Otherwise an existing source-checkout cookie file (or
    profile) stays in use so upgrading an existing installation does not lose
    its sessions; fresh installs use app data.
    """
    installed = APP_DATA_DIR / "cookies.json"
    if os.environ.get(DATA_DIR_ENV):
        return installed
    legacy = ROOT / "src" / "cookies.json"
    try:
        if legacy.exists() or any(legacy.parent.glob("cookies-*.json")):
            return legacy
    except OSError:
        pass
    return installed


def telemetry_state_path() -> Path:
    """Telemetry install id + offline queue (no user content, ever)."""
    return APP_DATA_DIR / "telemetry_state.json"


def telegram_path() -> Path:
    """Telegram configuration file (kept out of the installed source tree)."""
    return APP_DATA_DIR / "telegram.json"
