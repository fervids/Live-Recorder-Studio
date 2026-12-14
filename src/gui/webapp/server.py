"""Local HTTP API + static file server for the web UI."""
from __future__ import annotations

import copy
import csv
import http.client
import ipaddress
import io
import json
import math
import mimetypes
import os
import queue
import re
import shutil
import socket
import subprocess
import sys
import threading
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, quote, unquote, urlparse

from gui.webapp.state import (
    STATE,
    _cookie_profile,
    read_cookie_profiles,
    cookie_profiles_public,
    add_cookie_profile,
    update_cookie_profile,
    delete_cookie_profile,
    open_read_share_delete,
    unlink_with_retry,
    scrub_proxy_path,
    scrub_proxy_ready,
    normalise_window_material,
)
from gui.webapp import stream as stream_mod
from gui.webapp.updater import UPDATER
from gui.webapp.paths import user_path
from gui.webapp.cookie_import import CookieImport
from utils.enums import Info
from utils.request_metrics import snapshot as request_snapshot, reset as reset_request_metrics

try:
    from http_utils.fingerprint import BrowserProfile
except ImportError:  # pragma: no cover - partial checkouts without the profile work
    BrowserProfile = None

try:
    from utils.notifier import validate_webhook_url
except ImportError:  # provided by the notifier work stream
    validate_webhook_url = None

# The in-app video editor is an optional companion module. Keep the import
# tolerant so the API module still loads if that file is not installed yet;
# tests replace these names with fakes rather than running ffmpeg.
try:
    from gui.webapp.video_editor import JOBS, probe_video, trim_clip, TrimError
except Exception:  # pragma: no cover - only when the editor module is absent
    JOBS = None

    class TrimError(Exception):
        """Fallback error type while video_editor is unavailable."""

    def probe_video(path, ffmpeg_path="ffmpeg"):
        return None

    def trim_clip(*args, **kwargs):
        raise TrimError("Video editor is unavailable")


WEB_DIR = Path(__file__).resolve().parent / "web"
VERSION = str(Info.VERSION)

# A frozen build knows it is a test build through a marker file baked into
# the bundle next to this module (build.spec embeds it when TLR_TEST_BUILD=1;
# scripts/build.bat sets that on the "testing" branch) or through the same
# environment variable when running from a source checkout.
TEST_BUILD_MARKER = "test_build"
_TEST_BUILD_TRUTHY = {"1", "true", "yes", "on"}


def test_build(marker: Path | None = None) -> bool:
    """True when this running app is a test build.

    Test builds come from the "testing" branch (CI ships those as download
    artifacts only, never to Releases) or from a local run with
    ``TLR_TEST_BUILD=1``. The notice is baked into the app, not stored in
    user state: removing the marker or unsetting the variable turns it off.
    """
    if os.environ.get("TLR_TEST_BUILD", "").strip().lower() in _TEST_BUILD_TRUTHY:
        return True
    path = marker or (Path(__file__).resolve().parent / TEST_BUILD_MARKER)
    return path.is_file()

# Requests with a body are bounded: an unbounded (or negative) Content-Length
# makes rfile.read() block forever or exhaust memory.
MAX_BODY_BYTES = 1024 * 1024
_EXPORT_KINDS = ("summary", "sessions", "samples")

# ---- Hardening limits ------------------------------------------------------
# Non-streaming requests must not hold a worker forever. Long-lived SSE / FLV
# / HLS responses opt out in _chunk_start() and enforce their own heartbeat.
REQUEST_TIMEOUT_S = 12
# Recording files can be multi-GB and may live on slow external drives. Read
# them in large blocks so sustained playback is not limited by per-read
# latency, and keep the response latency low with TCP_NODELAY.
_FILE_STREAM_CHUNK = 256 * 1024
SSE_HEARTBEAT_S = 10
SSE_MAX_CONNECTIONS = 16
HEAVY_WORKERS = 3
HEAVY_SLOT_TIMEOUT_S = 30
TRIM_START_WAIT_S = 4
TRIM_MAX_WAIT_S = 7200

_STRING_SETTINGS = {
    "output_dir", "bitrate", "ffmpeg_path", "theme", "preview_quality",
    "proxy", "webhook_url", "encoder", "fingerprint_profile", "locale",
    "tls_version", "jitter_profile", "telemetry_endpoint", "window_material",
    "discord_client_id",
}
_ENCODER_CHOICES = {
    "auto", "libx264", "h264_nvenc", "h264_qsv", "h264_amf", "h264_mf",
}
# Bare PATH names may carry a Windows extension (``ffmpeg.exe``). Dots are
# allowed but path separators are not, so this pattern cannot traverse dirs.
_BINARY_NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,80}$")
_SENSITIVE_DIRS = {
    r"C:\Windows", r"C:\Program Files", r"C:\Program Files (x86)",
    "/etc", "/usr", "/bin", "/sbin", "/sys", "/proc", "/boot",
}

_SSE_LOCK = threading.Lock()
_SSE_CONNECTIONS = 0

# One guided cookie-import session at a time. It holds a browser process with
# a temporary profile, so it must never be exposed outside this module.
_COOKIE_IMPORT = CookieImport()
_COOKIE_IMPORT_LOCK = threading.Lock()

# Per-request cancellation for synchronous quick-add resolution. Events are
# created before insertion so cancellation cannot race server registration.
_QUICK_ADD_LOCK = threading.Lock()
_QUICK_ADD_CANCELS: dict[str, threading.Event] = {}

# The UI page heartbeats here. Edge often hands a --app= launch off to an
# already-running browser and the spawned process exits immediately, so the
# launcher cannot use process lifetime to decide when to stop the server.
_UI_LOCK = threading.Lock()
_UI_LAST_SEEN = 0.0


def touch_ui() -> None:
    global _UI_LAST_SEEN
    with _UI_LOCK:
        _UI_LAST_SEEN = time.monotonic()


def ui_alive(max_age: float = 6.0) -> bool:
    with _UI_LOCK:
        return (time.monotonic() - _UI_LAST_SEEN) < max_age


def cookie_gate_needed() -> bool:
    """True only when cookies are missing and the user has not opted out."""
    if STATE.settings.get("cookie_gate_ack") is True:
        return False
    profiles = read_cookie_profiles()
    if not profiles:
        return True
    with STATE.lock:
        accounts = list(STATE.accounts.values())
    # Profile indices are ints >= 0, so 0 is assigned; only a missing key
    # or an explicit None means unassigned (mirrors state.py's check).
    return any(a.get("cookie_profile") is None for a in accounts)


def ack_cookie_gate() -> None:
    STATE.settings["cookie_gate_ack"] = True
    STATE.save()

# One bounded executor + one semaphore caps every expensive operation
# (optimise, repair, trim) instead of spawning an unbounded thread per request.
_HEAVY_POOL = ThreadPoolExecutor(max_workers=HEAVY_WORKERS, thread_name_prefix="heavy")
_HEAVY_SLOTS = threading.BoundedSemaphore(HEAVY_WORKERS)
_HEAVY_LOCK = threading.Lock()
_HEAVY_INFLIGHT: dict[str, str] = {}
_HEAVY_STATUS: dict[str, dict] = {}


class _RequestError(Exception):
    """A client error that must be returned verbatim (no internal details)."""

    def __init__(self, message: str, code: int = 400):
        super().__init__(message)
        self.message = message
        self.code = code


def _state_api(name: str, *args):
    """Call an optional AppState helper provided by the state work stream."""
    fn = getattr(STATE, name, None)
    if not callable(fn):
        raise _RequestError(f"{name} is unavailable", 503)
    return fn(*args)


def _normalize_username(value) -> str:
    """Use the state layer's username sanitizer when it is available."""
    text = str(value or "")
    fn = getattr(STATE, "sanitize_username", None)
    if callable(fn):
        try:
            cleaned = fn(text)
            if isinstance(cleaned, str) and cleaned:
                return cleaned
        except Exception:
            pass
    return text


def _active_recording_paths() -> set[Path]:
    """Resolved output paths of active recordings; fail closed when unknown.

    One malformed path reported by the recorder must not hide every other
    active recording. Failure to obtain the authoritative list at all is a
    service error, never an empty (fail-open) result.
    """
    fn = getattr(STATE, "active_recording_paths", None)
    if not callable(fn):
        raise _RequestError("Could not verify active recordings", 503)
    try:
        raw_paths = list(fn())
    except Exception as exc:
        raise _RequestError("Could not verify active recordings", 503) from exc
    active: set[Path] = set()
    for raw_path in raw_paths:
        try:
            active.add(Path(str(raw_path)).expanduser().resolve())
        except Exception:
            # Keep every other active path usable; only this malformed entry
            # cannot be matched against a recording name.
            continue
    return active


def _is_active(path: Path) -> bool:
    try:
        resolved = Path(path).expanduser().resolve()
    except Exception as exc:
        raise _RequestError("Could not verify active recordings", 503) from exc
    return resolved in _active_recording_paths()


# How long a foreground delete rides out a still-locked file (own streams
# released first) before the delete is queued for the background reaper in
# state.py and reported as pending instead of failing.
_DELETE_SYNC_TIMEOUT_S = 3.0


def _unlink_with_retry(path: Path, timeout: float = 3.0) -> None:
    """Unlink with retry — see ``state.unlink_with_retry`` for the details."""
    unlink_with_retry(path, timeout=timeout)


# ---- In-flight file streams -----------------------------------------------
# Every range stream this server is sending holds the recording open in this
# process.  Tracking the client sockets lets a delete force-release *our
# own* streams (shutdown unblocks a write parked on a paused/slow client)
# instead of depending on the browser noticing an abort quickly enough.
_STREAM_LOCK = threading.Lock()
_STREAMS: dict[str, set] = {}


def _stream_key(path: Path) -> str:
    try:
        return str(Path(path).expanduser().resolve())
    except Exception:
        return str(path)


def _register_stream(path: Path, sock) -> None:
    with _STREAM_LOCK:
        _STREAMS.setdefault(_stream_key(path), set()).add(sock)


def _unregister_stream(path: Path, sock) -> None:
    key = _stream_key(path)
    with _STREAM_LOCK:
        socks = _STREAMS.get(key)
        if socks is not None:
            socks.discard(sock)
            if not socks:
                _STREAMS.pop(key, None)


def _release_streams_for(path: Path) -> int:
    """Shut down every in-flight stream of ``path`` served by this process."""
    with _STREAM_LOCK:
        socks = list(_STREAMS.get(_stream_key(path), ()))
    for sock in socks:
        try:
            sock.shutdown(socket.SHUT_RDWR)
        except (OSError, AttributeError):
            pass
    return len(socks)


def _wait_for_streams_released(path: Path, timeout: float = 0.75) -> bool:
    """Poll until no stream of ``path`` remains registered (or deadline)."""
    key = _stream_key(path)
    deadline = time.monotonic() + max(0.0, timeout)
    while True:
        with _STREAM_LOCK:
            if not _STREAMS.get(key):
                return True
        if time.monotonic() >= deadline:
            return False
        time.sleep(0.01)


try:
    STATE.before_unlink_hook = _release_streams_for
except Exception:  # pragma: no cover - STATE always allows attribute writes
    pass


def _valid_ffmpeg_path(value) -> bool:
    """Accept a PATH name (incl. ``ffmpeg.exe``) or an app-local binary only.

    The value is used as a subprocess command, so external absolute paths are
    deliberately rejected even when the file exists.
    """
    if not isinstance(value, str):
        return False
    raw = value.strip()
    if not raw or "\x00" in raw or "\r" in raw or "\n" in raw:
        return False
    # ``ffmpeg`` and ``ffmpeg.exe`` are both bare PATH names: no separators,
    # so this branch cannot escape the PATH lookup or traverse directories.
    if _BINARY_NAME_RE.fullmatch(raw):
        return True
    # Absolute or app-relative executable: stay under the repository root.
    try:
        candidate = Path(raw)
        if not candidate.is_absolute():
            candidate = Path(__file__).resolve().parents[3] / candidate
        resolved = candidate.expanduser().resolve()
        root = Path(__file__).resolve().parents[3]
        return resolved.is_relative_to(root) and resolved.is_file()
    except (OSError, ValueError):
        return False


def _valid_output_dir(value) -> bool:
    if not isinstance(value, str) or not value.strip():
        return False
    if "\x00" in value or "\r" in value or "\n" in value:
        return False
    try:
        folder = Path(value).expanduser().resolve()
    except (OSError, ValueError):
        return False
    if folder.exists() and not folder.is_dir():
        return False
    for sensitive in _SENSITIVE_DIRS:
        try:
            if folder.is_relative_to(Path(sensitive)):
                return False
        except (OSError, ValueError):
            continue
    return True


def _safe_sidecar(value: str, suffix: str, must_exist: bool = True):
    """Resolve a recording and its sibling sidecar, rejecting symlinks.

    ``safe_recording_path()`` resolves the recording itself; this helper also
    resolves the derived sidecar and verifies it stays inside the output
    folder, so a symlink/hardlink plant cannot expose an unrelated file.
    """
    try:
        raw = user_path(value)
    except (OSError, ValueError, TypeError):
        return None, None
    if raw.is_symlink():
        return None, None
    recording = STATE.safe_recording_path(str(raw), must_exist=True)
    if not recording or recording.suffix.lower() != ".mp4":
        return None, None
    sidecar = recording.with_suffix(suffix)
    if sidecar.is_symlink():
        return None, None
    root = STATE.output_folder()
    # Compare in the caller's path form (no 8.3/symlink canonicalisation), then
    # repeat the containment check on the canonical paths for safety.
    if not (sidecar == root or root in sidecar.parents):
        return None, None
    try:
        if not sidecar.resolve().is_relative_to(root.resolve()):
            return None, None
    except (OSError, ValueError):
        return None, None
    if must_exist and not sidecar.is_file():
        return None, None
    return recording, sidecar


def _heavy_submit(key: str, work):
    """Queue one heavy operation; return (status snapshot, token, created)."""
    token = uuid.uuid4().hex
    with _HEAVY_LOCK:
        existing = _HEAVY_INFLIGHT.get(key)
        if existing is not None and existing in _HEAVY_STATUS:
            return dict(_HEAVY_STATUS[existing]), existing, False
        # Bound the pollable history; finished jobs are kept briefly so a UI
        # can still observe the terminal status after completion.
        if len(_HEAVY_STATUS) >= 200:
            finished = [
                key for key, item in _HEAVY_STATUS.items()
                if item.get("finished") is not None
            ]
            finished.sort(key=lambda key: _HEAVY_STATUS[key]["finished"])
            for key in finished[: len(finished) - 150]:
                _HEAVY_STATUS.pop(key, None)
        _HEAVY_STATUS[token] = {
            "status": "queued", "kind": key, "token": token,
            "created": time.time(),
        }
        _HEAVY_INFLIGHT[key] = token

    def runner():
        acquired = _HEAVY_SLOTS.acquire(timeout=HEAVY_SLOT_TIMEOUT_S)
        if not acquired:
            with _HEAVY_LOCK:
                state = _HEAVY_STATUS.get(token)
                if state is not None:
                    state.update(status="error", error="All job slots are busy",
                                 finished=time.time())
                _HEAVY_INFLIGHT.pop(key, None)
            return
        try:
            result = work()
            with _HEAVY_LOCK:
                state = _HEAVY_STATUS.get(token)
                if state is not None:
                    if isinstance(result, dict):
                        state.update(result)
                    state.setdefault("status", "done")
        except Exception as exc:
            with _HEAVY_LOCK:
                state = _HEAVY_STATUS.get(token)
                if state is not None:
                    state.update(
                        status="error",
                        error=" ".join(
                            _scrub_log_text(str(exc)).split()
                        )[:200],
                    )
        finally:
            with _HEAVY_LOCK:
                state = _HEAVY_STATUS.get(token)
                if state is not None:
                    state["finished"] = time.time()
                _HEAVY_INFLIGHT.pop(key, None)
            _HEAVY_SLOTS.release()

    _HEAVY_POOL.submit(runner)
    with _HEAVY_LOCK:
        return dict(_HEAVY_STATUS[token]), token, True


def _heavy_snapshot(token: str) -> dict:
    with _HEAVY_LOCK:
        return copy.deepcopy(_HEAVY_STATUS.get(token, {}))


_INTEGER_STRING_RE = re.compile(r"[+-]?[0-9]+")


def _strict_integer(value, *, message="must be an integer", code=400):
    """Return an exact integer or raise ``_RequestError``; never truncate."""
    if isinstance(value, bool):
        raise _RequestError(message, code)
    if isinstance(value, int):
        return value
    if isinstance(value, str) and _INTEGER_STRING_RE.fullmatch(value):
        try:
            # Strip redundant leading zeroes before conversion: Python's
            # integer-string digit safety limit does not change the value.
            sign = value[:1] if value[:1] in ("+", "-") else ""
            digits = value[1:] if sign else value
            normalized = sign + ((digits.lstrip("0") or "0"))
            return int(normalized, 10)
        except (ValueError, OverflowError) as exc:
            raise _RequestError(message, code) from exc
    raise _RequestError(message, code)


def _coerce_setting_number(data: dict, current: dict, key: str, default,
                           minimum: float, maximum: float | None = None,
                           integer: bool = True):
    """Validate one numeric setting, returning a clamped int/float.

    Raises ``_RequestError`` for non-numeric input so callers can reject the
    whole settings payload before touching STATE.settings.
    """
    message = f"{key} must be a number"
    if key in data:
        raw = data[key]
    else:
        raw = current.get(key, default)
        if raw is None or raw == "":
            raw = default
    if isinstance(raw, bool):
        raise _RequestError(message)

    try:
        if integer:
            value = _strict_integer(raw, message=message)
        else:
            if not isinstance(raw, (int, float, str)):
                raise _RequestError(message)
            if isinstance(raw, str) and "_" in raw:
                raise _RequestError(message)
            # ``float`` can overflow a huge integer or numeric string. Both
            # OverflowError and ValueError are invalid input, not a traceback.
            value = float(raw)
            if not math.isfinite(value):
                raise _RequestError(message)
    except _RequestError:
        raise
    except (TypeError, ValueError, OverflowError) as exc:
        raise _RequestError(message) from exc

    try:
        value = max(minimum, value)
        if maximum is not None:
            value = min(maximum, value)
    except (TypeError, ValueError, OverflowError) as exc:
        raise _RequestError(message) from exc
    return value


def _json_bytes(obj) -> bytes:
    return json.dumps(obj, default=str).encode("utf-8")


_SCRUB_URL_RE = re.compile(r"\b[A-Za-z][A-Za-z0-9+.-]*://[^\s<>\"']+")
_SCRUB_REDACTED = "<redacted>"
_SCRUB_URL = "<url>"


def _cookie_import_public(
    info, *, active: bool = True, include_start: bool = False
) -> dict:
    """Safe API projection for cookie-import; raw cookie values stay private."""
    source = info if isinstance(info, dict) else {}
    try:
        count = int(source.get("count") or 0)
    except (TypeError, ValueError, OverflowError):
        count = 0
    result = {
        "active": bool(active),
        "logged_in": bool(source.get("logged_in", False)),
        "count": max(0, count),
    }
    error = source.get("error")
    if error:
        result["error"] = _scrub_log_text(str(error))
    # The helper's guided URL contains no session material; expose it only when
    # ``start`` explicitly returned it. ``port`` is likewise local metadata.
    if include_start:
        for key in ("port", "url"):
            if key in source and source[key] is not None:
                result[key] = source[key]
    return result


def _scrub_log_text(value) -> str:
    """Remove credentials, tokens and known secrets from log output."""
    if value is None:
        text = ""
    else:
        try:
            text = str(value)
        except Exception:
            text = type(value).__name__
    secrets: list[str] = []

    settings = getattr(STATE, "settings", None) or {}
    if isinstance(settings, dict):
        for key in ("proxy", "webhook_url"):
            secret = settings.get(key)
            if secret:
                secrets.append(str(secret))

    # Cookie/device secrets are readily available in the shared cookie store.
    # Never let a failure to inspect one source suppress ordinary URL scrubbing.
    try:
        profiles = read_cookie_profiles()
    except Exception:
        profiles = []
    for profile in profiles or []:
        if not isinstance(profile, dict):
            continue
        device_id = profile.get("device_id")
        if device_id:
            secrets.append(str(device_id))
        cookies = profile.get("cookies") or {}
        if isinstance(cookies, dict):
            for secret in cookies.values():
                if secret:
                    secrets.append(str(secret))

    for secret in sorted(set(secrets), key=len, reverse=True):
        if secret:
            text = text.replace(secret, _SCRUB_REDACTED)
    return _SCRUB_URL_RE.sub(_SCRUB_URL, text)


# ---- Human-like request settings -------------------------------------------
_HUMAN_KEYS = (
    "fingerprint_profile", "locale", "http2_enabled", "tls_version",
    "request_timeout_s", "min_request_gap_ms", "gap_jitter_ms",
    "jitter_profile", "jitter_cv", "jitter_min_s", "jitter_max_s",
    "phase_spread", "scheduler_tick_s", "respect_retry_after",
    "adaptive_enabled", "max_detect_delay_s", "human_window_enabled",
)
_HUMAN_CHOICES = {
    "fingerprint_profile": tuple(
        "chrome" + major for major in BrowserProfile.supported_versions()
    )
    if BrowserProfile
    else ("chrome136",),
    "tls_version": ("auto", "1.2", "1.3"),
    "jitter_profile": ("lognormal", "uniform"),
}
_HUMAN_NUMBERS = {
    "request_timeout_s": (1, 120, False),
    "min_request_gap_ms": (0, 5000, True),
    "gap_jitter_ms": (0, 5000, True),
    "jitter_cv": (0, 2, False),
    "jitter_min_s": (0, 300, False),
    "jitter_max_s": (0, 3600, False),
    "scheduler_tick_s": (1, 120, True),
    "max_detect_delay_s": (65, 600, False),
}
_HUMAN_BOOLS = (
    "http2_enabled", "phase_spread", "respect_retry_after",
    "adaptive_enabled", "human_window_enabled",
)
_LOCALE_RE = re.compile(r"^[A-Za-z]{2}-[A-Za-z]{2}$")


def _validate_human_settings(data: dict, settings: dict) -> str | None:
    """Validate/normalise new request settings found in an incoming payload."""
    for key, value in list(data.items()):
        if key in _HUMAN_CHOICES:
            choices = _HUMAN_CHOICES[key]
            if not isinstance(value, str) or value not in choices:
                return f"{key} must be one of: {', '.join(choices)}"
        elif key == "locale":
            if not isinstance(value, str) or not _LOCALE_RE.fullmatch(value):
                return "locale must be in xx-YY format (e.g. en-US)"
        elif key in _HUMAN_NUMBERS:
            low, high, integer = _HUMAN_NUMBERS[key]
            number_message = f"{key} must be a number"
            if isinstance(value, bool):
                return number_message
            try:
                if integer:
                    # Only real ints and exact base-10 integer strings are
                    # valid. In particular, int(1.9) truncation and int("1_0")
                    # spelling are never accepted for an integer field.
                    if isinstance(value, int):
                        number = value
                    elif isinstance(value, str) and _INTEGER_STRING_RE.fullmatch(value):
                        number = _strict_integer(value, message=number_message)
                    else:
                        return number_message
                else:
                    if not isinstance(value, (int, float, str)):
                        return number_message
                    if isinstance(value, str) and "_" in value:
                        return number_message
                    number = float(value)
                    if not math.isfinite(number):
                        return number_message
            except _RequestError:
                return number_message
            except (TypeError, ValueError, OverflowError):
                return number_message
            if not (low <= number <= high):
                return f"{key} must be between {low} and {high}"
            data[key] = number
        elif key in _HUMAN_BOOLS:
            if not isinstance(value, bool):
                return f"{key} must be a boolean"
    if "jitter_max_s" in data or "jitter_min_s" in data:
        try:
            max_s = data.get("jitter_max_s", settings.get("jitter_max_s", 25))
            min_s = data.get("jitter_min_s", settings.get("jitter_min_s", 3))
            # Both sides are validated/normalised above when supplied; stored
            # values are checked defensively when called directly.
            if isinstance(max_s, bool) or isinstance(min_s, bool):
                return "jitter_max_s must be greater than or equal to jitter_min_s"
            if not math.isfinite(float(max_s)) or not math.isfinite(float(min_s)):
                return "jitter_max_s must be greater than or equal to jitter_min_s"
            if max_s < min_s:
                return "jitter_max_s must be greater than or equal to jitter_min_s"
        except (TypeError, ValueError, OverflowError):
            return "jitter_max_s must be greater than or equal to jitter_min_s"
    return None


# ---- In-app video editor ----------------------------------------------------
_VIDEO_MODES = ("precise", "fast")
_VIDEO_NAME_RE = re.compile(r"^[A-Za-z0-9 _.-]+$")
_VIDEO_MAX_NAME = 80
_VIDEO_MIN_CLIP = 0.1
_VIDEO_DURATION_TOLERANCE = 1.0
_VIDEO_MAX_COLLISIONS = 99
_VIDEO_STRIPPED_EXTENSIONS = (
    ".mov", ".avi", ".mkv", ".webm", ".flv", ".m4v", ".wmv",
    ".mpg", ".mpeg", ".ts", ".3gp",
)


def _video_number(value, field: str) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise _RequestError(f"{field} must be a number")
    number = float(value)
    if not math.isfinite(number):
        raise _RequestError(f"{field} must be a finite number")
    return number


def _video_duration(raw) -> float | None:
    if isinstance(raw, dict):
        raw = raw.get("duration")
        if isinstance(raw, dict):
            raw = raw.get("duration")
    if isinstance(raw, bool) or not isinstance(raw, (int, float)):
        return None
    value = float(raw)
    return value if math.isfinite(value) and value > 0 else None


def _video_output_name(raw, source: Path) -> str:
    if raw is None:
        stem = f"{source.stem}_trim"
    else:
        if not isinstance(raw, str):
            raise _RequestError("name must be a string")
        stem = raw.strip()
        if not stem:
            raise _RequestError("name must not be empty")
        if len(stem) > _VIDEO_MAX_NAME:
            raise _RequestError(f"name must be at most {_VIDEO_MAX_NAME} characters")
        if not _VIDEO_NAME_RE.fullmatch(stem):
            raise _RequestError(
                "name may only contain letters, digits, spaces, dots, dashes and underscores"
            )
        if stem.startswith("."):
            raise _RequestError("name must not start with a dot")
        if not stem.lower().endswith(".mp4"):
            lower = stem.lower()
            if any(lower.endswith(ext) for ext in _VIDEO_STRIPPED_EXTENSIONS):
                stem = stem[: stem.rfind(".")]
            stem = stem.rstrip(".")
            if not stem:
                raise _RequestError("name must not be empty")
    name = stem[:-4] + ".mp4" if stem.lower().endswith(".mp4") else stem + ".mp4"
    if len(name) > _VIDEO_MAX_NAME:
        raise _RequestError(f"name must be at most {_VIDEO_MAX_NAME} characters")
    if name.lower() == source.name.lower():
        raise _RequestError("name must differ from the source recording")
    return name


def _reject_json_constant(value: str):
    """``json.loads(parse_constant=...)`` rejects NaN/Infinity spellings."""
    raise ValueError(f"Invalid JSON constant: {value}")


def _reject_non_finite_json(value) -> None:
    """Recursively reject non-finite numbers produced by valid JSON syntax."""
    if isinstance(value, float):
        if not math.isfinite(value):
            raise ValueError("Non-finite JSON number")
    elif isinstance(value, list):
        for item in value:
            _reject_non_finite_json(item)
    elif isinstance(value, dict):
        for item in value.values():
            _reject_non_finite_json(item)


def _read_json_dict(path: Path) -> dict | None:
    """Read one JSON object safely; invalid/missing/unsafe sidecars are absent."""
    try:
        if path.is_symlink():
            return None
        data = json.loads(path.read_text(encoding="utf-8"))
    except Exception:
        return None
    return data if isinstance(data, dict) else None


def _digit_string_compare(digits: str, number: int) -> int:
    """Compare a non-negative decimal digit string to int without int(digits)."""
    if number < 0:
        raise ValueError("number must be non-negative")
    stripped = digits.lstrip("0") or "0"
    target = str(int(number))
    if len(stripped) < len(target):
        return -1
    if len(stripped) > len(target):
        return 1
    if stripped < target:
        return -1
    if stripped > target:
        return 1
    return 0


def _video_output_path(folder: Path, name: str) -> tuple[Path, str]:
    """Pick a collision-free, non-symlink output name inside ``folder``."""
    folder = Path(folder)
    if (
        not isinstance(name, str)
        or not name
        or name in (".", "..")
        or "/" in name
        or "\\" in name
        or Path(name).name != name
    ):
        raise _RequestError("Output name must not contain path separators")
    if not name.lower().endswith(".mp4"):
        raise _RequestError("Output name must end in .mp4")
    stem = name[:-4]

    try:
        folder_resolved = folder.resolve(strict=False)
    except (OSError, ValueError, RuntimeError, OverflowError) as exc:
        raise _RequestError("Output folder is not safe") from exc

    def _check_contained(path: Path) -> None:
        try:
            resolved_path = path.resolve(strict=False)
            parent_resolved = path.parent.resolve(strict=False)
            inside = resolved_path.is_relative_to(folder_resolved)
            parent_inside = parent_resolved.is_relative_to(folder_resolved)
        except (OSError, ValueError, RuntimeError, OverflowError) as exc:
            raise _RequestError("Output path is not safe") from exc
        if not inside or not parent_inside:
            raise _RequestError("Output path escapes the output folder")

    def _is_symlink(path: Path) -> bool:
        try:
            return path.is_symlink()
        except (OSError, ValueError, RuntimeError):
            # If link status cannot be established, do not risk following it.
            raise _RequestError("Output path symlink check failed")

    def _lexists(path: Path) -> bool:
        try:
            return os.path.lexists(path)
        except (OSError, ValueError, RuntimeError, OverflowError) as exc:
            raise _RequestError("Output path existence check failed") from exc

    for index in range(1, _VIDEO_MAX_COLLISIONS + 1):
        candidate = f"{stem}.mp4" if index == 1 else f"{stem}-{index}.mp4"
        path = folder / candidate
        _check_contained(path)

        # Check every name ffmpeg/recording sidecar writing might touch. A
        # symlink collision is a hard error, never silently followed or skipped.
        siblings = (path, path.with_suffix(".json"), path.with_suffix(".jpg"))
        for sibling in siblings:
            if _lexists(sibling) and _is_symlink(sibling):
                raise _RequestError("Output name conflicts with a symlink")

        if _lexists(path):
            # Ordinary existing recordings retain the established -2, -3, ...
            # collision numbering. Only non-symlink collisions advance.
            continue
        return path, candidate
    raise _RequestError("Could not find a free output name")


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "TikTokRecorderUI"
    timeout = REQUEST_TIMEOUT_S

    def setup(self):
        super().setup()
        try:
            # The whole UI is loopback-only. Disable Nagle so small API replies
            # and media seek ranges are not delayed by delayed ACKs.
            self.connection.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        except (OSError, AttributeError):
            pass

    # ------------------------------------------------------------- utilities
    def log_message(self, fmt, *args):  # silence noisy request logs
        return

    def handle_one_request(self):
        """Reset per-request body cache before dispatching each request."""
        self._cached_body = None
        super().handle_one_request()

    def _check_host(self):
        """Every method must target the exact loopback origin (DNS rebinding)."""
        version = getattr(self, "request_version", "HTTP/1.1") or "HTTP/1.1"
        headers = getattr(self, "headers", None)
        raw_host = headers.get("Host") if headers is not None else None
        if raw_host is None:
            # Host is mandatory in HTTP/1.1; only HTTP/1.0 permits omission.
            if version == "HTTP/1.0":
                return
            raise _RequestError("Missing or invalid Host", 400)
        if not isinstance(raw_host, str) or not raw_host.strip():
            raise _RequestError("Missing or invalid Host", 400)
        host = raw_host.strip()
        if "@" in host:
            raise _RequestError("Missing or invalid Host", 400)
        try:
            parsed = urlparse("//" + host)
            hostname = (parsed.hostname or "").lower()
            port = parsed.port
        except (TypeError, ValueError):
            raise _RequestError("Invalid Host", 400)
        if parsed.path or parsed.query or parsed.fragment:
            raise _RequestError("Invalid Host", 400)
        server_port = self.server.server_address[1]
        if hostname not in ("127.0.0.1", "localhost", "::1") or port != server_port:
            raise _RequestError("Forbidden Host", 403)

    def _origin_allowed(self, origin: str) -> bool:
        """Only the page served by this very server may mutate state."""
        try:
            parsed = urlparse(origin.strip())
            if parsed.scheme != "http" or parsed.username or parsed.password:
                return False
            if parsed.path not in ("", "/") or parsed.query or parsed.fragment:
                return False
            host = (parsed.hostname or "").lower()
            if host not in ("127.0.0.1", "localhost", "::1"):
                return False
            if parsed.port != self.server.server_address[1]:
                return False
        except (TypeError, ValueError):
            return False
        return True

    def _origin_headers(self) -> dict:
        """CORS is never wildcard: only an explicitly allowed loopback Origin."""
        origin = self.headers.get("Origin")
        if not origin:
            return {}
        headers = {"Vary": "Origin"}
        if self._origin_allowed(origin):
            headers["Access-Control-Allow-Origin"] = origin
        return headers

    def _send(self, code: int, body: bytes, ctype="application/json", extra=None):
        headers = {
            "Content-Type": ctype,
            "Content-Length": str(len(body)),
            "Cache-Control": "no-store",
        }
        headers.update(self._origin_headers())
        headers.update(extra or {})
        self.send_response(code)
        for key, value in headers.items():
            self.send_header(key, value)
        self.end_headers()
        if self.command == "HEAD":
            return
        try:
            self.wfile.write(body)
        except Exception:
            self.close_connection = True

    def _json(self, obj, code=200):
        self._send(code, _json_bytes(obj))

    def _error(self, message: str, code=400):
        self._json({"error": message}, code)

    def _read_body_bytes(self) -> bytes:
        """Read a validated body once (also used by handlers that ignore it)."""
        cached = getattr(self, "_cached_body", None)
        if cached is not None:
            return cached

        headers = getattr(self, "headers", None)
        transfer = (headers.get("Transfer-Encoding") or "").lower() if headers else ""
        if "chunked" in transfer:
            raise _RequestError("Length Required", 411)

        if headers is not None and hasattr(headers, "get_all"):
            raw_values = headers.get_all("Content-Length", [])
            raw_values = [] if raw_values is None else list(raw_values)
        elif headers is not None:
            raw_length = headers.get("Content-Length")
            raw_values = [] if raw_length is None else [raw_length]
        else:
            raw_values = []

        if not raw_values:
            self._cached_body = b""
            return b""
        if len(raw_values) != 1:
            # Duplicate Content-Length headers are a classic request-smuggling
            # ambiguity; reject even when both values agree.
            raise _RequestError("Invalid Content-Length")

        raw_length = raw_values[0]
        if not isinstance(raw_length, str):
            raise _RequestError("Invalid Content-Length")
        raw_length = raw_length.strip(" \t")
        if not raw_length or re.fullmatch(r"[0-9]+", raw_length) is None:
            raise _RequestError("Invalid Content-Length")

        # Compare the non-negative decimal value before int(): an arbitrarily
        # long digit string must not hit Python's integer digit safety limit.
        significant_digits = raw_length.lstrip("0") or "0"
        max_digits = len(str(MAX_BODY_BYTES))
        max_text = str(MAX_BODY_BYTES)
        too_large = (
            len(significant_digits) > max_digits
            or (
                len(significant_digits) == max_digits
                and significant_digits > max_text
            )
        )
        if too_large:
            raise _RequestError("Payload Too Large", 413)
        try:
            length = int(significant_digits, 10)
        except (ValueError, OverflowError) as exc:
            raise _RequestError("Invalid Content-Length") from exc
        if length > MAX_BODY_BYTES:
            raise _RequestError("Payload Too Large", 413)

        if length == 0:
            self._cached_body = b""
            return b""

        try:
            received = self.rfile.read(length)
        except TimeoutError as exc:
            self.close_connection = True
            raise _RequestError("Request body read timed out", 408) from exc
        except http.client.IncompleteRead as exc:
            self.close_connection = True
            raise _RequestError("Incomplete request body", 400) from exc
        except (OSError, ValueError) as exc:
            self.close_connection = True
            raise _RequestError("Incomplete request body", 400) from exc

        if received is None or len(received) != length:
            self.close_connection = True
            raise _RequestError("Incomplete request body", 400)
        self._cached_body = received
        return self._cached_body

    def _guard(self):
        """Reject cross-origin and malformed mutating requests before handling."""
        # Drain the declared body *before* rejecting the request. Closing a
        # connection with unread bytes makes Windows abort the client socket.
        self._read_body_bytes()
        self._check_host()
        origin = self.headers.get("Origin")
        if origin is not None and not self._origin_allowed(origin):
            raise _RequestError("Forbidden origin", 403)
        ctype = self.headers.get("Content-Type")
        if ctype is not None and ctype.split(";", 1)[0].strip().lower() != "application/json":
            raise _RequestError("Unsupported Media Type", 415)

    def _body(self) -> dict:
        raw = self._read_body_bytes()
        if not raw:
            return {}
        try:
            text = raw.decode("utf-8")
            data = json.loads(
                text,
                parse_constant=_reject_json_constant,
            )
            _reject_non_finite_json(data)
        except (UnicodeDecodeError, ValueError, json.JSONDecodeError, OverflowError, RecursionError):
            raise _RequestError("Malformed JSON body", 400)
        if not isinstance(data, dict):
            raise _RequestError("JSON body must be an object")
        return data

    def _chunk_start(self, ctype: str, extra=None):
        headers = {
            "Content-Type": ctype,
            "Transfer-Encoding": "chunked",
            "Cache-Control": "no-store",
        }
        headers.update(self._origin_headers())
        headers.update(extra or {})
        self.send_response(200)
        for key, value in headers.items():
            self.send_header(key, value)
        self.end_headers()
        # Long-lived responses are exempt from the request timeout; their own
        # heartbeat / disconnect detection governs them.
        try:
            self.connection.settimeout(None)
        except Exception:
            pass

    def _chunk(self, data: bytes):
        if not data:
            return
        try:
            self.wfile.write(f"{len(data):X}\r\n".encode("ascii"))
            self.wfile.write(data)
            self.wfile.write(b"\r\n")
            self.wfile.flush()
        except Exception:
            self.close_connection = True
            raise

    def _chunk_end(self):
        try:
            self.wfile.write(b"0\r\n\r\n")
            self.wfile.flush()
        except Exception:
            self.close_connection = True

    # -------------------------------------------------------- file streaming
    def _send_range_error(self, size: int):
        body = _json_bytes({"error": "Invalid Range"})
        headers = {
            "Content-Type": "application/json",
            "Content-Length": str(len(body)),
            "Content-Range": f"bytes */{size}",
            "Cache-Control": "no-store",
        }
        headers.update(self._origin_headers())
        self.send_response(416)
        for key, value in headers.items():
            self.send_header(key, value)
        self.end_headers()
        if self.command == "HEAD":
            return
        try:
            self.wfile.write(body)
        except Exception:
            self.close_connection = True

    def _serve_file_range(self, path: Path, size: int, ctype: str):
        """Serve a recording with real Range support, without loading it into RAM."""
        header = (self.headers.get("Range") or "").strip()
        headers = {
            "Content-Type": ctype,
            "Accept-Ranges": "bytes",
            "Cache-Control": "no-store",
        }
        headers.update(self._origin_headers())

        # Unknown units, malformed ranges and RFC multi-range requests are
        # ignored (RFC 9110 permits serving a full representation). Syntax is
        # checked before the empty-file shortcut; only syntactically valid but
        # unsatisfiable ranges receive 416. A comma means multi-range, which is
        # intentionally not implemented. Matching the unit itself is insensitive
        # to case, as required by HTTP.
        match = re.fullmatch(r"bytes=([0-9]*)-([0-9]*)", header, flags=re.IGNORECASE) if header else None
        if match is not None and "," in header:
            match = None
        # ``re.fullmatch`` on a huge \d* string never converts it to int. A
        # non-match (including unknown units) simply leaves the full response.
        syntactically_valid_range = bool(match and (match.group(1) or match.group(2)))

        if size == 0:
            if syntactically_valid_range:
                return self._send_range_error(size)
            headers["Content-Length"] = "0"
            self.send_response(200)
            for key, value in headers.items():
                self.send_header(key, value)
            self.end_headers()
            return

        start, end = 0, max(0, size - 1)
        partial = False
        if syntactically_valid_range:
            assert match is not None
            first, last = match.group(1), match.group(2)
            try:
                if first:
                    # A numeric value outside this bound returns 416 before
                    # int(); leading zeroes are safe after being discarded.
                    if _digit_string_compare(first, size) >= 0:
                        return self._send_range_error(size)
                    start = int((first.lstrip("0") or "0"), 10)

                    if last:
                        if _digit_string_compare(last, start) < 0:
                            return self._send_range_error(size)
                        if _digit_string_compare(last, size - 1) >= 0:
                            end = size - 1  # huge and ordinary large ends clamp
                        else:
                            end = int((last.lstrip("0") or "0"), 10)
                    else:
                        end = size - 1
                else:
                    # Suffix range. A syntactically valid zero suffix is
                    # unsatisfiable; an arbitrarily large positive suffix
                    # clamps to the beginning without calling int(last).
                    if _digit_string_compare(last, 0) == 0:
                        return self._send_range_error(size)
                    if _digit_string_compare(last, size) >= 0:
                        start = 0
                    else:
                        count = int((last.lstrip("0") or "0"), 10)
                        start = max(0, size - count)
                    end = size - 1

                if start >= size or start > end:
                    return self._send_range_error(size)
                if last and first and _digit_string_compare(last, start) < 0:
                    return self._send_range_error(size)
                partial = True
            except (ValueError, OverflowError):
                # Keep malformed or unrepresentable ranges harmless. Numeric
                # syntactic ranges that are merely huge are handled above.
                partial = False
                start, end = 0, size - 1
        length = end - start + 1
        headers["Content-Length"] = str(length)
        if partial:
            headers["Content-Range"] = f"bytes {start}-{end}/{size}"
        self.send_response(206 if partial else 200)
        for key, value in headers.items():
            self.send_header(key, value)
        self.end_headers()
        if self.command == "HEAD":
            return
        try:
            self.connection.settimeout(None)
        except Exception:
            pass
        try:
            # Share-delete open: deleting this recording succeeds even while
            # this stream is parked on a slow/paused client.  The stream is
            # registered so a delete can also shut it down outright.
            with open_read_share_delete(path) as fh:
                _register_stream(path, self.connection)
                try:
                    fh.seek(start)
                    remaining = length
                    while remaining > 0:
                        chunk = fh.read(min(_FILE_STREAM_CHUNK, remaining))
                        if not chunk:
                            # The file was truncated while streaming: advertise the
                            # short read by closing instead of holding the socket.
                            self.close_connection = True
                            break
                        self.wfile.write(chunk)
                        remaining -= len(chunk)
                    self.wfile.flush()
                finally:
                    _unregister_stream(path, self.connection)
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError, OSError):
            self.close_connection = True
        finally:
            # Streaming disabled the timeout (a paused player must not lose
            # its place); restore it so a keep-alive connection cannot be
            # held open forever after this response.
            try:
                self.connection.settimeout(getattr(self, "timeout", REQUEST_TIMEOUT_S))
            except Exception:
                pass

    # ------------------------------------------------------------------ HEAD
    def do_HEAD(self):
        try:
            self._check_host()
            parsed = urlparse(self.path)
            if parsed.path not in (
                "/api/recordings/file",
                "/api/recordings/scrub-proxy",
            ):
                return self._error("Not found", 404)
            recording = STATE.safe_recording_path(
                parse_qs(parsed.query).get("path", [""])[0], must_exist=True
            )
            if not recording or recording.suffix.lower() != ".mp4":
                return self._error("File not found", 404)
            if STATE.is_pending_delete(recording):
                return self._error("File not found", 404)
            target = recording
            if parsed.path == "/api/recordings/scrub-proxy":
                target = scrub_proxy_path(recording)
                if target.is_symlink() or not scrub_proxy_ready(recording, target):
                    return self._error("Smooth scrub preview is not ready", 404)
            try:
                size = target.stat().st_size
            except OSError:
                return self._error("Unable to read recording", 500)
            ctype = mimetypes.guess_type(str(target))[0] or "video/mp4"
            return self._serve_file_range(target, size, ctype)
        except _RequestError as e:
            self.close_connection = True
            return self._error(e.message, e.code)
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            return
        except Exception as e:
            STATE.log("error", _scrub_log_text(f"HEAD failed: {e}"))
            try:
                return self._error("Internal server error", 500)
            except Exception:
                return

    # --------------------------------------------------------------- OPTIONS
    def do_OPTIONS(self):
        try:
            self._check_host()
        except _RequestError as e:
            self.close_connection = True
            return self._error(e.message, e.code)
        # The local UI uses same-origin JSON requests; there is nothing to
        # preflight, so answer explicitly instead of BaseHTTPRequestHandler's
        # 501 (and never advertise CORS to other origins).
        self.close_connection = True
        return self._send(
            405,
            _json_bytes({"error": "Method Not Allowed"}),
            extra={"Allow": "GET, HEAD, POST, PUT, PATCH, DELETE"},
        )

    # ------------------------------------------------------------------ GET
    def do_GET(self):
        parsed = urlparse(self.path)
        path = parsed.path
        qs = parse_qs(parsed.query)
        try:
            self._check_host()
            if path == "/" or path == "/index.html":
                return self._static("index.html")
            if path == "/loading":
                return self._static("loading.html")
            if path.startswith("/vendor/") or path in (
                "/app.js", "/styles.css", "/favicon.svg", "/banner.png",
                "/glass.css", "/glass.js",  # optional Liquid Glass theme
                "/mica.css",  # optional Mica (Windows-style) theme
            ):
                return self._static(path.lstrip("/"))
            if path == "/api/bootstrap":
                return self._json(self._bootstrap())
            if path == "/api/accounts":
                return self._json({"accounts": STATE.accounts_public()})
            if path == "/api/settings":
                return self._json({"settings": STATE.settings})
            if path == "/api/update/status":
                return self._json({"update": UPDATER.status()})
            if path == "/api/recordings":
                return self._json({"recordings": STATE.recordings()})
            if path == "/api/recordings/thumb":
                recording, thumb = _safe_sidecar(
                    qs.get("path", [""])[0], ".jpg", must_exist=True
                )
                if not thumb or STATE.is_pending_delete(recording):
                    return self._error("Thumbnail not found", 404)
                try:
                    body = thumb.read_bytes()
                except OSError:
                    return self._error("Unable to read thumbnail", 500)
                return self._send(200, body, "image/jpeg")
            if path == "/api/recordings/metadata":
                recording, _sidecar = _safe_sidecar(
                    qs.get("path", [""])[0], ".json", must_exist=False
                )
                if not recording or STATE.is_pending_delete(recording):
                    return self._error("File not found", 404)
                return self._json(STATE.recording_metadata(recording))
            if path == "/api/recordings/scrub-proxy":
                recording = STATE.safe_recording_path(
                    qs.get("path", [""])[0], must_exist=True
                )
                if not recording or recording.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if STATE.is_pending_delete(recording):
                    return self._error("File not found", 404)
                proxy = scrub_proxy_path(recording)
                if proxy.is_symlink() or not scrub_proxy_ready(recording, proxy):
                    return self._error("Smooth scrub preview is not ready", 404)
                try:
                    size = proxy.stat().st_size
                except OSError:
                    return self._error("Unable to read scrub preview", 500)
                return self._serve_file_range(proxy, size, "video/mp4")
            if path == "/api/video/job":
                job_id = qs.get("id", [""])[0]
                job = JOBS.get(job_id) if JOBS and job_id else None
                if not job:
                    return self._error("Job not found", 404)
                # public() builds a fresh dict via asdict(); deep-copy it so a
                # client can never mutate the registry's live TrimJob.
                return self._json({"job": copy.deepcopy(job.public())})
            if path == "/api/heavy-job":
                token = qs.get("id", [""])[0]
                status = _heavy_snapshot(token) if token else {}
                if not status:
                    return self._error("Job not found", 404)
                return self._json({"job": status})
            if path == "/api/recordings/file":
                recording = STATE.safe_recording_path(
                    qs.get("path", [""])[0], must_exist=True
                )
                if not recording or recording.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if STATE.is_pending_delete(recording):
                    return self._error("File not found", 404)
                try:
                    size = recording.stat().st_size
                except OSError:
                    return self._error("Unable to read recording", 500)
                ctype = mimetypes.guess_type(str(recording))[0] or "video/mp4"
                return self._serve_file_range(recording, size, ctype)
            if path == "/api/stats":
                return self._json(STATE.stats_public())
            if path == "/api/stats/export":
                kind = qs.get("kind", ["summary"])[0]
                if kind not in _EXPORT_KINDS:
                    kind = "summary"
                stats = STATE.stats_public()
                output = io.StringIO()
                writer = csv.writer(output)
                if kind == "sessions":
                    writer.writerow(
                        ["username", "start", "end", "seconds", "status", "output"]
                    )
                    for session in stats.get("sessions_log", []):
                        writer.writerow(
                            [
                                session.get("username"),
                                session.get("start"),
                                session.get("end"),
                                session.get("seconds"),
                                session.get("status"),
                                session.get("output"),
                            ]
                        )
                elif kind == "samples":
                    writer.writerow(["username", "timestamp", "viewers"])
                    for name, data in stats.get("per_account", {}).items():
                        for sample in data.get("samples") or []:
                            if len(sample) > 1:
                                writer.writerow([name, sample[0], sample[1]])
                else:
                    writer.writerow(
                        [
                            "username", "sessions", "seconds", "peak_viewers",
                            "last_viewers", "samples",
                        ]
                    )
                    for name, data in stats.get("per_account", {}).items():
                        writer.writerow(
                            [
                                name,
                                data.get("sessions", 0),
                                data.get("seconds", 0),
                                data.get("peak_viewers", 0),
                                data.get("last_viewers", 0),
                                data.get("sample_count", 0),
                            ]
                        )
                filename = f"stats-{kind}.csv"
                return self._send(
                    200,
                    output.getvalue().encode("utf-8-sig"),
                    "text/csv; charset=utf-8",
                    {"Content-Disposition": f'attachment; filename="{filename}"'},
                )
            if path == "/api/logs":
                return self._json({"logs": list(STATE.logs)})
            if path == "/api/events":
                return self._events()
            if path.startswith("/api/preview/"):
                name = unquote(path[len("/api/preview/"):])
                return self._preview(name, qs)
            if path.startswith("/stream/"):
                name = unquote(path[len("/stream/"):])
                return self._stream(name, qs)
            if path.startswith("/hls/"):
                return self._hls(path, qs)
            if path == "/api/health":
                return self._json(
                    {
                        "ok": True,
                        "version": VERSION,
                        "test_build": test_build(),
                        **STATE.health_public(),
                    }
                )
            if path == "/api/telemetry/status":
                return self._json(
                    STATE.telemetry_public()
                    if callable(getattr(STATE, "telemetry_public", None))
                    else {"enabled_setting": STATE.settings.get("telemetry_enabled", True)}
                )
            if path == "/api/ui/heartbeat":
                touch_ui()
                return self._json({"ok": True})
            if path == "/api/request-stats":
                counts = request_snapshot()
                saved = (
                    counts.get("batch_skipped", 0)
                    + counts.get("batch_skipped_recording", 0)
                    + counts.get("batch_skipped_scheduled", 0)
                )
                return self._json(
                    {
                        "counts": counts,
                        "full_checks": counts.get("checks_full", 0),
                        "skipped_checks": saved,
                        "estimated_saved": saved,
                        "rate_limit_hits": counts.get("rate_limit_hits", 0),
                        "p95_latency_ms": counts.get("p95_latency_ms", 0),
                        "adaptive_factor": counts.get("adaptive_factor", 1.0),
                        "outcome_count": counts.get("outcome_count", 0),
                    }
                )
            if path == "/api/cookie-gate":
                return self._json({"show": cookie_gate_needed()})
            if path == "/api/cookie-profiles":
                return self._json({"profiles": cookie_profiles_public()})
            if path == "/api/cookie-import/status":
                with _COOKIE_IMPORT_LOCK:
                    if not _COOKIE_IMPORT.active:
                        return self._json(
                            _cookie_import_public({}, active=False)
                        )
                    try:
                        status = _COOKIE_IMPORT.read()
                    except Exception as exc:
                        return self._json(
                            _cookie_import_public(
                                {
                                    "logged_in": False,
                                    "count": 0,
                                    "error": _scrub_log_text(str(exc)),
                                },
                                active=True,
                            )
                        )
                return self._json(_cookie_import_public(status, active=True))
            if path.startswith("/api/cookie-profiles/"):
                try:
                    index = int(path.rsplit("/", 1)[-1])
                except ValueError:
                    return self._error("Invalid profile index")
                public = cookie_profiles_public()
                entry = next((p for p in public if p.get("index") == index), None)
                if entry is None:
                    return self._error("Profile not found", 404)
                # Metadata only: cookie values, sessionid and device_id are
                # secrets and are exposed solely by the guarded reveal route.
                # Deliberately exclude "keys" as well: even cookie *names*
                # (sessionid, sessionid_ss) are treated as sensitive here.
                return self._json(
                    {
                        "profile": {
                            "index": index,
                            "name": entry.get("name"),
                            "source": entry.get("source"),
                            "has_session": bool(entry.get("has_session")),
                            "accounts": list(entry.get("accounts") or []),
                        }
                    }
                )
            if path == "/api/recordings/export":
                output = io.StringIO()
                writer = csv.DictWriter(output, fieldnames=["name", "path", "size", "mtime", "status"])
                writer.writeheader()
                writer.writerows(
                    {key: item.get(key, "") for key in writer.fieldnames}
                    for item in STATE.recordings()
                )
                return self._send(
                    200,
                    output.getvalue().encode("utf-8-sig"),
                    "text/csv; charset=utf-8",
                    {"Content-Disposition": 'attachment; filename="recordings.csv"'},
                )
            return self._error("Not found", 404)
        except _RequestError as e:
            self.close_connection = True
            return self._error(e.message, e.code)
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            return
        except Exception as e:
            STATE.log("error", _scrub_log_text(f"Request failed: {e}"))
            try:
                return self._error("Internal server error", 500)
            except Exception:
                return

    # ----------------------------------------------------------------- POST
    def do_POST(self):
        parsed = urlparse(self.path)
        path = parsed.path
        try:
            self._guard()
            if path == "/api/accounts":
                data = self._body()
                raw_name = str(data.get("username") or "")
                name = (
                    _normalize_username(raw_name)
                    if "://" not in raw_name else raw_name
                )
                acc = STATE.add_account(name)
                if not acc:
                    return self._error("Invalid username")
                threading.Thread(target=STATE.check_account, args=(acc["username"],), daemon=True).start()
                return self._json({"account": acc})
            if path == "/api/accounts/quick-add":
                data = self._body()
                username = data.get("username")
                if not isinstance(username, str) or not username.strip():
                    return self._error("Username is required")
                raw_cancel_token = data.get("cancel_token") or data.get("cancelToken")
                cancel_token = str(raw_cancel_token or "").strip()[:120]
                cancel_event = None
                if cancel_token:
                    with _QUICK_ADD_LOCK:
                        cancel_event = _QUICK_ADD_CANCELS.setdefault(
                            cancel_token, threading.Event()
                        )
                try:
                    account, added, error = STATE.quick_add_and_resolve(
                        username, cancel_event=cancel_event
                    )
                finally:
                    if cancel_token:
                        with _QUICK_ADD_LOCK:
                            _QUICK_ADD_CANCELS.pop(cancel_token, None)
                if not account:
                    return self._error("Invalid username")
                return self._json(
                    {
                        "account": account,
                        "added": bool(added),
                        "live": bool(account.get("live")),
                        "error": error,
                    }
                )
            if path == "/api/accounts/quick-add-cancel":
                data = self._body()
                raw_cancel_token = data.get("cancel_token") or data.get("cancelToken")
                cancel_token = str(raw_cancel_token or "").strip()[:120]
                if cancel_token:
                    with _QUICK_ADD_LOCK:
                        event = _QUICK_ADD_CANCELS.setdefault(
                            cancel_token, threading.Event()
                        )
                        event.set()
                return self._json({"ok": True})
            if path == "/api/accounts/reorder":
                data = self._body()
                order = data.get("order")
                if not isinstance(order, list) or any(not isinstance(who, str) for who in order):
                    return self._error("order must be a list of usernames")
                STATE.reorder(order)
                return self._json({"ok": True})
            if path == "/api/check-all":
                if not STATE.check_all():
                    return self._error(
                        "Check all is cooling down. Please wait 65 seconds.",
                        429,
                    )
                return self._json({"ok": True})
            if path == "/api/update/check":
                return self._json({"update": UPDATER.start_check(VERSION, force=True)})
            if path == "/api/stop-all":
                STATE.stop_all()
                return self._json({"ok": True})
            if path == "/api/retry":
                data = self._body()
                account = STATE.start_recording(str(data.get("username") or ""))
                if not account:
                    return self._error("Account not found", 404)
                return self._json({"account": account})
            if path == "/api/logs/clear":
                with STATE.lock:
                    STATE.logs.clear()
                return self._json({"ok": True})
            if path == "/api/request-stats/reset":
                reset_request_metrics()
                return self._json({"ok": True})
            if path == "/api/recordings/delete":
                data = self._body()
                p = STATE.safe_recording_path(data.get("path", ""), must_exist=True)
                if not p or p.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if _is_active(p):
                    return self._error("Recording is currently in progress", 409)

                sidecar = _read_json_dict(p.with_suffix(".json")) or {}

                # Recheck immediately before removing the recording: a job may
                # have started while sidecar metadata was being inspected.
                if _is_active(p):
                    return self._error("Recording is currently in progress", 409)
                # Release this server's own streams first (player, scrub
                # preview, filmstrip, thumbnails — in any tab): a stream
                # parked on a paused client would otherwise hold the file
                # open indefinitely.  Recordings are also opened with
                # FILE_SHARE_DELETE, so the unlink below succeeds even if a
                # stream thread is still unwinding.
                _release_streams_for(p)
                _wait_for_streams_released(p)
                try:
                    outcome = STATE.delete_recording_file(
                        p, sidecar, sync_timeout=_DELETE_SYNC_TIMEOUT_S
                    )
                except Exception as exc:
                    raise _RequestError("Could not delete recording", 503) from exc
                if outcome == "pending":
                    # Another program (external player, ffmpeg job, ...)
                    # still holds the file.  It is hidden everywhere and
                    # the background reaper finishes the job — no retry
                    # from the user needed.
                    STATE.log(
                        "warn",
                        f"{p.name} is still in use by another program; "
                        "deletion will finish automatically.",
                    )
                    return self._json({"ok": True, "pending": True})
                STATE.log("info", f"Deleted {p.name}")
                return self._json({"ok": True})
            if path == "/api/recordings/reveal":
                data = self._body()
                p = STATE.safe_recording_path(data.get("path", ""), must_exist=True)
                if not p or p.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if sys.platform.startswith("win"):
                    subprocess.Popen(["explorer", "/select,", str(p)])
                elif sys.platform == "darwin":
                    subprocess.Popen(["open", "-R", str(p)])
                else:
                    subprocess.Popen(["xdg-open", str(p.parent)])
                return self._json({"ok": True})
            if path == "/api/recordings/play":
                data = self._body()
                p = STATE.safe_recording_path(data.get("path", ""), must_exist=True)
                if not p or p.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if sys.platform.startswith("win"):
                    os.startfile(str(p))  # noqa: S606
                elif sys.platform == "darwin":
                    subprocess.Popen(["open", str(p)])
                else:
                    subprocess.Popen(["xdg-open", str(p)])
                return self._json({"ok": True})
            if path == "/api/open-folder":
                folder = Path(STATE.settings.get("output_dir") or ".").expanduser().resolve()
                folder.mkdir(parents=True, exist_ok=True)
                if sys.platform.startswith("win"):
                    os.startfile(str(folder))  # noqa: S606
                elif sys.platform == "darwin":
                    subprocess.Popen(["open", str(folder)])
                else:
                    subprocess.Popen(["xdg-open", str(folder)])
                return self._json({"ok": True})
            if path == "/api/maintenance/retention":
                return self._json({"deleted": STATE.cleanup_retention()})
            if path == "/api/recordings/scrub-proxy":
                data = self._body()
                p = STATE.safe_recording_path(data.get("path", ""), must_exist=True)
                if not p or p.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if STATE.is_pending_delete(p):
                    return self._error("File not found", 404)
                proxy = scrub_proxy_path(p)
                if not proxy.is_symlink() and scrub_proxy_ready(p, proxy):
                    return self._json({"ready": True})
                try:
                    st = p.stat()
                    key = f"scrub-proxy:{p}|{st.st_mtime_ns}|{st.st_size}"
                except OSError:
                    return self._error("File not found", 404)

                def _prepare_proxy():
                    ready = bool(STATE.build_scrub_proxy(str(p)))
                    return {
                        "ready": ready,
                        "error": None if ready else "Could not prepare scrub preview",
                        "status": "done" if ready else "error",
                    }

                status, token, created = _heavy_submit(key, _prepare_proxy)
                return self._json(
                    {"ready": False, "job": token, "status": status["status"]},
                    202,
                )
            if path == "/api/recordings/optimize":
                data = self._body()
                p = STATE.safe_recording_path(data.get("path", ""), must_exist=True)
                if not p or p.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if _is_active(p):
                    return self._error("Recording is currently in progress", 409)
                if STATE.is_pending_delete(p):
                    return self._error("Recording is being deleted", 409)

                def _work():
                    if _is_active(p):
                        return {
                            "ok": False,
                            "status": "error",
                            "error": "Recording is currently in progress",
                        }
                    return {"ok": bool(STATE.optimize_recording(str(p))), "status": "done"}

                status, token, created = _heavy_submit(f"optimize:{p}", _work)
                return self._json(
                    {"ok": True, "status": status["status"], "job": token}, 202
                )
            if path == "/api/recordings/optimize-all":
                def _work_all():
                    fixed = 0
                    skipped_active: list[str] = []
                    failed: list[str] = []
                    try:
                        recordings = STATE.recordings()
                    except Exception as exc:
                        return {
                            "ok": False,
                            "status": "error",
                            "error": _scrub_log_text(str(exc)),
                        }

                    for rec in recordings:
                        raw_path = None
                        try:
                            raw_path = rec.get("path") if isinstance(rec, dict) else None
                            if not isinstance(raw_path, str):
                                continue
                            if rec.get("faststart"):
                                continue
                            p = STATE.safe_recording_path(raw_path, must_exist=True)
                            if not p or p.suffix.lower() != ".mp4":
                                continue
                        except Exception:
                            # A single unreadable/unresolvable recording must
                            # not prevent independent recordings being scanned.
                            failed.append(str(raw_path or "<unknown>"))
                            continue

                        # Re-check immediately before dispatching work. Active
                        # verification failures are authoritative and fail closed.
                        if _is_active(p):
                            skipped_active.append(str(p))
                            continue
                        try:
                            if STATE.optimize_recording(str(p)):
                                fixed += 1
                        except _RequestError:
                            raise
                        except Exception as exc:
                            failed.append(str(p))
                            STATE.log(
                                "error",
                                _scrub_log_text(
                                    f"Could not optimize {p.name}: {exc}"
                                ),
                            )

                    if skipped_active or failed:
                        return {
                            "ok": False,
                            "deleted": 0,
                            "fixed": fixed,
                            "status": "error",
                            "error": (
                                "One or more recordings are currently in progress"
                                if skipped_active and not failed
                                else "One or more recordings could not be optimized"
                            ),
                            "skipped_active": skipped_active,
                            "failed": failed,
                        }
                    if fixed:
                        try:
                            STATE.broadcast("recordings", {})
                        except Exception:
                            pass
                    return {"ok": True, "deleted": 0, "fixed": fixed, "status": "done"}

                status, token, created = _heavy_submit("optimize-all", _work_all)
                return self._json(
                    {"ok": True, "status": status["status"], "job": token}, 202
                )
            if path == "/api/recordings/repair":
                data = self._body()
                p = STATE.safe_recording_path(data.get("path", ""), must_exist=True)
                if not p or p.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if _is_active(p):
                    return self._error("Recording is currently in progress", 409)
                if STATE.is_pending_delete(p):
                    return self._error("Recording is being deleted", 409)

                def _work_repair():
                    if _is_active(p):
                        return {
                            "ok": False,
                            "status": "error",
                            "error": "Recording is currently in progress",
                        }
                    return {
                        "ok": bool(STATE.repair_timestamps(str(p))), "status": "done"
                    }

                status, token, created = _heavy_submit(f"repair:{p}", _work_repair)
                return self._json(
                    {"ok": True, "status": status["status"], "job": token}, 202
                )
            if path == "/api/video/trim":
                if JOBS is None:
                    return self._error("Video editor is unavailable", 503)
                data = self._body()
                raw_path = data.get("path")
                if not isinstance(raw_path, str):
                    return self._error("File not found", 404)
                source = STATE.safe_recording_path(raw_path, must_exist=True)
                if not source or source.suffix.lower() != ".mp4":
                    return self._error("File not found", 404)
                if _is_active(source):
                    return self._error("Recording is currently in progress", 409)
                if STATE.is_pending_delete(source):
                    return self._error("Recording is being deleted", 409)
                start = _video_number(data.get("start"), "start")
                end = _video_number(data.get("end"), "end")
                if start < 0 or end <= start:
                    return self._error("start and end must satisfy 0 <= start < end")
                mode = data.get("mode", "precise")
                if mode not in _VIDEO_MODES:
                    return self._error("mode must be precise or fast")
                name = _video_output_name(data.get("name"), source)
                ffmpeg_path = str(STATE.settings.get("ffmpeg_path") or "ffmpeg")
                encoder = str(STATE.settings.get("encoder") or "auto")
                try:
                    duration = _video_duration(probe_video(source, ffmpeg_path))
                except Exception:
                    duration = None
                if duration is not None:
                    if start >= duration:
                        return self._error("start is beyond the end of the recording")
                    if end > duration + _VIDEO_DURATION_TOLERANCE:
                        return self._error("end is beyond the end of the recording")
                    end = min(end, duration)
                if end - start < _VIDEO_MIN_CLIP:
                    return self._error(
                        f"Clip must be at least {_VIDEO_MIN_CLIP} seconds long"
                    )
                folder = STATE.output_folder()
                folder.mkdir(parents=True, exist_ok=True)
                output_path, output_name = _video_output_path(folder, name)
                STATE.log(
                    "info",
                    f"Trimming {source.name} [{start:.2f}s → {end:.2f}s] to "
                    f"{output_name} ({mode} mode).",
                )

                # Trims run on the same bounded pool as the other heavy jobs.
                # The worker stays occupied until the editor calls back, which
                # keeps the number of concurrent ffmpeg processes capped.
                def _run_trim():
                    if _is_active(source):
                        return {
                            "status": "error",
                            "error": "Recording is currently in progress",
                        }

                    done_event = threading.Event()

                    def _complete(job):
                        try:
                            finished = getattr(job, "status", None) == "done"
                            label = getattr(job, "output_name", None) or "clip"
                            message = getattr(job, "message", None) or ""
                            STATE.log(
                                "success" if finished else "error",
                                _scrub_log_text(f"Trim {label}: {message}"),
                            )
                            STATE.broadcast("recordings", {})
                        except Exception as exc:
                            STATE.log(
                                "error",
                                _scrub_log_text(f"Trim completion callback failed: {exc}"),
                            )
                        finally:
                            done_event.set()

                    try:
                        job = JOBS.start(
                            source, output_path, start, end,
                            output_name=output_name,
                            ffmpeg_path=ffmpeg_path,
                            encoder=encoder,
                            mode=mode,
                            on_complete=_complete,
                        )
                    except TrimError as exc:
                        return {"status": "error", "error": str(exc)}
                    result = {
                        "status": "running",
                        "job": copy.deepcopy(job.public()),
                        "path": str(output_path),
                        "name": output_name,
                    }
                    done_event.wait(TRIM_MAX_WAIT_S)
                    return result

                status, token, created = _heavy_submit(f"trim:{source}", _run_trim)
                # The UI needs the immediate job id. Give the pool a short
                # window to publish it; fall back to a pollable 202 if busy.
                deadline = time.monotonic() + TRIM_START_WAIT_S
                while created and time.monotonic() < deadline:
                    snapshot = _heavy_snapshot(token)
                    if snapshot.get("job") or snapshot.get("status") == "error":
                        break
                    time.sleep(0.02)
                snapshot = _heavy_snapshot(token)
                if snapshot.get("job"):
                    return self._json(
                        {
                            "job": snapshot["job"],
                            "path": snapshot.get("path") or str(output_path),
                            "name": snapshot.get("name") or output_name,
                            "status": "accepted",
                            "token": token,
                        },
                        202,
                    )
                if snapshot.get("status") == "error":
                    return self._error(snapshot.get("error") or "Trim failed", 400)
                return self._json({"status": "queued", "token": token}, 202)
            if path.startswith("/api/cookie-profiles/") and path.endswith("/reveal"):
                self._body()  # enforce the same strict JSON contract as other POSTs
                raw_index = path[len("/api/cookie-profiles/"):-len("/reveal")].strip("/")
                try:
                    index = int(raw_index)
                except ValueError:
                    return self._error("Invalid profile index")
                try:
                    secrets = _state_api("cookie_profile_secrets", index)
                except _RequestError as e:
                    return self._error(e.message, e.code)
                if not secrets:
                    return self._error("Profile not found", 404)
                return self._json(
                    {
                        "profile": {
                            "cookies": secrets.get("cookies") or {},
                            "device_id": secrets.get("device_id"),
                        }
                    }
                )
            if path == "/api/ui/heartbeat":
                self._body()
                touch_ui()
                return self._json({"ok": True})
            if path == "/api/cookie-gate/ack":
                self._body()
                ack_cookie_gate()
                return self._json({"ok": True, "show": False})
            if path == "/api/cookie-import/start":
                self._body()
                with _COOKIE_IMPORT_LOCK:
                    if _COOKIE_IMPORT.active:
                        try:
                            info = _COOKIE_IMPORT.read()
                        except Exception as exc:
                            return self._json(
                                _cookie_import_public(
                                    {
                                        "logged_in": False,
                                        "count": 0,
                                        "error": _scrub_log_text(str(exc)),
                                    },
                                    active=True,
                                )
                            )
                        return self._json(
                            _cookie_import_public(
                                info, active=True, include_start=True
                            )
                        )
                    try:
                        info = _COOKIE_IMPORT.start()
                    except Exception as exc:
                        return self._error(_scrub_log_text(str(exc)), 500)
                return self._json(
                    _cookie_import_public(info, active=True, include_start=True)
                )
            if path == "/api/cookie-import/finish":
                data = self._body()
                name = str(data.get("name") or "TikTok login").strip()[:60]
                with _COOKIE_IMPORT_LOCK:
                    if not _COOKIE_IMPORT.active:
                        return self._error("The helper browser is not open")
                    try:
                        result = _COOKIE_IMPORT.read()
                    except Exception as exc:
                        return self._error(_scrub_log_text(str(exc)), 500)
                    if not result.get("logged_in"):
                        return self._error("Log in to TikTok in the helper window first")
                    profiles = add_cookie_profile(name, result["cookies"])
                    if profiles is None:
                        return self._error("Could not save the cookies")
                    index = len(profiles) - 1  # 0-based, like every other profile route
                    assigned = _state_api("assign_cookie_profile_to_all", index)
                    _COOKIE_IMPORT.stop()
                STATE.log(
                    "success",
                    _scrub_log_text(
                        f"Imported TikTok cookies as '{name}' for {assigned} accounts."
                    ),
                )
                return self._json({"profiles": profiles, "assigned": assigned, "index": index})
            if path == "/api/cookie-import/cancel":
                self._body()
                with _COOKIE_IMPORT_LOCK:
                    _COOKIE_IMPORT.stop()
                return self._json({"active": False})
            if path == "/api/cookie-profiles":
                data = self._body()
                profiles = add_cookie_profile(
                    str(data.get("name") or ""), data.get("cookies")
                )
                if profiles is None:
                    return self._error("Invalid profile: provide a non-empty cookies object")
                STATE.log("info", "Added a cookie profile.")
                return self._json({"profiles": profiles})
            if path == "/api/backup":
                backup = STATE.output_folder() / "tiktok-recorder-backup.json"
                backup.parent.mkdir(parents=True, exist_ok=True)
                try:
                    metadata = _state_api("atomic_backup", backup)
                except _RequestError as e:
                    return self._error(e.message, e.code)
                except Exception as e:
                    STATE.log("error", _scrub_log_text(f"Backup failed: {e}"))
                    return self._error("Backup failed", 500)
                result = {"path": str(backup)}
                if isinstance(metadata, dict):
                    result.update(metadata)
                return self._json(result)

            # /api/accounts/<name>/<action>
            if path.startswith("/api/accounts/"):
                parts = [p for p in path.split("/") if p]
                if len(parts) == 4:
                    name = _normalize_username(unquote(parts[2]))
                    action = parts[3]
                    if action == "check":
                        info = STATE.check_account(name)
                        return self._json({"account": info})
                    if action == "record":
                        info = STATE.start_recording(name)
                        return self._json({"account": info})
                    if action == "stop":
                        STATE.stop_recording(name)
                        return self._json({"ok": True, "account": STATE.public_account(name)})
            return self._error("Not found", 404)
        except _RequestError as e:
            self.close_connection = True
            return self._error(e.message, e.code)
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            return
        except Exception as e:
            STATE.log("error", _scrub_log_text(f"Request failed: {e}"))
            try:
                return self._error("Internal server error", 500)
            except Exception:
                return

    # ----------------------------------------------------------------- PATCH
    def do_PATCH(self):
        parsed = urlparse(self.path)
        path = parsed.path
        try:
            self._guard()
            if path.startswith("/api/cookie-profiles/"):
                raw_index = path[len("/api/cookie-profiles/"):]
                try:
                    index = int(raw_index)
                except ValueError:
                    return self._error("Invalid profile index")
                try:
                    profiles = update_cookie_profile(index, self._body())
                except ValueError as e:
                    return self._error(str(e))
                if profiles is None:
                    return self._error("Profile not found", 404)
                STATE.log("info", f"Updated cookie profile {index}.")
                return self._json({"profiles": profiles})
            if path.startswith("/api/accounts/"):
                name = _normalize_username(unquote(path[len("/api/accounts/"):]))
                data = dict(self._body())
                if "priority" in data:
                    data["priority"] = _strict_integer(
                        data["priority"], message="priority must be an integer"
                    )
                if "auto_record" in data:
                    raw = data["auto_record"]
                    if not isinstance(raw, bool):
                        # Same string-boolean contract PUT /api/settings adopts.
                        raw = str(raw).lower() in ("1", "true", "yes", "on")
                    STATE.set_auto_record(name, raw)
                account = STATE.update_account(name, data)
                if account is None:
                    return self._error("Account not found", 404)
                return self._json({"ok": True, "account": account})
            return self._error("Not found", 404)
        except _RequestError as e:
            self.close_connection = True
            return self._error(e.message, e.code)
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            return
        except Exception as e:
            STATE.log("error", _scrub_log_text(f"PATCH {path} failed: {e}"))
            try:
                return self._error("Internal server error", 500)
            except Exception:
                return

    # ----------------------------------------------------------------- DELETE
    def do_DELETE(self):
        parsed = urlparse(self.path)
        path = parsed.path
        try:
            self._guard()
            if path.startswith("/api/cookie-profiles/"):
                raw_index = path[len("/api/cookie-profiles/"):]
                try:
                    index = int(raw_index)
                except ValueError:
                    return self._error("Invalid profile index")
                profiles = delete_cookie_profile(index)
                if profiles is None:
                    return self._error("Profile not found", 404)
                STATE.log("info", f"Deleted cookie profile {index}.")
                return self._json({"profiles": profiles})
            if path.startswith("/api/accounts/"):
                name = _normalize_username(unquote(path[len("/api/accounts/"):]))
                STATE.remove_account(name)
                return self._json({"ok": True})
            return self._error("Not found", 404)
        except _RequestError as e:
            self.close_connection = True
            return self._error(e.message, e.code)
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            return
        except Exception as e:
            STATE.log("error", _scrub_log_text(f"DELETE {path} failed: {e}"))
            try:
                return self._error("Internal server error", 500)
            except Exception:
                return

    # ------------------------------------------------------------------- PUT
    def do_PUT(self):
        parsed = urlparse(self.path)
        path = parsed.path
        try:
            self._guard()
            if path == "/api/settings":
                data = self._body()
                # Every known string setting must really be a string; reject
                # malformed payloads instead of silently coercing them.
                for key, value in data.items():
                    if key in _STRING_SETTINGS and not isinstance(value, str):
                        raise _RequestError(f"{key} must be a string")
                    if isinstance(value, str) and any(
                        ch in value for ch in ("\x00", "\r", "\n")
                    ):
                        raise _RequestError(f"{key} contains invalid characters")
                if "webhook_url" in data and data["webhook_url"]:
                    if validate_webhook_url is None:
                        raise _RequestError("Webhook validation unavailable", 503)
                    try:
                        valid = bool(validate_webhook_url(data["webhook_url"]))
                    except (ValueError, TypeError):
                        valid = False
                    if not valid:
                        raise _RequestError("Invalid webhook_url")
                if "discord_client_id" in data and data["discord_client_id"]:
                    if not re.fullmatch(r"\d{17,20}", str(data["discord_client_id"]).strip()):
                        raise _RequestError(
                            "discord_client_id must be the numeric Discord Application ID"
                        )
                if "ffmpeg_path" in data and not _valid_ffmpeg_path(data["ffmpeg_path"]):
                    raise _RequestError(
                        "ffmpeg_path must be a PATH name such as ffmpeg.exe "
                        "or a binary inside the app folder"
                    )
                if "encoder" in data and data["encoder"] not in _ENCODER_CHOICES:
                    raise _RequestError("encoder must be a supported encoder name")
                if "output_dir" in data and not _valid_output_dir(data["output_dir"]):
                    raise _RequestError("output_dir is not an acceptable directory")
                error = _validate_human_settings(data, STATE.settings)
                if error:
                    return self._error(error)
                bool_keys = (
                    "auto_record", "notify_all_live", "telegram", "use_tikrec",
                    "notify_on_live", "notify_on_start", "notify_on_finish",
                    "notify_on_error", "notify_sound", "rate_saver",
                    "update_check_enabled", "telemetry_enabled", "liquid_glass",
                    "discord_presence",
                )
                numeric = {}
                for key, default, minimum, maximum, integer in (
                    ("poll_interval", 90, 65, None, True),
                    ("check_concurrency", 3, 1, 8, True),
                    ("grid_max_tiles", 4, 1, 9, True),
                    ("offline_backoff_max", 900, 65, 7200, True),
                    ("min_free_gb", 0, 0, None, False),
                    ("retention_days", 0, 0, None, True),
                    ("max_recording_seconds", 0, 0, None, True),
                    ("max_concurrent", 9, 1, None, True),
                ):
                    numeric[key] = _coerce_setting_number(
                        data, STATE.settings, key, default, minimum, maximum, integer
                    )

                updates = {}
                for k, v in data.items():
                    if k in STATE.settings or k in _HUMAN_KEYS:
                        if k in bool_keys and not isinstance(v, bool):
                            v = str(v).lower() in ("1", "true", "yes", "on")
                        updates[k] = v
                updates.update(numeric)
                if updates.get("theme", STATE.settings.get("theme")) not in ("dark", "light"):
                    updates["theme"] = "dark"
                # One window material at a time. An explicit window_material
                # wins; a payload carrying only the legacy liquid_glass
                # flag (older clients/backups) derives the material from
                # it. normalise_* re-syncs the liquid_glass mirror; only
                # write the keys back when the payload touched either one
                # so unrelated saves leave the stored choice untouched.
                if "window_material" in updates or "liquid_glass" in updates:
                    merged = dict(STATE.settings)
                    merged.update(updates)
                    if "window_material" not in updates:
                        # Legacy-only payload (liquid_glass flag): derive
                        # the material from it instead of keeping the
                        # currently stored material.
                        merged.pop("window_material", None)
                    normalise_window_material(merged)
                    updates["window_material"] = merged["window_material"]
                    updates["liquid_glass"] = merged["liquid_glass"]
                with STATE.lock:
                    STATE.settings.update(updates)
                    STATE.save()
                    settings = dict(STATE.settings)
                STATE.log("info", "Settings saved.")
                # Apply a telemetry on/off or endpoint change immediately.
                try:
                    STATE.refresh_telemetry()
                except Exception:
                    pass
                # Same for the Discord Rich Presence opt-in/client id.
                try:
                    STATE.refresh_discord_presence()
                except Exception:
                    pass
                return self._json({"settings": settings})
            return self._error("Not found", 404)
        except _RequestError as e:
            self.close_connection = True
            return self._error(e.message, e.code)
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            return
        except Exception as e:
            STATE.log("error", _scrub_log_text(f"Request failed: {e}"))
            try:
                return self._error("Internal server error", 500)
            except Exception:
                return

    # --------------------------------------------------------------- helpers
    def _bootstrap(self):
        recordings = STATE.recordings()
        return {
            "version": VERSION,
            "update": UPDATER.status(),
            "test_build": test_build(),
            "accounts": STATE.accounts_public(),
            "settings": STATE.settings,
            "stats": STATE.stats_public(),
            "recordings": recordings[:60],
            "storage_bytes": sum(r.get("size") or 0 for r in recordings),
            "logs": list(STATE.logs)[-150:],
            "storage": STATE.storage_status(),
            "telemetry": STATE.telemetry_public()
            if callable(getattr(STATE, "telemetry_public", None))
            else {"enabled_setting": STATE.settings.get("telemetry_enabled", True)},
            "discord": STATE.discord_public()
            if callable(getattr(STATE, "discord_public", None))
            else {"enabled": False, "state": "off", "connected": False},
        }

    def _static(self, rel: str):
        target = (WEB_DIR / rel).resolve()
        if not target.is_relative_to(WEB_DIR.resolve()) or not target.exists():
            return self._error("Not found", 404)
        ctype = mimetypes.guess_type(str(target))[0] or "application/octet-stream"
        if target.suffix == ".js":
            ctype = "application/javascript"
        try:
            body = target.read_bytes()
        except Exception:
            return self._error("Read error", 500)
        return self._send(200, body, ctype)

    def _events(self):
        global _SSE_CONNECTIONS
        with _SSE_LOCK:
            if _SSE_CONNECTIONS >= SSE_MAX_CONNECTIONS:
                return self._error("Too many event subscribers", 429)
            _SSE_CONNECTIONS += 1
        q = None
        response_started = False
        try:
            q = STATE.subscribe()
            self._chunk_start("text/event-stream", {"Connection": "keep-alive"})
            response_started = True
            self._chunk(b"retry: 2000\n\n")
            self._chunk(
                b"event: hello\ndata: "
                + _json_bytes({"ok": True, "version": VERSION})
                + b"\n\n"
            )
            while True:
                try:
                    if hasattr(q, "full") and q.full():
                        self._chunk(
                            b'event: overflow\ndata: {"error":"event queue full"}\n\n'
                        )
                        break
                    msg = q.get(timeout=SSE_HEARTBEAT_S)
                    self._chunk(b"data: " + _json_bytes(msg) + b"\n\n")
                except queue.Empty:
                    self._chunk(b": ping\n\n")
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            self.close_connection = True
        except Exception as exc:
            self.close_connection = True
            # Before _chunk_start() succeeds no response is committed, so the
            # caller may still send an error. Once streaming starts, contain
            # failures here instead of appending a second HTTP response.
            if not response_started:
                raise
            try:
                STATE.log(
                    "error",
                    _scrub_log_text(f"Event stream failed: {exc}"),
                )
            except Exception:
                pass
            return
        finally:
            with _SSE_LOCK:
                _SSE_CONNECTIONS = max(0, _SSE_CONNECTIONS - 1)
            if q is not None:
                try:
                    STATE.unsubscribe(q)
                except Exception as exc:
                    try:
                        STATE.log(
                            "error",
                            _scrub_log_text(f"Event unsubscribe failed: {exc}"),
                        )
                    except Exception:
                        pass
            self.close_connection = True
            if response_started:
                try:
                    self._chunk_end()
                except Exception:
                    self.close_connection = True

    def _preview(self, name: str, qs: dict):
        key = name.lower()
        acc = STATE.accounts.get(key)
        if not acc:
            return self._error("Unknown account", 404)
        streams = acc.get("streams") or []
        # GET must never trigger a network check. Clients call the guarded
        # POST /api/accounts/<name>/check explicitly to refresh live state.
        if not streams:
            return self._error("No stream available — check the account first", 409)
        try:
            idx = int((qs.get("q") or ["0"])[0])
        except Exception:
            idx = 0
        idx = max(0, min(idx, len(streams) - 1))
        sel = streams[idx]
        # Let the Discord status follow what is being previewed.
        try:
            STATE.note_preview(acc["username"])
        except Exception:
            pass
        if sel.get("format") == "hls":
            url = f"/hls/{quote(acc['username'])}/playlist.m3u8?q={idx}"
            mode = "hls"
        else:
            url = f"/stream/{quote(acc['username'])}?q={idx}"
            mode = "flv"
        return self._json(
            {
                "mode": mode,
                "url": url,
                "quality": sel.get("label"),
                "qualities": [
                    {"label": s.get("label"), "format": s.get("format")}
                    for s in streams
                ],
                "username": acc["username"],
            }
        )

    def _stream(self, name: str, qs: dict):
        response_started = False
        try:
            key = name.lower()
            acc = STATE.accounts.get(key)
            if not acc:
                return self._error("Unknown account", 404)
            streams = acc.get("streams") or []
            if not streams:
                return self._error("No stream", 409)
            try:
                idx = int((qs.get("q") or ["0"])[0])
            except Exception:
                idx = 0
            idx = max(0, min(idx, len(streams) - 1))
            url = streams[idx].get("url")
            if not url:
                return self._error("No stream", 409)

            self._chunk_start("video/x-flv")
            response_started = True
            profile = _cookie_profile(acc.get("cookie_profile"))
            gone = threading.Event()

            def write_chunk(data: bytes):
                try:
                    self._chunk(data)
                except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
                    gone.set()
                    raise

            try:
                stream_mod.pipe_flv(
                    url,
                    write=write_chunk,
                    cookies=profile["cookies"],
                    device_id=profile["device_id"],
                    should_stop=gone.is_set,
                    proxy=STATE.settings.get("proxy") or None,
                    on_splice=lambda n: STATE.log(
                        "info",
                        f"Preview: repaired {n} timestamp jump(s) — live picture stays continuous.",
                    ),
                    reconnect=True,
                )
            except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
                self.close_connection = True
            except Exception as exc:
                self.close_connection = True
                try:
                    STATE.log(
                        "error",
                        _scrub_log_text(f"Live preview stream failed: {exc}"),
                    )
                except Exception:
                    pass
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            self.close_connection = True
            return
        except Exception as exc:
            self.close_connection = True
            if not response_started:
                raise
            try:
                STATE.log(
                    "error",
                    _scrub_log_text(f"Live preview stream failed: {exc}"),
                )
            except Exception:
                pass
            return
        finally:
            self.close_connection = True
            if response_started:
                try:
                    self._chunk_end()
                except Exception:
                    self.close_connection = True

    def _hls(self, path: str, qs: dict):
        response_started = False
        try:
            parts = [p for p in path.split("/") if p]
            if len(parts) < 3:
                return self._error("Bad HLS path", 400)
            name = unquote(parts[1])
            kind = parts[2]
            acc = STATE.accounts.get(name.lower())
            if not acc:
                return self._error("Unknown account", 404)
            try:
                idx = int((qs.get("q") or ["0"])[0])
            except Exception:
                idx = 0
            streams = acc.get("streams") or []
            idx = max(0, min(idx, len(streams) - 1)) if streams else 0

            if kind == "playlist.m3u8":
                if not streams:
                    return self._error("No stream", 409)
                url = streams[idx].get("url")
                try:
                    profile = _cookie_profile(acc.get("cookie_profile"))
                    text = stream_mod.fetch_playlist(
                        url,
                        acc["username"],
                        idx,
                        profile["cookies"],
                        profile["device_id"],
                        proxy=STATE.settings.get("proxy") or None,
                    )
                except Exception as e:
                    try:
                        STATE.log(
                            "error",
                            _scrub_log_text(
                                f"Playlist fetch failed for {name}: "
                                f"{type(e).__name__}: {e}"
                            ),
                        )
                    except Exception:
                        pass
                    return self._error("Playlist unavailable", 502)
                return self._send(
                    200, text.encode("utf-8"), "application/vnd.apple.mpegurl"
                )

            if kind == "asset":
                target = (qs.get("u") or [""])[0]
                if not target:
                    return self._error("Missing url", 400)
                profile = _cookie_profile(acc.get("cookie_profile"))
                # HLS master playlists point at variant playlists, which in turn
                # contain the media segments. Recursively rewrite those playlists;
                # sending a nested .m3u8 through pipe_asset would return its raw
                # relative URLs to the browser at the wrong origin.
                if urlparse(target).path.lower().endswith(".m3u8"):
                    # Never let the recursive playlist branch bypass pipe_asset's
                    # CDN allowlist + DNS safety checks.
                    if not stream_mod._allowed(target):
                        return self._error("Playlist unavailable", 502)
                    try:
                        text = stream_mod.fetch_playlist(
                            target,
                            acc["username"],
                            idx,
                            profile["cookies"],
                            profile["device_id"],
                            proxy=STATE.settings.get("proxy") or None,
                        )
                    except Exception as e:
                        try:
                            STATE.log(
                                "error",
                                _scrub_log_text(
                                    f"Variant playlist fetch failed for {name}: "
                                    f"{type(e).__name__}: {e}"
                                ),
                            )
                        except Exception:
                            pass
                        return self._error("Playlist unavailable", 502)
                    return self._send(
                        200, text.encode("utf-8"), "application/vnd.apple.mpegurl"
                    )
                self._chunk_start("video/mp2t")
                response_started = True
                gone = threading.Event()

                def write_chunk(data: bytes):
                    try:
                        self._chunk(data)
                    except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
                        gone.set()
                        raise

                try:
                    stream_mod.pipe_asset(
                        target,
                        write=write_chunk,
                        cookies=profile["cookies"],
                        device_id=profile["device_id"],
                        proxy=STATE.settings.get("proxy") or None,
                        should_stop=gone.is_set,
                    )
                except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
                    self.close_connection = True
                except Exception as exc:
                    self.close_connection = True
                    try:
                        STATE.log(
                            "error",
                            _scrub_log_text(f"HLS asset stream failed: {exc}"),
                        )
                    except Exception:
                        pass
                return
            return self._error("Not found", 404)
        except (BrokenPipeError, ConnectionAbortedError, ConnectionResetError):
            self.close_connection = True
            return
        except Exception as exc:
            self.close_connection = True
            if not response_started:
                raise
            try:
                STATE.log("error", _scrub_log_text(f"HLS stream failed: {exc}"))
            except Exception:
                pass
            return
        finally:
            if response_started:
                try:
                    self._chunk_end()
                except Exception:
                    self.close_connection = True
            if response_started:
                self.close_connection = True


class _QuietServer(ThreadingHTTPServer):
    """Preview streams get aborted all the time; that is not an error worth logging."""

    daemon_threads = True
    request_queue_size = 128

    def handle_error(self, request, client_address):
        exc = sys.exc_info()[1]
        if isinstance(exc, (ConnectionResetError, ConnectionAbortedError, BrokenPipeError)):
            return
        super().handle_error(request, client_address)


def create_server(host="127.0.0.1", port=0):
    """Bind only to loopback addresses; never expose the unauthenticated API."""
    try:
        if host.lower() == "localhost":
            is_loopback = True
        else:
            is_loopback = ipaddress.ip_address(host).is_loopback
    except (ValueError, AttributeError):
        is_loopback = False
    if not is_loopback:
        raise ValueError("Refusing to bind the web UI to a non-loopback address")
    httpd = _QuietServer((host, port), Handler)
    return httpd


def stop_cookie_import():
    """Close the guided cookie helper browser, if one is open."""
    with _COOKIE_IMPORT_LOCK:
        _COOKIE_IMPORT.stop()


def serve_background(host="127.0.0.1", port=0):
    httpd = create_server(host, port)
    thread = threading.Thread(target=httpd.serve_forever, daemon=True, name="webui")
    thread.start()
    return httpd, httpd.server_address[1]
