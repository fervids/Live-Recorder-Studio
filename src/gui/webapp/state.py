"""Application state: accounts, jobs, settings, stats, events."""
from __future__ import annotations

import json
import base64
import copy
import hashlib
import logging
import math
import os
import queue
import re
import shutil
import stat
import subprocess
import sys
import uuid
from concurrent.futures import ThreadPoolExecutor
import threading
import time
import random
from collections import deque
from dataclasses import asdict
from pathlib import Path
from urllib.parse import quote, urlsplit

from gui.live_info import LiveInfoFetcher
from utils.no_window import kwargs as _no_window_kwargs
from gui.recorder_service import RecordingJob
from utils.notifier import notify_async
from utils.encoder import resolve_encoder, encoder_args
from utils.ffmpeg import is_ffmpeg_available, resolve_ffmpeg, resolve_ffprobe
from utils.request_metrics import bump
from gui.webapp.storage import (
    CURRENT_SCHEMA_VERSION,
    StateStorage,
    default_payload,
)
from gui.webapp.paths import (
    DATA_DIR_ENV,
    ROOT as _ROOT,
    avatar_cache_dir,
    bundled_binary,
    cookies_path,
    legacy_state_db_path,
    legacy_state_path,
    state_db_path,
    user_path,
)

_LOG = logging.getLogger(__name__)
_LOG_EVENT_MESSAGE_LIMIT = 500
_STATS_FLUSH_INTERVAL_S = 60.0


class StateLoadProtectionError(RuntimeError):
    """Refuse a destructive in-memory snapshot after a failed initial load."""


# Accounts with auto-record get an independent, faster detection deadline.
# 60 s is the floor: below that TikTok starts challenging requests and the
# pacer's rate-limit backoff would be fighting the scheduler.
_AUTO_DETECT_INTERVAL_S = 60.0
# A running job that writes no capture bytes for this long (and is not
# converting) is wedged — blocked in a socket read or a paced room check
# long after the live ended. The recorder's own stall handling normally
# finishes first; this is the backstop that stops the UI from showing
# recording/live indefinitely. Scales up with the job's stall timeout.
_STUCK_JOB_PROGRESS_S = 90.0
_MIGRATION_MARKER = "legacy_json_migrated"

# Cached avatar images refresh at most once a day per account, so the
# accounts section can render the last known picture straight away — after a
# restart, before the first check, and offline. TikTok re-signs avatar URLs
# (expiry/signature query params, host aliases) on every response, so neither
# the download gate nor the disk cache may key on the full URL: checks
# compare URL paths, and the disk cache is keyed by username. Keying on the
# raw URL re-downloaded the same picture on every check cycle.
_AVATAR_CACHE_MAX_AGE_S = 86_400
# A failed avatar download is retried no more than once an hour per account:
# the check cadence must not turn into a failing avatar fetch every cycle.
_AVATAR_CACHE_RETRY_S = 3_600
_AVATAR_CACHE_MAX_BYTES = 256 * 1024


def _download_avatar_bytes(url: str, *, proxy: str | None) -> str | None:
    """Best-effort avatar download; returns the image base64-encoded or None.

    These bytes render as ``avatar_cached`` without a remote fetch, so the
    accounts section shows the picture straight away instead of sitting at
    placeholder initials. Any problem - non-image payload, oversized body,
    network error - is a cache miss, never a check failure.
    """
    try:
        import requests
    except Exception:  # pragma: no cover - requests is a hard dependency
        return None
    proxies = {"http": proxy, "https": proxy} if proxy else None
    response = None
    data = b""
    head = ""
    try:
        response = requests.get(
            url,
            timeout=(5, 20),
            proxies=proxies,
            stream=True,
            headers={
                "User-Agent": (
                    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
                    "(KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"
                ),
                "Accept": "image/avif,image/webp,image/*,*/*;q=0.8",
                "Accept-Language": "en-US,en;q=0.9",
                "Referer": "https://www.tiktok.com/",
            },
        )
        if response.status_code != 200:
            return None
        head = str(response.headers.get("content-type") or "")
        chunks = []
        size = 0
        for chunk in response.iter_content(chunk_size=65536):
            size += len(chunk)
            if size > _AVATAR_CACHE_MAX_BYTES:
                return None
            chunks.append(chunk)
        data = b"".join(chunks)
    except Exception as exc:
        _LOG.debug("Avatar download for %s failed: %s", url, exc)
        return None
    finally:
        if response is not None:
            response.close()
    if not data:
        return None
    # Trust a declared image type; otherwise sniff the common magic bytes.
    if not (
        head.lower().startswith("image/")
        or data[:3] == b"\xff\xd8\xff"  # JPEG
        or data[:8] == b"\x89PNG\r\n\x1a\n"  # PNG
        or (data[:4] == b"RIFF" and data[8:12] == b"WEBP")  # WebP
        or data[:6] in (b"GIF87a", b"GIF89a")  # GIF
    ):
        return None
    return base64.b64encode(data).decode("ascii")


def _avatar_identity(url: str) -> str:
    """Stable identity of an avatar URL, ignoring rotating signature params.

    TikTok signs CDN URLs afresh on every API response (expiry/signature in
    the query, sometimes a different CDN host alias), so comparing full URLs
    made every check look like the picture had changed and re-downloaded it.
    The path carries the image object identity; a genuinely new profile
    picture gets a new path.
    """
    text = str(url or "").strip()
    if not text:
        return ""
    try:
        path = urlsplit(text).path
    except Exception:
        path = text
    return path or text


def _avatar_cache_key(username: str, url: str | None = None) -> str:
    # Keyed by username only: the account's picture is adopted from disk at
    # startup/render time, before any check runs and no fresh URL is known.
    # ``url`` is accepted for call-site compatibility and ignored.
    return hashlib.sha256(
        (str(username or "").strip().lower() + "\x00avatar").encode("utf-8")
    ).hexdigest()


def _avatar_cache_path(username: str, url: str | None = None):
    return avatar_cache_dir() / (_avatar_cache_key(username, url) + ".b64")


def _prune_avatar_cache() -> None:
    """Drop expired cached avatars (best-effort; runs on each store)."""
    try:
        cutoff = time.time() - _AVATAR_CACHE_MAX_AGE_S
        for path in avatar_cache_dir().glob("*.b64"):
            try:
                if path.stat().st_mtime < cutoff:
                    path.unlink(missing_ok=True)
            except OSError:
                continue
    except Exception:
        pass


def _load_cached_avatar_entry(username: str) -> tuple[str, float] | None:
    """Return ``(base64, cached_at)`` for an account's disk avatar, if fresh."""
    path = _avatar_cache_path(username)
    try:
        if not path.is_file():
            return None
        stat = path.stat()
        if time.time() - stat.st_mtime > _AVATAR_CACHE_MAX_AGE_S:
            return None
        data = path.read_text(encoding="ascii").strip()
        return (data, stat.st_mtime) if data else None
    except Exception:
        return None


def _load_cached_avatar(username: str, url: str | None = None) -> str | None:
    """Return a previously cached avatar (base64) from disk, if fresh."""
    entry = _load_cached_avatar_entry(username)
    return entry[0] if entry else None


def _store_cached_avatar(username: str, url: str | None, blob: str | None) -> None:
    """Persist a downloaded avatar (base64) to the cache folder."""
    if not username or not blob:
        return
    try:
        _avatar_cache_path(username).write_text(blob, encoding="ascii")
    except Exception as exc:
        _LOG.debug("Could not store avatar cache for %s: %s", username, exc)
        return
    _prune_avatar_cache()

# Politeness helpers are optional during staged rollout: keep the app working
# (and old settings files loadable) even if a helper module is not present.
try:
    from http_utils.pacing import PacingPolicy, RequestPacer
except ImportError:
    PacingPolicy = None
    RequestPacer = None

try:
    from http_utils.fingerprint import KIND_NAV, BrowserProfile
except ImportError:
    KIND_NAV = "web_navigation"
    BrowserProfile = None


# --- pooled live-info API clients -------------------------------------------
# A browser keeps one tab/session alive across checks: same TLS connections,
# same cookie jar (including server-rotated msToken), same device identity.
# Creating a fresh TikTokAPI (new HttpClient, new TLS handshake, reseeded
# cookies) for every check is the opposite of that. Live-info fetchers check
# a client out of this small pool for one fetch and return it afterwards, so
# sequential checks reuse a warm session while concurrent checks still never
# share one client. The pool is keyed by proxy/device/cookies/settings, so a
# cookie or pacer/settings change naturally checks out a different client.
_LIVE_API_MAX_POOLED = 4
_LIVE_API_FREE: dict[tuple, list] = {}
_LIVE_API_INUSE: dict[int, tuple] = {}
_LIVE_API_TEMP: dict[int, tuple] = {}
_LIVE_API_COUNT = 0
_LIVE_API_LOCK = threading.Lock()


def _cookie_fingerprint(cookies) -> tuple:
    if not cookies:
        return ()
    try:
        return tuple(sorted((str(k), str(v)) for k, v in dict(cookies).items()))
    except Exception:
        pass
    try:
        return tuple(sorted((str(c.name), str(c.value)) for c in cookies))
    except Exception:
        return ()


def _close_live_api(api) -> None:
    close = getattr(api, "close", None)
    if callable(close):
        try:
            close()
            return
        except Exception:
            pass
    shutdown = getattr(api, "shutdown", None)
    if callable(shutdown):
        try:
            shutdown()
        except Exception:
            pass


def _live_api_checkout(key, factory):
    """Check out a pooled live-info API client for ``key`` (pair with release)."""
    global _LIVE_API_COUNT
    with _LIVE_API_LOCK:
        free = _LIVE_API_FREE.get(key)
        if free:
            api = free.pop()
            if not free:
                del _LIVE_API_FREE[key]
            _LIVE_API_INUSE[id(api)] = (key, api)
            return api
    # Build outside the lock: client construction may probe a proxy (slow),
    # and only the registration needs to be atomic.
    api = factory()
    with _LIVE_API_LOCK:
        if _LIVE_API_COUNT < _LIVE_API_MAX_POOLED:
            _LIVE_API_COUNT += 1
            _LIVE_API_INUSE[id(api)] = (key, api)
        else:
            _LIVE_API_TEMP[id(api)] = (key, api)
    return api


def _live_api_release(api, discard: bool = False) -> None:
    """Return a checked-out live-info API client to the pool (or close it)."""
    global _LIVE_API_COUNT
    if api is None:
        return
    close_it = False
    with _LIVE_API_LOCK:
        entry = _LIVE_API_INUSE.pop(id(api), None)
        if entry is not None:
            key, pooled = entry
            if pooled is not api:
                return
            if discard:
                _LIVE_API_COUNT = max(0, _LIVE_API_COUNT - 1)
                close_it = True
            else:
                _LIVE_API_FREE.setdefault(key, []).append(api)
        else:
            temp = _LIVE_API_TEMP.pop(id(api), None)
            if temp is None:
                return
            _key, temp_api = temp
            if temp_api is not api:
                return
            close_it = True
    if close_it:
        _close_live_api(api)


def close_live_api_pool() -> None:
    """Close every pooled/temporary live-info API client (app shutdown)."""
    global _LIVE_API_COUNT
    with _LIVE_API_LOCK:
        apis = []
        for pooled in _LIVE_API_FREE.values():
            apis.extend(pooled)
        apis.extend(api for _key, api in _LIVE_API_INUSE.values())
        apis.extend(api for _key, api in _LIVE_API_TEMP.values())
        _LIVE_API_FREE.clear()
        _LIVE_API_INUSE.clear()
        _LIVE_API_TEMP.clear()
        _LIVE_API_COUNT = 0
    for api in apis:
        _close_live_api(api)


class _PacedLiveInfoFetcher(LiveInfoFetcher):
    """Live-info fetcher whose API client shares the app's identity and pacer."""

    def __init__(self, *args, profile=None, pacing=None, default_timeout=None, **kwargs):
        super().__init__(*args, **kwargs)
        self._shared_profile = profile
        self._shared_pacing = pacing
        self._default_timeout = default_timeout

    def _pool_key(self) -> tuple:
        return (
            self.proxy or "",
            str(self.device_id or ""),
            _cookie_fingerprint(self.cookies),
            bool(self.use_tikrec),
            id(self._shared_profile),
            id(self._shared_pacing),
            self._default_timeout,
        )

    def _create_api(self):
        from core.tiktok_api import TikTokAPI

        kwargs = dict(
            proxy=self.proxy or None,
            cookies=self.cookies or None,
            device_id=self.device_id,
            use_tikrec=self.use_tikrec,
        )
        extras = {}
        if self._shared_profile is not None:
            extras["profile"] = self._shared_profile
        if self._shared_pacing is not None:
            extras["pacing"] = self._shared_pacing
        if self._default_timeout is not None:
            extras["default_timeout"] = self._default_timeout
        try:
            api = TikTokAPI(**kwargs, **extras)
        except TypeError:
            api = TikTokAPI(**kwargs)
        # Warm the fresh session like a browser landing on TikTok: one
        # navigation first (seeds scoped cookies/msToken coherently), then the
        # XHRs that follow look like they belong to that visit. Pooled reuse
        # means this costs one paced request per session, not per check.
        warm = getattr(api, "_get_browser", None)
        if callable(warm):
            try:
                # retry=False: a challenged landing page must never stall the
                # real check behind a backoff sleep; best-effort only.
                response = warm(f"{api.BASE_URL}/foryou", KIND_NAV, retry=False)
                close = getattr(response, "close", None)
                if callable(close):
                    close()
            except Exception:
                pass
        return api

    def _api(self):
        return _live_api_checkout(self._pool_key(), self._create_api)

    def _release_api(self, api) -> None:
        _live_api_release(api)


ROOT = _ROOT
# Live state and cookies live in the per-user app-data directory so installed
# builds never write into their site-packages tree.  The old source-checkout
# DB/JSON are read once as migration sources and are never written again.
STATE_DB_PATH = state_db_path()
LEGACY_DB_PATH = legacy_state_db_path()
STATE_PATH = legacy_state_path()
COOKIES_PATH = cookies_path()

DEFAULT_SETTINGS = {
    "output_dir": str(Path.home() / "Videos" / "TikTokRecorder"),
    "poll_interval": 90,
    "auto_record": False,
    "notify_all_live": False,
    "max_concurrent": 9,
    "bitrate": "",
    # Frozen builds bundle ffmpeg.exe in _internal; point fresh installs at it.
    "ffmpeg_path": str(bundled_binary("ffmpeg.exe") or "ffmpeg"),
    "telegram": False,
    "preview_quality": "best",
    "strip_limit": 9,
    # Multiview decoder budget: how many tiles may autoplay at once. Past
    # ~4-5 concurrent decoders some GPUs/drivers take the whole window down,
    # so the cap defaults low; extra feeds render click-to-play instead.
    "grid_max_tiles": 4,
    "min_free_gb": 5,
    "retention_days": 0,
    "max_recording_seconds": 0,
    "theme": "dark",
    # Window material behind the flat theme: "flat" (default), the optional
    # iOS 26-style "liquid_glass", or the Windows 11-style "mica". Only one
    # material stylesheet is attached at a time, selected in the UI; the
    # flat theme stays the default. ``liquid_glass`` is kept as a synced
    # legacy mirror (true exactly when the material is liquid glass) so
    # settings/backups written before window_material existed still work.
    "window_material": "flat",
    "liquid_glass": False,
    "use_tikrec": True,
    "check_concurrency": 3,
    "proxy": "",
    "webhook_url": "",
    # Discord Rich Presence ("now playing" status). Opt-in and off by
    # default: the status is visible to the user's Discord friends.
    # Blank client id uses the project's built-in Discord app
    # (discord_rpc.SHARED_CLIENT_ID) so users need no developer app of
    # their own; a pasted id overrides it (public identifier, not a
    # secret). Discord rejects unregistered ids at handshake.
    "discord_presence": False,
    "discord_client_id": "",
    "notify_on_live": True,
    "notify_on_start": False,
    "notify_on_finish": True,
    "notify_on_error": True,
    "notify_sound": True,
    "encoder": "auto",
    "rate_saver": True,
    "cookie_gate_ack": False,
    "offline_backoff_max": 900,
    # Humanised pacing / browser identity. Conservative defaults only slow
    # requests down; they never bypass a server-side limit or challenge.
    "fingerprint_profile": "chrome136",
    "locale": "en-US",
    "http2_enabled": True,
    "tls_version": "auto",
    "request_timeout_s": 15,
    "min_request_gap_ms": 500,
    "gap_jitter_ms": 700,
    "jitter_profile": "lognormal",
    "jitter_cv": 0.35,
    "jitter_min_s": 3,
    "jitter_max_s": 25,
    "phase_spread": True,
    "scheduler_tick_s": 10,
    "respect_retry_after": True,
    "adaptive_enabled": True,
    "max_detect_delay_s": 120,
    "human_window_enabled": False,
    # Software updates (check on launch; install only in frozen Windows builds).
    "update_check_enabled": True,
    "update_last_check": "",
    # Anonymous telemetry (see gui/webapp/telemetry.py for the exact field
    # allowlist). On by default, clearly disclosed in Settings/README, and
    # off with one checkbox or TLR_TELEMETRY=0. The endpoint is empty =
    # use the built-in collector; operators can point it at their /admin
    # deployment.
    "telemetry_enabled": True,
    "telemetry_endpoint": "",
}


# The one window material in use at a time (Settings → Window material).
WINDOW_MATERIALS = ("flat", "liquid_glass", "mica")


def normalise_window_material(settings: dict) -> dict:
    """Canonicalise the window-material keys of a settings dict in place.

    A valid ``window_material`` wins. Anything else (missing key in a
    pre-material backup, or a bogus value from a hand-edited file) falls
    back to the legacy ``liquid_glass`` flag, then to ``"flat"``. The
    ``liquid_glass`` mirror is then re-synced so both keys always agree.
    """
    material = settings.get("window_material")
    if material not in WINDOW_MATERIALS:
        material = "liquid_glass" if settings.get("liquid_glass") else "flat"
    settings["window_material"] = material
    settings["liquid_glass"] = material == "liquid_glass"
    return settings


_USERNAME_RE = re.compile(r"^[A-Za-z0-9._-]{1,64}$")


def sanitize_username(value) -> str:
    """Return a safe creator username, or ``""`` when it cannot be trusted.

    Shared by state insertion, the recorder output path and HTTP handlers so a
    crafted username cannot escape the output directory.
    """
    if not isinstance(value, str):
        return ""
    name = value.strip().lstrip("@").strip()
    if name.strip("._-") == "":  # reject ".", "..", "---", etc.
        return ""
    return name if _USERNAME_RE.fullmatch(name) else ""


def _atomic_write_json(path: Path, data) -> None:
    """Write JSON via a temp file + atomic replace (never truncate in place)."""
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(f"{path.name}.tmp-{uuid.uuid4().hex[:8]}")
    try:
        tmp.write_text(
            json.dumps(data, indent=2, ensure_ascii=False), encoding="utf-8"
        )
        os.replace(tmp, path)
    finally:
        try:
            tmp.unlink(missing_ok=True)
        except OSError:
            pass


SCRUB_PROXY_SUFFIX = ".scrub-v2.mp4"
# The pre-v2 360p proxies are superseded: never served again, and pruned (or
# removed with their recording) so they cannot be mistaken for current ones.
LEGACY_SCRUB_PROXY_SUFFIX = ".scrub.mp4"


# A recording whose unlink is blocked by a Windows file lock gets this
# sibling marker (``<name>.mp4.deleting``).  Its presence hides the recording
# from listings and from every serving endpoint, and lets a background reaper
# (plus a sweep on the next launch) finish the delete once the locking
# program lets go — instead of failing the user's delete with an error.
PENDING_DELETE_MARKER_SUFFIX = ".deleting"


def pending_delete_marker(path: Path) -> Path:
    """Return the marker path that records a queued (deferred) delete."""
    path = Path(path)
    return path.with_name(path.name + PENDING_DELETE_MARKER_SUFFIX)


def is_pending_delete_path(path: Path) -> bool:
    """True when a deferred-delete marker exists beside ``path``."""
    try:
        return os.path.lexists(pending_delete_marker(path))
    except (OSError, ValueError):
        return False


def recording_sidecar_paths(path: Path, sidecar: dict | None = None) -> list[Path]:
    """Files removed together with a deleted recording.

    Callers that already validated ownership may omit ``sidecar`` (legacy
    behaviour).  When a sidecar dict is supplied, ``.json``/``.jpg`` files are
    included only if it actually describes this video, so unrelated files
    that happen to share the stem are preserved.  The scrub proxies are
    derived caches with a reserved name, so they always go with their
    recording even when the metadata file is missing or stale.
    """
    path = Path(path)
    validated = sidecar is None or (
        isinstance(sidecar, dict)
        and str(sidecar.get("file") or "") == path.name
    )
    paths: list[Path] = []
    if validated:
        paths.extend(path.with_suffix(suffix) for suffix in (".json", ".jpg"))
    paths.extend(
        path.with_suffix(suffix)
        for suffix in (SCRUB_PROXY_SUFFIX, LEGACY_SCRUB_PROXY_SUFFIX, ".scrub.tmp.mp4")
    )
    return paths


def _clear_readonly(path: Path) -> None:
    """Drop the Windows read-only attribute so unlink() is allowed to work."""
    try:
        mode = Path(path).stat().st_mode
    except OSError:
        return
    if mode & stat.S_IWRITE:
        return
    try:
        os.chmod(path, mode | stat.S_IWRITE)
    except OSError:
        pass


def unlink_with_retry(path: Path, timeout: float = 3.0) -> None:
    """Unlink ``path``, riding out transient Windows sharing violations.

    A file still draining through a range stream (or briefly scanned by
    antivirus/indexing) fails unlink() with WinError 32/5 until the holder
    lets go — which is usually milliseconds.  Retry with backoff until the
    deadline instead of failing on the first transient lock.  A missing
    file counts as success; anything still locked at the deadline raises.
    """
    path = Path(path)
    try:
        budget = max(0.0, float(timeout or 0.0))
    except (TypeError, ValueError):
        budget = 0.0
    deadline = time.monotonic() + budget
    delay = 0.05
    while True:
        _clear_readonly(path)
        try:
            path.unlink()
            return
        except FileNotFoundError:
            return
        except OSError:
            if time.monotonic() >= deadline:
                raise
            time.sleep(delay)
            delay = min(delay * 1.6, 0.3)


def open_read_share_delete(path: Path):
    """Open ``path`` for reading in a way that never blocks its deletion.

    On Windows, Python's plain ``open()`` does not share delete access, so a
    recording held open by this very process (a streaming playback thread
    blocked on a paused client, say) cannot be unlinked — WinError 32 — even
    though we own both ends.  Opening with ``FILE_SHARE_DELETE`` lets the
    unlink succeed while the stream finishes; Windows then serves the rest
    of the stream from the delete-pending file and frees the space on close.
    Every other opener (ffmpeg, external players) keeps the plain semantics,
    which the deferred-delete queue in :class:`AppState` covers.
    """
    path = Path(path)
    if sys.platform.startswith("win"):
        try:
            import ctypes
            import msvcrt

            kernel32 = ctypes.windll.kernel32
            kernel32.CreateFileW.restype = ctypes.c_void_p
            kernel32.CreateFileW.argtypes = [
                ctypes.c_wchar_p, ctypes.c_uint32, ctypes.c_uint32,
                ctypes.c_void_p, ctypes.c_uint32, ctypes.c_uint32,
                ctypes.c_void_p,
            ]
            # GENERIC_READ + share read/write/delete + OPEN_EXISTING +
            # FILE_FLAG_SEQUENTIAL_SCAN (large streaming reads ahead).
            handle = kernel32.CreateFileW(
                str(path), 0x80000000, 0x0001 | 0x0002 | 0x0004, None, 3,
                0x08000000, None,
            )
            if not handle or ctypes.c_void_p(handle).value == ctypes.c_void_p(-1).value:
                raise OSError(ctypes.get_last_error(), "CreateFileW failed", str(path))
            try:
                fd = msvcrt.open_osfhandle(handle, os.O_BINARY)
            except Exception:
                kernel32.CloseHandle(ctypes.c_void_p(handle))
                raise
            return os.fdopen(fd, "rb")
        except Exception:
            pass  # portable fallback below reports any real error (e.g. ENOENT)
    return path.open("rb")


def unlink_recording_sidecars(path: Path, sidecar: dict | None = None) -> None:
    """Remove metadata/thumbnail/scrub-proxy files belonging to a deleted video."""
    for target in recording_sidecar_paths(path, sidecar):
        try:
            unlink_with_retry(target, timeout=0.4)
        except OSError:
            pass


def scrub_proxy_path(path: Path) -> Path:
    """Return the cached all-intra scrub proxy beside a recording."""
    return path.with_name(path.stem + SCRUB_PROXY_SUFFIX)


def scrub_proxy_source(proxy: Path) -> Path | None:
    """Return the recording a scrub proxy belongs to, if the name fits."""
    if not proxy.name.endswith(SCRUB_PROXY_SUFFIX):
        return None
    return proxy.with_name(proxy.name[: -len(SCRUB_PROXY_SUFFIX)] + ".mp4")


def scrub_proxy_ready(recording: Path, proxy: Path | None = None) -> bool:
    """True when a non-empty scrub proxy is at least as new as the recording."""
    proxy = proxy or scrub_proxy_path(recording)
    try:
        proxy_stat = proxy.stat()
        recording_stat = recording.stat()
    except OSError:
        return False
    return proxy_stat.st_size > 1024 and proxy_stat.st_mtime >= recording_stat.st_mtime


# Near-native all-intra scrub proxy. Every frame is a keyframe so a seek never
# decodes a GOP, which is what makes frame-by-frame scrubbing responsive; the
# old 360px/CRF33 proxy was fast but far too soft to read when zoomed in. Cap
# the long edge at 1280 and the short edge at 720 (native for typical 720p and
# 1080p portrait/landscape recordings), encode CRF 24 veryfast, and bound the
# disposable cache: clearer previews are several times larger, so the oldest
# are pruned first and a multi-hour recording can never fill the disk.
SCRUB_PROXY_PORTRAIT_WIDTH = 720
SCRUB_PROXY_LANDSCAPE_WIDTH = 1280
SCRUB_PROXY_CRF = 24
SCRUB_PROXY_PRESET = "veryfast"
SCRUB_PROXY_CACHE_MAX_BYTES = 2 * 1024 * 1024 * 1024
SCRUB_PROXY_TIMEOUT_S = 4 * 60 * 60


# Only these keys take part in the cached pacer/profile identity, so ordinary
# settings (output dir, theme, …) never rebuild a shared pacing object.
_PACING_KEYS = (
    "min_request_gap_ms", "gap_jitter_ms", "jitter_profile", "jitter_cv",
    "jitter_min_s", "jitter_max_s", "respect_retry_after", "adaptive_enabled",
    "max_detect_delay_s", "human_window_enabled", "phase_spread",
    "scheduler_tick_s",
)
_FINGERPRINT_KEYS = ("fingerprint_profile", "locale", "http2_enabled", "tls_version")

# A quick-add resolves the live status inline, so it must never hang the HTTP
# worker forever. Network calls already carry timeouts; these are the defensive
# wall-clock bounds around the synchronous check and any in-flight poll.
_QUICK_ADD_CHECK_TIMEOUT_S = 60.0
_QUICK_ADD_CHECK_WAIT_S = 30.0
_QUICK_ADD_ERROR = "Could not resolve live status right now. Please try again."

_PACER_CACHE: dict = {}
_PROFILE_CACHE: dict = {}
_PACING_LOCK = threading.Lock()


def _number(value, default):
    """Coerce a setting to float, tolerating None/blank/garbage values."""
    try:
        if value is None or value == "":
            return float(default)
        return float(value)
    except (TypeError, ValueError):
        return float(default)


def _integer(value, default):
    try:
        if value is None or value == "":
            return int(default)
        return int(value)
    except (TypeError, ValueError, OverflowError):
        return int(default)


def _finite_number(value, default=0.0) -> float:
    try:
        number = float(value or 0)
    except (TypeError, ValueError, OverflowError):
        return float(default)
    return number if math.isfinite(number) else float(default)


def _safe_session_samples(value) -> list:
    """Return only renderable `[timestamp, viewers]` sample pairs."""
    if not isinstance(value, list):
        return []
    samples = []
    for item in value[-720:]:
        if not isinstance(item, (list, tuple)) or len(item) < 2:
            continue
        timestamp = _finite_number(item[0], -1)
        viewers = _finite_number(item[1], -1)
        if timestamp < 0 or viewers < 0:
            continue
        samples.append([int(timestamp), int(viewers)])
    return samples


def _safe_nonnegative_int(value) -> int:
    return max(0, int(_finite_number(value, 0)))


def _safe_nonnegative_float(value) -> float:
    return max(0.0, _finite_number(value, 0.0))


def _settings_signature(settings: dict, keys) -> tuple:
    return tuple((key, str(settings.get(key))) for key in keys)


def _build_pacer(settings: dict):
    if RequestPacer is None:
        return None
    kwargs = dict(
        enabled=True,
        min_gap_ms=max(0, _integer(settings.get("min_request_gap_ms"), 500)),
        gap_jitter_ms=max(0, _integer(settings.get("gap_jitter_ms"), 700)),
        jitter_profile=str(settings.get("jitter_profile") or "lognormal"),
        jitter_cv=max(0.0, _number(settings.get("jitter_cv"), 0.35)),
        jitter_min_s=max(0.0, _number(settings.get("jitter_min_s"), 3.0)),
        jitter_max_s=max(0.0, _number(settings.get("jitter_max_s"), 25.0)),
        respect_retry_after=bool(settings.get("respect_retry_after", True)),
        adaptive_enabled=bool(settings.get("adaptive_enabled", True)),
        max_detect_delay_s=max(65.0, _number(settings.get("max_detect_delay_s"), 120.0)),
        human_window_enabled=bool(settings.get("human_window_enabled", False)),
    )
    try:
        return RequestPacer(PacingPolicy(**kwargs))
    except TypeError:
        # An older/newer helper signature must not break the app.
        try:
            return RequestPacer()
        except Exception:
            return None
    except Exception:
        return None


def _build_profile(settings: dict):
    if BrowserProfile is None:
        return None
    name = str(settings.get("fingerprint_profile") or "chrome136")
    version = name[6:] if name.lower().startswith("chrome") else name
    version = version or "136"
    kwargs = dict(
        version=version,
        locale=str(settings.get("locale") or "en-US"),
        impersonate=f"chrome{version}",
        http2_enabled=bool(settings.get("http2_enabled", True)),
        tls_version=str(settings.get("tls_version") or "auto"),
        device_id=None,
    )
    try:
        return BrowserProfile(**kwargs)
    except TypeError:
        try:
            return BrowserProfile()
        except Exception:
            return None
    except Exception:
        return None


def _cached(cache: dict, key: tuple, factory):
    with _PACING_LOCK:
        value = cache.get(key)
        if value is None:
            value = factory()
            cache[key] = value
            if len(cache) > 8:
                cache.clear()
                cache[key] = value
        return value


_COOKIE_CACHE: tuple | None = None
_COOKIE_CACHE_DATA: list = []
# Signature and data must always be swapped together, or one thread can pair
# a fresh signature with data read before the last cookie edit.
_COOKIE_CACHE_LOCK = threading.Lock()


def invalidate_cookie_cache():
    global _COOKIE_CACHE, _COOKIE_CACHE_DATA
    with _COOKIE_CACHE_LOCK:
        _COOKIE_CACHE = None
        _COOKIE_CACHE_DATA = []


def _cookie_source_files() -> list[Path]:
    """Base file first, then ``cookies-*.json`` profiles in creation order.

    Ordering the extra files by (mtime, name) appends a newly added
    profile last, so its filename slug can never renumber accounts that
    point at earlier profiles.  Residual: on a copied profiles directory
    the order reflects whatever mtimes the copy preserved.
    """
    try:
        extras = [
            p for p in COOKIES_PATH.parent.glob("cookies-*.json") if p.is_file()
        ]
    except OSError:
        extras = []

    def _order(path: Path):
        try:
            return (path.stat().st_mtime_ns, path.name)
        except OSError:
            return (0, path.name)

    extras.sort(key=_order)
    return [COOKIES_PATH, *extras]


def _profile_list_position(index: int) -> int | None:
    """Position of profile *index* inside its source file's JSON list.

    ``None`` when the source holds a single profile (not a list) or the
    index does not resolve.  Mirrors ``read_cookie_profiles`` expansion so
    the position counts only entries that became profiles.
    """
    try:
        index = int(index)
    except (TypeError, ValueError):
        return None
    seen = 0
    for _path, value in _read_cookie_sources():
        if isinstance(value, dict) and isinstance(value.get("cookies"), dict):
            entries = [value]
        elif isinstance(value, list):
            entries = value
        else:
            entries = [{"cookies": value}]
        for pos, entry in enumerate(entries):
            if not isinstance(entry, dict):
                continue
            cookies = entry.get("cookies", entry)
            if not isinstance(cookies, dict) or not cookies:
                continue
            if seen == index:
                return pos if isinstance(value, list) else None
            seen += 1
    return None


def _read_cookie_sources() -> list[tuple[Path, dict]]:
    """Read cookie files, caching by mtime/size so checks don't hit the disk."""
    global _COOKIE_CACHE, _COOKIE_CACHE_DATA
    with _COOKIE_CACHE_LOCK:
        files = _cookie_source_files()
        signature = []
        for path in files:
            try:
                st = path.stat()
                signature.append((str(path), st.st_mtime_ns, st.st_size))
            except OSError:
                signature.append((str(path), None, None))
        current = tuple(signature)
        if current == _COOKIE_CACHE:
            return _COOKIE_CACHE_DATA
        sources: list[tuple[Path, dict]] = []
        for path in files:
            try:
                data = json.loads(path.read_text(encoding="utf-8"))
            except Exception:
                data = {}
            sources.append((path, data))
        _COOKIE_CACHE = current
        _COOKIE_CACHE_DATA = sources
        return sources


def read_cookie_profiles() -> list[dict]:
    profiles = []
    sources = _read_cookie_sources()
    for index, (source_path, value) in enumerate(sources):
        if isinstance(value, dict) and isinstance(value.get("cookies"), dict):
            entries = [value]
        elif isinstance(value, list):
            entries = value
        else:
            entries = [{"name": f"cookie-{index + 1}", "cookies": value}]
        for entry in entries:
            if not isinstance(entry, dict):
                continue
            cookies = entry.get("cookies", entry)
            if not isinstance(cookies, dict) or not cookies:
                continue
            fingerprint = cookies.get("sessionid") or json.dumps(cookies, sort_keys=True)
            device_id = str(
                int(hashlib.sha256(str(fingerprint).encode()).hexdigest()[:16], 16)
            )
            profiles.append(
                {
                    "name": str(entry.get("name") or f"cookie-{len(profiles) + 1}"),
                    "cookies": cookies,
                    "device_id": str(entry.get("device_id") or device_id),
                    "index": len(profiles),
                    "source": str(source_path),
                }
            )
    return profiles


def read_cookies() -> dict:
    profiles = read_cookie_profiles()
    return profiles[0]["cookies"] if profiles else {}


def _cookie_profile(index: int | None) -> dict:
    profiles = read_cookie_profiles()
    if not profiles:
        return {"cookies": {}, "device_id": None, "name": "guest"}
    return profiles[(index or 0) % len(profiles)]


def cookie_profiles_public() -> list[dict]:
    """Profile summaries without exposing cookie values."""
    app = globals().get("STATE")
    accounts = app.accounts if app is not None else {}
    out = []
    for profile in read_cookie_profiles():
        index = profile["index"]
        out.append(
            {
                "index": index,
                "name": profile["name"],
                "source": Path(profile["source"]).name,
                "has_session": bool(
                    profile["cookies"].get("sessionid")
                    or profile["cookies"].get("sessionid_ss")
                ),
                # Count only: cookie *names* stay secret (SEC-1), but the UI
                # reports how many cookies a profile holds.
                "key_count": len(profile["cookies"]),
                "accounts": [
                    a["username"]
                    for a in accounts.values()
                    if a.get("cookie_profile") == index
                ],
            }
        )
    return out


# One lock for the full read -> modify -> write -> invalidate sequence.  A
# plain index is an unstable identifier, so every operation re-verifies the
# resolved source path before touching a file.
_COOKIE_PROFILE_LOCK = threading.RLock()


def _cookie_profile_path(name: str) -> Path:
    slug = re.sub(r"[^A-Za-z0-9_-]+", "-", (name or "account").strip()).strip("-")[
        :48
    ] or "account"
    # A random suffix is unique even for several adds in the same second.
    return COOKIES_PATH.parent / f"cookies-{slug}-{uuid.uuid4().hex[:16]}.json"


def _resolve_profile_source(index) -> tuple[int, Path, dict] | None:
    """Resolve an index to (index, source path, profile) under the CRUD lock."""
    try:
        index = int(index)
    except (TypeError, ValueError):
        return None
    profiles = read_cookie_profiles()
    if not 0 <= index < len(profiles):
        return None
    profile = profiles[index]
    return index, Path(profile["source"]), profile


def _profile_still_at(
    index: int, source: Path, raw_pos: int | None = None
) -> bool:
    """Guard against an index shifting to a different file mid-operation.

    For a list source file, ``raw_pos`` also pins the entry within the
    list, since several profiles can share one source path.
    """
    profiles = read_cookie_profiles()
    if not (
        0 <= index < len(profiles)
        and Path(profiles[index]["source"]).resolve() == source.resolve()
    ):
        return False
    return raw_pos is None or _profile_list_position(index) == raw_pos


def add_cookie_profile(name: str, cookies: dict) -> list[dict] | None:
    if not isinstance(cookies, dict) or not cookies:
        return None
    with _COOKIE_PROFILE_LOCK:
        path = _cookie_profile_path(name)
        _atomic_write_json(
            path, {"name": str(name or path.stem)[:80], "cookies": cookies}
        )
        # New profiles must sort last (mtime order), even when another
        # file has an equal or future mtime: bump ours past the newest.
        try:
            newest = 0
            for other in _cookie_source_files():
                if other.resolve() == path.resolve():
                    continue
                try:
                    newest = max(newest, other.stat().st_mtime_ns)
                except OSError:
                    continue
            current = path.stat()
            if newest and current.st_mtime_ns <= newest:
                os.utime(path, ns=(current.st_atime_ns, newest + 1))
        except OSError:
            pass
        invalidate_cookie_cache()
        return cookie_profiles_public()


def update_cookie_profile(index: int, data: dict) -> list[dict] | None:
    with _COOKIE_PROFILE_LOCK:
        resolved = _resolve_profile_source(index)
        if resolved is None:
            return None
        index, path, profile = resolved
        list_pos = _profile_list_position(index)
        try:
            raw = json.loads(path.read_text(encoding="utf-8"))
        except Exception:
            raw = {}
        if isinstance(raw, list):
            # One list file holds several profiles: replace only the
            # targeted entry and write the full list back.
            if list_pos is None or not 0 <= list_pos < len(raw):
                return None
            entry = raw[list_pos]
            if not isinstance(entry, dict) or "cookies" not in entry:
                entry = {
                    "name": profile["name"],
                    "cookies": entry if isinstance(entry, dict) else profile["cookies"],
                }
            else:
                entry = dict(entry)
            if "name" in data:
                entry["name"] = str(data["name"])[:80]
            if "device_id" in data:
                entry["device_id"] = str(data["device_id"])[:80]
            if "cookies" in data:
                if not isinstance(data["cookies"], dict) or not data["cookies"]:
                    raise ValueError("cookies must be a non-empty object")
                entry["cookies"] = data["cookies"]
            raw[list_pos] = entry
            if not _profile_still_at(index, path, list_pos):
                return None  # another edit shifted the entry; do not touch a wrong one
            _atomic_write_json(path, raw)
            invalidate_cookie_cache()
            return cookie_profiles_public()
        if not isinstance(raw, dict):
            raw = {}
        if "cookies" not in raw:
            raw = {"name": profile["name"], "cookies": raw}
        if "name" in data:
            raw["name"] = str(data["name"])[:80]
        if "device_id" in data:
            raw["device_id"] = str(data["device_id"])[:80]
        if "cookies" in data:
            if not isinstance(data["cookies"], dict) or not data["cookies"]:
                raise ValueError("cookies must be a non-empty object")
            raw["cookies"] = data["cookies"]
        if not _profile_still_at(index, path):
            return None  # another edit shifted the index; do not touch a wrong file
        _atomic_write_json(path, raw)
        invalidate_cookie_cache()
        return cookie_profiles_public()


def delete_cookie_profile(index: int) -> list[dict] | None:
    with _COOKIE_PROFILE_LOCK:
        resolved = _resolve_profile_source(index)
        if resolved is None:
            return None
        index, path, _profile = resolved
        list_pos = _profile_list_position(index)
        try:
            raw = json.loads(path.read_text(encoding="utf-8"))
        except Exception:
            raw = {}
        is_list = isinstance(raw, list)
        if is_list and (list_pos is None or not 0 <= list_pos < len(raw)):
            return None
        if not _profile_still_at(index, path, list_pos if is_list else None):
            return None
        if is_list:
            # Remove only the targeted entry; siblings in the same list
            # file keep their profiles (and indices after it shift by 1).
            remaining = raw[:list_pos] + raw[list_pos + 1:]
            if remaining:
                _atomic_write_json(path, remaining)
            else:
                _atomic_write_json(path, {"name": "cookie-1", "cookies": {}})
        elif path.resolve() == COOKIES_PATH.resolve():
            # Keep the base file but clear its secrets instead of deleting it.
            _atomic_write_json(
                path, {"name": "cookie-1", "cookies": {}}
            )
        else:
            path.unlink(missing_ok=True)
        invalidate_cookie_cache()
        app = globals().get("STATE")
        if app is not None:
            # Exactly one profile was removed: accounts pointing at it go
            # to profile 0 (existing policy), later ones shift down by 1.
            with app.lock:
                for acc in app.accounts.values():
                    current = acc.get("cookie_profile")
                    if current == index:
                        acc["cookie_profile"] = 0
                    elif isinstance(current, int) and current > index:
                        acc["cookie_profile"] = current - 1
            app.save()
        return cookie_profiles_public()


def cookie_profile_secrets(index) -> dict | None:
    """Full cookie values for a caller that has already passed its guard.

    Never log this payload: it contains live session cookies.
    """
    with _COOKIE_PROFILE_LOCK:
        resolved = _resolve_profile_source(index)
        if resolved is None:
            return None
        index, _path, profile = resolved
        return {
            "index": index,
            "name": profile["name"],
            "device_id": profile["device_id"],
            "cookies": dict(profile["cookies"]),
        }


class AppState:
    def __init__(self):
        self.lock = threading.RLock()
        self.storage = StateStorage(STATE_DB_PATH)
        self.subscribers: set[queue.Queue] = set()
        self.logs = deque(maxlen=600)
        self.accounts: dict[str, dict] = {}
        self.order: list[str] = []
        self.jobs: dict[str, RecordingJob] = {}
        self.settings: dict = dict(DEFAULT_SETTINGS)
        self.stats: dict[str, dict] = {}
        self.sessions_log: list[dict] = []
        self._checking: set[str] = set()
        self._check_all_running = False
        self._last_manual_check_all = 0.0
        self._next_check: dict[str, float] = {}
        self._check_backoff: dict[str, int] = {}
        self._manual_stop: set[str] = set()
        self._starting_recordings: set[str] = set()
        self._last_job_end: dict[str, float] = {}
        # key -> (id(job), bytes_written, last_progress_ts) for the
        # stuck-job watchdog; refreshed by _on_job_stats as bytes arrive.
        self._job_progress: dict[str, tuple[int, int, float]] = {}
        self._cycle_count = 0
        self._watcher: threading.Thread | None = None
        self._stop_watcher = threading.Event()
        # Created lazily by start(); importing state must never spawn network
        # work or write a telemetry install id.
        self._telemetry_client = None
        # Discord Rich Presence client, likewise created lazily on first
        # use (and only when the opt-in setting is on). _boot_at anchors
        # the idle elapsed timer; _preview_activity tracks the last
        # previewed creator for the "Watching @…" status (90 s TTL in
        # _discord_activity).
        self._discord_client = None
        self._boot_at = time.time()
        self._preview_activity = None
        self._telemetry_session = {"completed": 0, "failed": 0, "errors": 0}
        self._last_persist_error = 0.0
        # Set during _load() when the database fell back to the clean-shutdown
        # snapshot; surfaced in the bootstrap payload and the Activity log.
        self._recovered_from_backup = False
        self._last_load_error = None
        self._load_failed = False
        # Deferred deletes for recordings Windows will not unlink yet (held
        # open by another program).  Keyed by resolved path; see
        # delete_recording_file() / retry_pending_deletes_once().
        self._pending_deletes: dict[str, dict] = {}
        self._pending_delete_lock = threading.Lock()
        self._pending_delete_wake = threading.Event()
        self._pending_delete_thread: threading.Thread | None = None
        # Callable(Path) set by the HTTP layer so a delete can first release
        # this process's own in-flight streams for the file.
        self.before_unlink_hook = None
        # No watcher thread here: importing state/server must not spawn work.
        # The launcher (or an explicit test) calls start() once the app runs.
        self._load()

    # ------------------------------------------------------- pacing / identity
    def _pacer(self):
        """One process-wide pacer, rebuilt only when pacing settings change."""
        return _cached(
            _PACER_CACHE, _settings_signature(self.settings, _PACING_KEYS),
            lambda: _build_pacer(self.settings),
        )

    def _profile(self):
        """One process-wide browser profile for every outbound client."""
        return _cached(
            _PROFILE_CACHE, _settings_signature(self.settings, _FINGERPRINT_KEYS),
            lambda: _build_profile(self.settings),
        )

    def _api_extras(self) -> dict:
        """Optional kwargs for newer TikTokAPI/LiveInfoFetcher signatures."""
        extras = {}
        profile = self._profile()
        if profile is not None:
            extras["profile"] = profile
        pacer = self._pacer()
        if pacer is not None:
            extras["pacing"] = pacer
        # The documented request-timeout setting must actually reach the API
        # client; tiktok_api floors only the streaming timeout, so a short API
        # timeout cannot truncate a slow live download.
        try:
            extras["default_timeout"] = float(
                self.settings.get("request_timeout_s", 15) or 15
            )
        except (TypeError, ValueError):
            pass
        return extras

    def _live_fetcher(self, **kwargs):
        return _PacedLiveInfoFetcher(**kwargs, **self._api_extras())

    def _poll_interval(self) -> int:
        try:
            return max(65, int(self.settings.get("poll_interval", 90) or 90))
        except (TypeError, ValueError):
            return 65

    def _max_detect_delay(self) -> float:
        return max(65.0, _number(self.settings.get("max_detect_delay_s"), 120.0))

    def _phase_offset(self, name: str) -> float:
        """Stable [0,1) offset so accounts don't poll on wall-clock boundaries."""
        pacer = self._pacer()
        if pacer is not None:
            try:
                return float(pacer.phase_offset(name)) % 1.0
            except Exception:
                pass
        digest = hashlib.sha256(str(name).encode("utf-8", "replace")).digest()
        return int.from_bytes(digest[:8], "big") / float(1 << 64)

    def _ensure_initial_phases(self):
        """Give newly seen accounts a random phase within one poll interval."""
        if not self.settings.get("phase_spread", True):
            return
        with self.lock:
            interval = self._poll_interval()
            now = time.time()
            for name in self.order:
                if name in self.accounts and self._next_check.get(name, 0) <= 0:
                    acc = self.accounts[name]
                    span = min(interval, _AUTO_DETECT_INTERVAL_S) if acc.get("auto_record") else interval
                    self._next_check[name] = now + self._phase_offset(name) * span

    def _paced_delay(self, delay, acc: dict) -> float:
        """Apply pacer jitter while preserving the floor and offline multipliers.

        ``next_delay`` clamps to its (short) jitter window, so when the caller's
        base is longer we use the pacer result as an *additional* jitter rather
        than letting it shorten an offline backoff. Live/auto-record accounts
        are always capped at the 60 s auto-detection interval (or the lower
        ``max_detect_delay_s`` when configured).
        """
        base = max(65.0, _number(delay, 65.0))
        auto = bool(acc.get("auto_record"))
        kind = "live" if auto else "api"
        pacer = self._pacer()
        if pacer is not None:
            try:
                paced = float(pacer.next_delay(base, kind))
            except Exception:
                paced = base + random.uniform(0, 10)
            floor = max(0.0, _number(self.settings.get("jitter_min_s"), 3.0))
            delay = paced if paced >= base else base + max(0.0, paced - floor)
        else:
            delay = base + random.uniform(0, 10)
        delay = max(65.0, delay)
        if auto:
            # Auto-record accounts still poll on a jittered cadence inside
            # [60s floor, max_detect_delay cap]: forcing exactly 60.0s made
            # every auto account check on a metronome. The cap keeps go-live
            # detection bounded; the jitter makes the cadence human.
            cap = max(_AUTO_DETECT_INTERVAL_S, self._max_detect_delay())
            delay = min(max(delay, _AUTO_DETECT_INTERVAL_S), cap)
        return delay

    # ------------------------------------------------------------- persistence
    @staticmethod
    def _migrate(raw: dict) -> dict:
        """Normalise the schema version of a loaded payload.

        Version 1 is the baseline. Future schema changes should be applied
        here, in ascending order, before the data is handed to _load().
        """
        if not isinstance(raw, dict):
            return default_payload()
        raw["schema_version"] = _integer(raw.get("schema_version"), 1)
        return raw

    @staticmethod
    def _has_state(raw) -> bool:
        return isinstance(raw, dict) and any(
            raw.get(key)
            for key in ("accounts", "order", "stats", "sessions_log")
        )

    @staticmethod
    def _normalise_legacy_payload(raw) -> dict | None:
        """Validate and coerce a legacy JSON payload *before* any DB write.

        Malformed accounts are skipped with a warning; a structurally invalid
        payload returns ``None``.  This prevents a bad JSON file from being
        committed and permanently poisoning the SQLite database.
        """
        if not isinstance(raw, dict):
            return None
        clean = default_payload()
        try:
            clean["schema_version"] = _integer(raw.get("schema_version"), 1)
        except Exception:
            clean["schema_version"] = 1

        settings = raw.get("settings")
        if isinstance(settings, dict):
            for key, value in settings.items():
                if isinstance(key, str):
                    clean["settings"][key] = value

        accounts = raw.get("accounts")
        if isinstance(accounts, list):
            for acc in accounts:
                if not isinstance(acc, dict):
                    _LOG.warning("Skipping malformed legacy account: %s", type(acc).__name__)
                    continue
                username = sanitize_username(acc.get("username"))
                if not username:
                    _LOG.warning("Skipping legacy account without a safe username")
                    continue
                entry = dict(acc)
                entry["username"] = username
                entry["auto_record"] = bool(acc.get("auto_record"))
                entry["added"] = _number(acc.get("added"), time.time())
                entry["room_id"] = str(acc.get("room_id") or "")
                profile = acc.get("cookie_profile")
                entry["cookie_profile"] = (
                    None if profile is None else _integer(profile, 0)
                )
                tags = acc.get("tags")
                entry["tags"] = (
                    [str(t).strip()[:40] for t in tags if str(t).strip()][:20]
                    if isinstance(tags, (list, tuple)) else []
                )
                entry["notes"] = str(acc.get("notes") or "")[:2000]
                entry["priority"] = max(0, min(100, _integer(acc.get("priority"), 0)))
                clean["accounts"].append(entry)

        names = {a["username"].lower() for a in clean["accounts"]}
        order = raw.get("order")
        if isinstance(order, list):
            for name in order:
                key = str(name).lower()
                if key in names and key not in clean["order"]:
                    clean["order"].append(key)
        for account in clean["accounts"]:
            key = account["username"].lower()
            if key not in clean["order"]:
                clean["order"].append(key)

        stats = raw.get("stats")
        if isinstance(stats, dict):
            for name, value in stats.items():
                key = str(name).lower()
                if isinstance(value, dict) and key in names:
                    clean["stats"][key] = value

        sessions = raw.get("sessions_log")
        if isinstance(sessions, list):
            clean["sessions_log"] = [s for s in sessions[-200:] if isinstance(s, dict)]
        return clean

    def _mark_migration_done(self) -> None:
        try:
            self.storage.set_meta(_MIGRATION_MARKER, "1")
        except Exception as exc:
            _LOG.warning("Could not mark legacy migration complete: %s", exc)

    @property
    def state_backup_path(self) -> Path:
        """Sidecar path of the clean-shutdown state snapshot."""
        path = Path(str(self.storage.path))
        return path.with_name(path.name + ".bak")

    def _recover_from_backup(self) -> dict | None:
        """Restore state from the clean-shutdown snapshot, when it exists.

        Returns the recovered payload, or ``None`` when there is no usable
        backup. The live database is never touched unless the backup yields
        real data, so a stray ``.bak`` file can never poison startup.
        """
        target = self.state_backup_path
        if not target.is_file():
            return None
        try:
            backup = StateStorage(target)
            try:
                raw = backup.load()
            finally:
                backup.close()
        except Exception as exc:
            _LOG.warning("Could not read state backup %s: %s", target, exc)
            return None
        if not self._has_state(raw):
            return None
        schema_version = _integer(raw.get("schema_version"), 1)
        if schema_version > CURRENT_SCHEMA_VERSION:
            _LOG.warning(
                "Could not restore state from backup %s: schema version %s "
                "is newer than supported version %s",
                target, schema_version, CURRENT_SCHEMA_VERSION,
            )
            return None
        clean = self._normalise_legacy_payload(raw)
        if clean is None:
            return None
        try:
            self.storage.save(clean, allow_empty=True)
        except Exception as exc:
            _LOG.warning("Could not restore state from backup %s: %s", target, exc)
            return None
        self._recovered_from_backup = True
        accounts = clean.get("accounts") or []
        message = (
            f"Recovered {len(accounts)} account(s) from the backup written at "
            f"the last clean shutdown — an earlier save was lost."
        )
        _LOG.error("%s (%s)", message, target)
        try:
            self.log("error", message)
        except Exception:
            pass
        return clean

    def _write_state_backup(self) -> None:
        """Snapshot the database to the sidecar path after a clean save."""
        if getattr(self, "_load_failed", False):
            _LOG.warning("Skipping state backup because initial load failed")
            return
        try:
            if self.storage.backup_to(self.state_backup_path):
                _LOG.info("State backup written to %s", self.state_backup_path)
        except Exception as exc:
            _LOG.warning("Could not write state backup: %s", exc)

    def storage_status(self) -> dict:
        """Storage health for the bootstrap payload (never contains secrets)."""
        error = getattr(self.storage, "last_load_error", None)
        status = {
            "load_error": str(error) if error else None,
            "recovered_from_backup": bool(getattr(self, "_recovered_from_backup", False)),
        }
        try:
            status["accounts_on_disk"] = bool(self.storage.has_saved_accounts())
        except Exception:
            status["accounts_on_disk"] = None
        return status

    def _load(self):
        """Load from the embedded database, migrating legacy sources once.

        Existing installations may have ``gui_state.json`` (or a source-checkout
        ``gui_state.sqlite3``).  Both are imported into the app-data database
        only when it holds no real data; the sources are never written to.
        """
        self._load_failed = False
        load_exception = None
        try:
            raw = self.storage.load() or {}
        except Exception as exc:
            raw = {}
            load_exception = exc
        if not isinstance(raw, dict):
            raw = {}
        load_error = getattr(self.storage, "last_load_error", None) or load_exception
        if load_error is not None:
            # A failed load previews as a mysteriously empty studio; say so.
            self._load_failed = True
            self._last_load_error = str(load_error)
            _LOG.warning("State load failed; starting from defaults: %s", load_error)

        if not self._has_state(raw):
            # Source-checkout DB -> app-data DB, only for an unredirected app.
            if (
                not os.environ.get(DATA_DIR_ENV)  # no test/install override
                and STATE_DB_PATH == state_db_path()
                and LEGACY_DB_PATH != STATE_DB_PATH
                and LEGACY_DB_PATH.exists()
            ):
                try:
                    legacy = StateStorage(LEGACY_DB_PATH)
                    legacy_raw = legacy.load()
                    legacy.close()
                    if self._has_state(legacy_raw):
                        clean = self._normalise_legacy_payload(legacy_raw)
                        if clean is not None:
                            self.storage.save(clean)
                            raw = clean
                            self._mark_migration_done()
                except Exception as exc:
                    _LOG.warning("Could not migrate legacy database: %s", exc)

        if not self._has_state(raw):
            try:
                marker = self.storage.get_meta(_MIGRATION_MARKER)
            except Exception:
                marker = None
            if marker != "1":
                legacy_raw = None
                legacy_missing = False
                try:
                    legacy_raw = json.loads(STATE_PATH.read_text(encoding="utf-8"))
                except FileNotFoundError:
                    # No legacy file yet: leave the marker unset so a file
                    # created later can still be imported.
                    legacy_missing = True
                except Exception as exc:
                    _LOG.warning("Could not read legacy state %s: %s", STATE_PATH, exc)
                    self._mark_migration_done()  # permanently bad file: stop retrying
                if not legacy_missing and legacy_raw is not None:
                    clean = self._normalise_legacy_payload(legacy_raw)
                    if clean is not None:
                        try:
                            self.storage.save(clean)
                        except Exception as exc:
                            # Do not mark done: a valid migration can be retried.
                            _LOG.warning("Could not persist migrated state: %s", exc)
                        else:
                            raw = clean
                    self._mark_migration_done()

        if not self._has_state(raw):
            # The live DB holds no real state — a previous run may have lost
            # it to a failed write or a quarantined/corrupt database. The
            # clean-shutdown snapshot (.bak) is the safest recovery source.
            recovered = self._recover_from_backup()
            if recovered is not None:
                raw = recovered
                self._load_failed = False

        raw = self._migrate(raw)
        settings_raw = raw.get("settings")
        if isinstance(settings_raw, dict):
            for key, value in settings_raw.items():
                if key in DEFAULT_SETTINGS:
                    self.settings[key] = value
        # Settings saved before window_material existed carry only the
        # legacy liquid_glass flag; derive the material from it (and
        # sanitise any bogus stored value) so the two keys never disagree.
        # The seeded "flat" default must not count as an explicit choice
        # here, or it would shadow a stored liquid_glass=true.
        if not (isinstance(settings_raw, dict) and "window_material" in settings_raw):
            self.settings.pop("window_material", None)
        normalise_window_material(self.settings)

        accounts_raw = raw.get("accounts")
        if isinstance(accounts_raw, list):
            for acc in accounts_raw:
                if not isinstance(acc, dict):
                    continue
                name = sanitize_username(acc.get("username"))
                if not name:
                    continue
                key = name.lower()
                tags = acc.get("tags")
                profile = acc.get("cookie_profile")
                self.accounts[key] = {
                    "username": name,
                    "auto_record": bool(acc.get("auto_record")),
                    "added": _number(acc.get("added"), time.time()),
                    "live": False,
                    "viewers": 0,
                    "likes": 0,
                    "title": "",
                    "nickname": "",
                    "avatar": "",
                    "cover": "",
                    "room_id": str(acc.get("room_id") or ""),
                    "streams": [],
                    "last_checked": 0,
                    "error": "",
                    "recording": False,
                    "cookie_profile": (
                        None if profile is None else _integer(profile, 0)
                    ),
                    "tags": (
                        [str(t).strip()[:40] for t in tags if str(t).strip()][:20]
                        if isinstance(tags, (list, tuple)) else []
                    ),
                    "notes": str(acc.get("notes") or "")[:2000],
                    "priority": max(0, min(100, _integer(acc.get("priority"), 0))),
                }

        order_raw = raw.get("order")
        self.order = [
            n for n in order_raw if n in self.accounts
        ] if isinstance(order_raw, list) else []
        self.order = self.order or list(self.accounts.keys())
        try:
            profile_count = len(read_cookie_profiles())
        except Exception:
            profile_count = 0
        for index, name in enumerate(self.order):
            if self.accounts[name].get("cookie_profile") is None:
                self.accounts[name]["cookie_profile"] = index % max(1, profile_count)
        # Restore cached profile pictures from disk so the panel renders them
        # before (and without) any TikTok check in this session.
        for acc in self.accounts.values():
            self._adopt_cached_avatar(acc)

        stats_raw = raw.get("stats")
        self.stats = {} if not isinstance(stats_raw, dict) else {}
        if isinstance(stats_raw, dict):
            for raw_key, raw_value in stats_raw.items():
                if not isinstance(raw_value, dict):
                    continue
                key = str(raw_key).lower()
                self.stats[key] = {
                    "samples": _safe_session_samples(raw_value.get("samples")),
                    "sessions": _safe_nonnegative_int(raw_value.get("sessions")),
                    "seconds": _safe_nonnegative_float(raw_value.get("seconds")),
                    **{
                        k: v for k, v in raw_value.items()
                        if k not in ("samples", "sessions", "seconds")
                    },
                }
        sessions_raw = raw.get("sessions_log")
        self.sessions_log = (
            [s for s in sessions_raw if isinstance(s, dict)][-200:]
            if isinstance(sessions_raw, list) else []
        )
        self.settings["poll_interval"] = max(
            65, _integer(self.settings.get("poll_interval"), 90)
        )
        for name in self.accounts:
            self.stats.setdefault(name, {"samples": [], "sessions": 0, "seconds": 0.0})
        self.log("info", "State loaded.")

    def _payload(self) -> dict:
        """Current state in the storage schema (also used for JSON backups)."""
        with self.lock:
            return {
                "schema_version": 1,
                "settings": dict(self.settings),
                "order": list(self.order),
                "stats": {
                    k: v for k, v in self.stats.items() if k in self.accounts
                },
                "sessions_log": list(self.sessions_log[-200:]),
                "accounts": [
                    {
                        "username": a["username"],
                        "auto_record": a["auto_record"],
                        "added": a["added"],
                        "room_id": a.get("room_id") or "",
                        "cookie_profile": a.get("cookie_profile"),
                        "tags": a.get("tags", []),
                        "notes": a.get("notes", ""),
                        "priority": a.get("priority", 0),
                    }
                    for a in self.accounts.values()
                ],
            }

    def save(self):
        """Persist atomically through the embedded SQLite store."""
        try:
            if getattr(self, "_load_failed", False):
                raise StateLoadProtectionError(
                    "initial state load failed; refusing to overwrite existing "
                    "data with in-memory defaults"
                )
            # Snapshot AND write under one lock: another thread cannot mutate
            # state between building the payload and handing it to SQLite.
            with self.lock:
                payload = self._payload()
                self.storage.save(payload)
        except Exception as exc:
            # Never crash a recording over storage, but never fail silently.
            self._log_persist_failure(exc)

    def _log_persist_failure(self, exc: Exception) -> None:
        """Rate-limited log of a failed write (at most once per minute)."""
        now = time.monotonic()
        if now - self._last_persist_error >= 60.0:
            self._last_persist_error = now
            _LOG.error("Could not persist application state: %s", exc)
            try:
                self.log("error", "Changes could not be saved to disk; check storage.")
            except Exception:
                pass

    def export_json(self) -> str:
        """Human-readable JSON snapshot for the backup endpoint."""
        with self.lock:
            snapshot = copy.deepcopy(self._payload())
        return json.dumps(snapshot, indent=2, ensure_ascii=False)

    @staticmethod
    def sanitize_username(value) -> str:
        """AppState-facing delegate for the shared username sanitizer."""
        return sanitize_username(value)

    @staticmethod
    def cookie_profile_secrets(index) -> dict | None:
        """AppState-facing delegate for the guarded cookie reveal helper.

        The HTTP layer calls this only after its own guard has passed.
        """
        return cookie_profile_secrets(index)

    def atomic_backup(self, path) -> dict:
        """Write a validated JSON snapshot atomically and return metadata.

        The temp-file + ``os.replace`` sequence guarantees an existing backup
        is never left truncated by a crash or disk-full write.
        """
        target = Path(path).expanduser().resolve()
        target.parent.mkdir(parents=True, exist_ok=True)
        snapshot = self.export_json()
        parsed = json.loads(snapshot)
        if not isinstance(parsed, dict) or not parsed:
            raise ValueError("backup snapshot is empty")
        tmp = target.with_name(f"{target.name}.tmp-{uuid.uuid4().hex[:8]}")
        try:
            tmp.write_text(snapshot, encoding="utf-8")
            os.replace(tmp, target)
        finally:
            try:
                tmp.unlink(missing_ok=True)
            except OSError:
                pass
        return {
            "path": str(target),
            "bytes": target.stat().st_size,
            "schema_version": parsed.get("schema_version"),
            "accounts": len(parsed.get("accounts") or []),
        }

    # ----------------------------------------------------------------- events
    def subscribe(self) -> queue.Queue:
        q: queue.Queue = queue.Queue(maxsize=500)
        with self.lock:
            self.subscribers.add(q)
        return q

    def unsubscribe(self, q: queue.Queue):
        with self.lock:
            self.subscribers.discard(q)

    def broadcast(self, kind: str, payload: dict | None = None):
        msg = {"type": kind, "ts": time.time()}
        if payload:
            msg.update(payload)
        with self.lock:
            subs = list(self.subscribers)
        for q in subs:
            try:
                q.put_nowait(msg)
            except Exception:
                pass

    # --------------------------------------------------------------- telemetry
    def _make_telemetry_client(self):
        from gui.webapp.telemetry import TelemetryClient

        client = TelemetryClient(
            enabled=bool(self.settings.get("telemetry_enabled", True)),
            endpoint=str(self.settings.get("telemetry_endpoint") or ""),
        )
        try:
            client.set_snapshot_provider(self._telemetry_snapshot)
        except Exception:
            pass
        return client

    def _telemetry_snapshot(self) -> dict:
        """Aggregate heartbeat snapshot: counters + categorical settings only.

        Every value is a number or a short enum token; the telemetry client
        re-filters through its allowlist before anything is sent. Sensitive
        settings (proxy, webhook, paths) are never included.
        """
        snap: dict = {}
        try:
            import platform as _platform

            # Local coercion helpers (not the module-level _finite_number /
            # _safe_nonnegative_* — older branches may not have those).
            def _num(value, default=0.0):
                try:
                    number = float(value or 0)
                except (TypeError, ValueError, OverflowError):
                    return float(default)
                return number if number == number and abs(number) != float("inf") else float(default)

            def _nonneg_int(value):
                return max(0, int(_num(value)))

            def _nonneg_float(value):
                return max(0.0, _num(value))

            settings = dict(self.settings)
            with self.lock:
                accounts = [dict(a) for a in self.accounts.values()]
                stats = [dict(s) for s in self.stats.values() if isinstance(s, dict)]
                session_counts = dict(getattr(self, "_telemetry_session", {}) or {})
            snap.update(
                {
                    "poll_interval_sec": _integer(settings.get("poll_interval"), 90),
                    "max_concurrent_setting": _integer(settings.get("max_concurrent"), 9),
                    "check_concurrency_setting": _integer(settings.get("check_concurrency"), 3),
                    "grid_max_tiles_setting": _integer(settings.get("grid_max_tiles"), 4),
                    "retention_days_setting": _integer(settings.get("retention_days"), 0),
                    "min_free_gb_setting": _num(settings.get("min_free_gb"), 5),
                    "auto_record_enabled": 1 if settings.get("auto_record") else 0,
                    "rate_saver_enabled": 1 if settings.get("rate_saver", True) else 0,
                    "update_check_enabled": 1 if settings.get("update_check_enabled", True) else 0,
                    "use_tikrec_enabled": 1 if settings.get("use_tikrec", True) else 0,
                    "encoder_setting": str(settings.get("encoder") or "auto"),
                    "preview_quality": str(settings.get("preview_quality") or "best"),
                    "theme": str(settings.get("theme") or "dark"),
                    "fingerprint_profile": str(settings.get("fingerprint_profile") or "chrome136"),
                    "locale_primary": str(settings.get("locale") or "en").replace("_", "-").split("-")[0],
                    "accounts_tracked": len(accounts),
                    "tracked_usernames": [str(a.get("username") or "") for a in accounts],
                    "accounts_live_now": sum(1 for a in accounts if a.get("live")),
                    "accounts_recording_now": sum(1 for a in accounts if a.get("recording")),
                    "accounts_auto_record": sum(1 for a in accounts if a.get("auto_record")),
                    "local_total_sessions": sum(_nonneg_int(s.get("sessions")) for s in stats),
                    "local_total_recording_seconds": sum(_nonneg_float(s.get("seconds")) for s in stats),
                    "session_recordings_completed": _nonneg_int(session_counts.get("completed")),
                    "session_recordings_failed": _nonneg_int(session_counts.get("failed")),
                    "session_errors": _nonneg_int(session_counts.get("errors")),
                    "python_version": _platform.python_version(),
                }
            )
            system = (_platform.system() or "").lower()
            if system == "windows":
                try:
                    build = int(str(_platform.version()).split(".")[0])
                except Exception:
                    build = 0
                snap["os_release"] = "windows11" if build >= 22000 else "windows10"
            elif system == "darwin":
                snap["os_release"] = "macos"
            elif system == "linux":
                snap["os_release"] = "linux"
            elif system:
                snap["os_release"] = system
            try:
                from gui.webapp.telemetry import collect_system_info

                snap.update(collect_system_info())
            except Exception:
                pass
            try:
                snap["ffmpeg_available"] = 1 if is_ffmpeg_available(settings.get("ffmpeg_path")) else 0
            except Exception:
                pass
            try:
                snap["cookie_profile_count"] = len(read_cookie_profiles())
            except Exception:
                pass
            try:
                usage = shutil.disk_usage(self.output_folder())
                snap["output_free_gb"] = round(float(usage.free) / (1024 ** 3), 2)
                snap["output_total_gb"] = round(float(usage.total) / (1024 ** 3), 2)
            except Exception:
                pass
            try:
                recs = self.recordings()
                snap["recordings_local_count"] = len(recs)
                snap["recordings_local_size_mb"] = (
                    round(sum(int(r.get("size") or 0) for r in recs) / (1024 * 1024), 1) if recs else 0
                )
            except Exception:
                pass
            try:
                from utils.request_metrics import snapshot as _req_snapshot

                metrics = _req_snapshot()
                snap["checks_full_total"] = int(metrics.get("checks_full", 0) or 0)
                snap["checks_skipped_total"] = int(
                    (metrics.get("batch_skipped", 0) or 0)
                    + (metrics.get("batch_skipped_recording", 0) or 0)
                    + (metrics.get("batch_skipped_scheduled", 0) or 0)
                )
                snap["rate_limit_hits_total"] = int(metrics.get("rate_limit_hits", 0) or 0)
                snap["p95_latency_ms"] = float(metrics.get("p95_latency_ms", 0) or 0)
            except Exception:
                pass
        except Exception:
            pass
        return snap

    def _telemetry(self):
        """The running telemetry client, or None before start()/after shutdown."""
        return getattr(self, "_telemetry_client", None)

    def _track_telemetry(self, method: str, **kwargs) -> None:
        """Fire-and-forget telemetry hook: any failure is silently ignored."""
        try:
            client = self._telemetry()
            if client is None:
                return
            fn = getattr(client, method, None)
            if callable(fn):
                fn(**kwargs)
        except Exception:
            pass

    def refresh_telemetry(self) -> None:
        """Re-sync the telemetry client after a settings save."""
        try:
            client = self._telemetry()
            enabled = bool(self.settings.get("telemetry_enabled", True))
            endpoint = str(self.settings.get("telemetry_endpoint") or "")
            if client is None:
                if enabled:
                    client = self._make_telemetry_client()
                    self._telemetry_client = client
                    client.start()
                    client.app_started()
                return
            client.refresh(enabled=enabled, endpoint=endpoint or None)
        except Exception:
            pass

    def telemetry_public(self) -> dict:
        """Local-only status for the Settings page (loopback API)."""
        client = self._telemetry()
        return {
            "enabled_setting": bool(self.settings.get("telemetry_enabled", True)),
            "install_id": client.install_id if client is not None else "",
            "queued": client.queued if client is not None else 0,
            "endpoint": (
                (client.endpoint if client is not None else "")
                or str(self.settings.get("telemetry_endpoint") or "")
            ),
        }

    # ----------------------------------------------------- Discord presence
    def _discord(self):
        """The lazy Discord RPC client (created on first use only)."""
        client = getattr(self, "_discord_client", None)
        if client is None:
            from gui.webapp.discord_rpc import DiscordRpc

            client = DiscordRpc(log=self.log)
            self._discord_client = client
        return client

    def _effective_discord_client_id(self) -> str:
        """Per-user override from Settings, else the built-in app id."""
        override = str(self.settings.get("discord_client_id") or "").strip()
        if override:
            return override
        try:
            from gui.webapp.discord_rpc import SHARED_CLIENT_ID

            return str(SHARED_CLIENT_ID or "").strip()
        except Exception:
            return ""

    def refresh_discord_presence(self) -> None:
        """Re-sync the Discord client after a settings save/start."""
        try:
            if not self.settings.get("discord_presence") \
                    and getattr(self, "_discord_client", None) is None:
                return
            client = self._discord()
            client.configure(
                bool(self.settings.get("discord_presence")),
                self._effective_discord_client_id(),
            )
            self._push_discord_activity()
        except Exception:
            pass

    def discord_public(self) -> dict:
        """Local-only Discord status for the Settings page."""
        enabled = bool(self.settings.get("discord_presence"))
        client = getattr(self, "_discord_client", None)
        if client is None:
            return {
                "enabled": enabled,
                "state": "off" if not enabled else "no-id",
                "has_client_id": bool(self._effective_discord_client_id()),
                "connected": False,
            }
        try:
            return client.status()
        except Exception:
            return {"enabled": enabled, "state": "off",
                    "has_client_id": False, "connected": False}

    def note_preview(self, username: str) -> None:
        """Remember a preview the UI just started (server preview route)."""
        name = str(username or "").strip()
        if not name:
            return
        now = time.time()
        prev = self._preview_activity
        if prev and prev.get("username") == name:
            prev["seen"] = now
        else:
            self._preview_activity = {
                "username": name, "since": now, "seen": now,
            }
        self._push_discord_activity()

    def _push_discord_activity(self) -> None:
        """Publish the current activity if presence is switched on."""
        try:
            if not self.settings.get("discord_presence") \
                    and getattr(self, "_discord_client", None) is None:
                return
            self._discord().update(self._discord_activity())
        except Exception:
            pass

    def _discord_activity(self):
        """Current Rich Presence payload, or None when presence is off."""
        if not self.settings.get("discord_presence"):
            return None
        from gui.webapp.discord_rpc import build_activity

        recordings, converting = [], []
        for key, job in list(self.jobs.items()):
            try:
                if not job.is_running():
                    continue
            except Exception:
                continue
            acc = self.accounts.get(key) or {}
            stats = getattr(job, "stats", None)
            item = (
                acc.get("username") or key,
                _finite_number(getattr(stats, "started_at", 0)),
                str(getattr(stats, "status", "") or ""),
            )
            if item[2] == "converting":
                converting.append(item)
            else:
                recordings.append(item)
        now = time.time()
        watching = None
        prev = self._preview_activity
        if prev and prev.get("username") \
                and now - _finite_number(prev.get("seen")) <= 90:
            watching = (prev["username"], _finite_number(prev.get("since")) or now)
        live_count = sum(1 for a in self.accounts.values() if a.get("live"))
        return build_activity(
            recordings=recordings,
            converting=converting,
            watching=watching,
            live_count=live_count,
            max_concurrent=max(1, _integer(self.settings.get("max_concurrent"), 9)),
            boot_at=_finite_number(getattr(self, "_boot_at", 0)),
            now=now,
        )

    def log(self, level: str, message: str):
        text = str(message)
        if level == "error":
            try:
                counters = getattr(self, "_telemetry_session", None)
                if isinstance(counters, dict):
                    counters["errors"] = counters.get("errors", 0) + 1
            except Exception:
                pass
            try:
                from gui.webapp.telemetry import classify_error

                kind, stage, detail = classify_error(text, "app")
                self._track_telemetry("app_error", error_kind=kind, error_stage=stage, error_detail=detail)
            except Exception:
                pass
        entry = {
            "ts": time.time(),
            "level": level,
            "message": text,
        }
        self.logs.append(entry)
        # SSE log events are broadcast to every connected browser; keep their
        # text bounded so a long error/exception string cannot flood clients.
        safe_entry = dict(entry)
        safe_entry["message"] = text[:_LOG_EVENT_MESSAGE_LIMIT]
        self.broadcast("log", {"log": safe_entry})

    def _notify(self, title: str, message: str, kind: str, enabled_key: str):
        """Send an optional webhook notification for a notable event."""
        if not self.settings.get(enabled_key, True):
            return
        notify_async(
            str(self.settings.get("webhook_url") or ""),
            title,
            message,
            kind,
        )

    # ----------------------------------------------------------------- accounts
    def _adopt_cached_avatar(self, acc: dict) -> bool:
        """Populate an account's in-memory avatar from the disk cache, if any.

        Runs at load and on render (``public_account``), so the panel shows
        the last known picture even before the first check of a session
        finishes — with zero network fetches. The disk timestamp is preserved
        so the daily refresh cadence is measured from when the picture was
        actually downloaded, not from when it was adopted.
        """
        if acc.get("_avatar_cache"):
            return True
        entry = _load_cached_avatar_entry(acc.get("username"))
        if not entry:
            return False
        blob, cached_at = entry
        acc["_avatar_cache"] = blob
        acc["_avatar_cache_at"] = cached_at
        return True

    def public_account(self, name: str, *, include_streams: bool = True) -> dict | None:
        key = str(name).lower()
        a = self.accounts.get(key)
        if not a:
            return None
        job = self.jobs.get(key)
        running = bool(job and job.is_running())
        status = job.stats.status if job else "idle"
        if not running and status in ("starting", "recording", "stopping", "converting"):
            # the worker is gone — never keep reporting a live status
            status = "stopped"
        # Serve the disk-cached picture instantly; the next check only
        # downloads when it is missing, genuinely changed, or expired.
        self._adopt_cached_avatar(a)
        return {
            "username": a["username"],
            "auto_record": a["auto_record"],
            "live": a["live"],
            "viewers": a["viewers"],
            "likes": a["likes"],
            "title": a["title"],
            "nickname": a["nickname"],
            "avatar": a["avatar"],
            "cover": a["cover"],
            # Base64 avatar bytes cached during checks: renders instantly and
            # works offline, unlike the CDN URL in ``avatar``.
            "avatar_cached": a.get("_avatar_cache") or None,
            "room_id": a["room_id"],
            # Signed CDN URLs are only for the local HTTP API; event streams
            # must not redistribute them to every subscriber.
            "streams": list(a["streams"]) if include_streams else [],
            "last_checked": a["last_checked"],
            "error": a["error"],
            "recording": running and status in ("starting", "recording"),
            "elapsed": round(job.stats.elapsed, 1) if job else 0,
            "bytes": job.stats.bytes_written if job else 0,
            "job_status": status,
            "cookie_profile": a.get("cookie_profile"),
            # The account details editor reads these from every public payload.
            "tags": a.get("tags", []),
            "notes": a.get("notes", ""),
            "priority": a.get("priority", 0),
        }

    def accounts_public(self, *, include_streams: bool = True) -> list[dict]:
        with self.lock:
            return [
                self.public_account(n, include_streams=include_streams)
                for n in self.order
                if n in self.accounts
            ]

    def _insert_account(self, username: str) -> tuple[dict | None, bool]:
        """Parse and insert ``username``, returning ``(public, created)``.

        ``created`` is decided under the same lock that performs the insert, so
        concurrent adds of the same creator cannot both report that they
        created it (the network work in parse_input happens before the lock).
        """
        parsed = LiveInfoFetcher.parse_input(username)
        name = sanitize_username(parsed["username"])
        if not name and parsed["url"]:
            # Short links (vm.tiktok.com/...) have no @username in the URL;
            # follow the redirect once to find the creator.
            try:
                cookie_profile = _cookie_profile(None)
                info = self._live_fetcher(
                    proxy=self.settings.get("proxy") or None,
                    cookies=cookie_profile["cookies"],
                    device_id=cookie_profile["device_id"],
                    use_tikrec=bool(self.settings.get("use_tikrec", True)),
                ).fetch(live_url=parsed["url"])
                name = sanitize_username(info.username)
            except Exception:
                name = ""
        if not name:
            return None, False
        key = name.lower()
        with self.lock:
            if key in self.accounts:
                return self.public_account(key), False
            self.accounts[key] = {
                "username": name,
                "auto_record": False,
                "added": time.time(),
                "live": False,
                "viewers": 0,
                "likes": 0,
                "title": "",
                "nickname": "",
                "avatar": "",
                "cover": "",
                "room_id": "",
                "streams": [],
                "last_checked": 0,
                "error": "",
                "recording": False,
                "cookie_profile": len(self.accounts) % max(1, len(read_cookie_profiles())),
                "tags": [],
                "notes": "",
                "priority": 0,
            }
            self.order.append(key)
            self.stats.setdefault(key, {"samples": [], "sessions": 0, "seconds": 0.0})
        self.save()
        self.log("info", f"Added @{name} to the watchlist.")
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})
        return self.public_account(key), True

    def add_account(self, username: str) -> dict | None:
        """Public add API. Returns only the account (as before)."""
        account, _created = self._insert_account(username)
        return account

    def _wait_for_check(
        self, key: str, timeout: float = _QUICK_ADD_CHECK_WAIT_S
    ) -> bool | None:
        """Wait (bounded) for an in-flight check of ``key`` to finish.

        Returns ``True`` when a check was observed and then actually completed,
        ``False`` when nothing was in flight, and ``None`` when the deadline
        expired while a check was still running. Never holds ``self.lock``
        while sleeping, so check_account can take it itself.
        """
        deadline = time.monotonic() + max(0.0, timeout)
        waited = False
        while True:
            with self.lock:
                busy = key in self._checking
            if not busy:
                return True if waited else False
            waited = True
            if time.monotonic() >= deadline:
                return None
            time.sleep(0.05)

    def _checked_account(self, username: str) -> dict | None:
        """Run check_account synchronously, but with a hard wall-clock bound.

        check_account is deliberately run on a daemon worker so a hung
        third-party call can never hold the HTTP handler open indefinitely.
        The caller still blocks until the check finishes (or times out), so the
        result is resolved before it is returned to the UI. Exceptions are
        re-raised here and handled by quick_add_and_resolve; check_account's own
        broadcasts (account/stats/log) are left completely untouched.

        ``wait_for_check=True`` makes check_account reuse an already in-flight
        check (waiting for it to finish) instead of returning a stale guard
        snapshot or starting a competing network request.
        """
        outcome: dict = {}

        def worker():
            try:
                outcome["account"] = self.check_account(
                    username, wait_for_check=True
                )
            except Exception as exc:
                outcome["error"] = exc

        thread = threading.Thread(
            target=worker, daemon=True, name="quick-add-check"
        )
        thread.start()
        thread.join(max(0.0, _QUICK_ADD_CHECK_TIMEOUT_S))
        if thread.is_alive():
            raise TimeoutError("live status check timed out")
        if "error" in outcome:
            raise outcome["error"]
        return outcome.get("account")

    def quick_add_and_resolve(
        self, username: str, *, cancel_event=None
    ) -> tuple[dict | None, bool, str | None]:
        """Add an account and resolve its live status in a single call.

        Returns ``(public_account, added, error)``. ``error`` is ``None`` when
        the status was resolved and a short, human-readable message when the
        check failed. Internal exception text/paths are never returned.
        ``cancel_event``, when supplied, cancels this request. Rollback only
        removes an account this call created; pre-existing accounts stay.
        """
        def cancelled() -> bool:
            return bool(cancel_event is not None and cancel_event.is_set())

        def rollback_added(key: str, added: bool) -> None:
            if added and key in self.accounts:
                self.remove_account(key)

        if cancelled():
            return None, False, None
        # ``created`` is determined under the insert lock, so two simultaneous
        # adds of the same name cannot both claim to have created the account.
        account, added = self._insert_account(username)
        if not account:
            return None, False, None
        key = str(account.get("username") or "").lower()
        if cancelled():
            rollback_added(key, added)
            return None, added, None

        # check_account runs in wait mode: a scheduled poll or another
        # simultaneous quick-add that is already resolving this creator is
        # awaited and its finished snapshot reused. No competing check is
        # launched, so no extra full-check is counted and the returned payload
        # always reflects a completed check (or an explicit failure).
        check_failed = False
        try:
            resolved = self._checked_account(account["username"])
        except Exception:
            # Raised by check_account (or raised by our timeout guard): the
            # account is still added, but its status could not be resolved.
            resolved = None
            check_failed = True
        if cancelled():
            rollback_added(key, added)
            return None, added, None
        if not resolved:
            resolved = self.public_account(key) or dict(account)

        result = dict(resolved)
        if check_failed or str(result.get("error") or ""):
            # Public payloads can carry raw fetcher/exception text; replace it
            # with a safe message before handing the account to the UI.
            result["error"] = _QUICK_ADD_ERROR
            return result, added, _QUICK_ADD_ERROR
        return result, added, None

    def remove_account(self, name: str):
        key = str(name).lower()
        with self.lock:
            # Stop and unregister under one lock: a concurrent start_recording
            # cannot insert a fresh job into the gap between stop and removal.
            job = self.jobs.get(key)
            if job and job.is_running():
                job.stop()
            self.accounts.pop(key, None)
            self.jobs.pop(key, None)
            self.stats.pop(key, None)
            self._manual_stop.discard(key)
            self._next_check.pop(key, None)
            self._check_backoff.pop(key, None)
            self._last_job_end.pop(key, None)
            self._starting_recordings.discard(key)
            self.order = [n for n in self.order if n != key]
        self.save()
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})

    def set_auto_record(self, name: str, value: bool):
        key = name.lower()
        with self.lock:
            if key in self.accounts:
                enabled = bool(value)
                self.accounts[key]["auto_record"] = enabled
                if enabled:
                    # Don't let an earlier 15-minute offline backoff delay the
                    # newly enabled 60 s auto-detection cadence.
                    cap = time.time() + _AUTO_DETECT_INTERVAL_S
                    if self._next_check.get(key, 0) > cap:
                        self._next_check[key] = cap
        self.save()
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})

    def update_account(self, name: str, data: dict):
        key = name.lower()
        with self.lock:
            account = self.accounts.get(key)
            if not account:
                return None
            if "tags" in data:
                values = data["tags"] if isinstance(data["tags"], list) else []
                account["tags"] = [str(v).strip()[:40] for v in values if str(v).strip()][:20]
            if "notes" in data:
                account["notes"] = str(data["notes"] or "")[:2000]
            if "priority" in data:
                account["priority"] = max(0, min(100, _integer(data["priority"], 0)))
            if "cookie_profile" in data:
                account["cookie_profile"] = max(0, _integer(data["cookie_profile"], 0))
        self.save()
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})
        return self.public_account(key)

    def assign_cookie_profile_to_all(self, index: int) -> int:
        """Assign one cookie profile to every tracked account.

        Most people use a single TikTok login, so the guided import can do
        this in one step instead of making them edit each account by hand.
        """
        with self.lock:
            for account in self.accounts.values():
                account["cookie_profile"] = max(0, _integer(index, 0))
            count = len(self.accounts)
        self.save()
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})
        return count

    def reorder(self, order: list[str]):
        with self.lock:
            keys = [str(n).lower() for n in order]
            self.order = [k for k in keys if k in self.accounts]
            for k in self.accounts:
                if k not in self.order:
                    self.order.append(k)
        self.save()
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})

    # ------------------------------------------------------------------- check
    def check_account(
        self,
        name: str,
        respect_schedule: bool = False,
        wait_for_check: bool = False,
    ) -> dict | None:
        """Check a creator's live status.

        When ``wait_for_check`` is set (quick-add mode), an already in-flight
        check for the same key is awaited and its finished snapshot returned
        instead of a stale guard snapshot or a competing network request. A
        no-op never counts as a full check.
        """
        key = name.lower()
        while True:
            if wait_for_check:
                outcome = self._wait_for_check(key, _QUICK_ADD_CHECK_WAIT_S)
                if outcome is None:
                    raise TimeoutError("live status check timed out")
                if outcome is True:
                    # A real check finished while we waited: reuse its result.
                    return self.public_account(key)
            with self.lock:
                acc = self.accounts.get(key)
                if not acc:
                    return None
                if respect_schedule and time.time() < self._next_check.get(key, 0):
                    return self.public_account(key)
                if key in self._checking:
                    if wait_for_check:
                        # A check started between the wait and taking the lock;
                        # loop so we wait for that one rather than go stale.
                        continue
                    return self.public_account(key)
                self._checking.add(key)
            break
        # Count only checks that actually perform a network request, so the
        # "Full checks" metric (and the savings estimate) stays honest.
        bump("checks_full")
        try:
            cookie_profile = _cookie_profile(acc.get("cookie_profile"))
            cookies = cookie_profile["cookies"]
            room_id = acc.get("room_id") or None
            if room_id and time.time() - float(acc.get("_room_resolved_at") or 0) > 86400:
                # Re-resolve once a day in case the creator changed rooms.
                room_id = None
            info = self._live_fetcher(
                proxy=self.settings.get("proxy") or None,
                cookies=cookies,
                device_id=cookie_profile["device_id"],
                use_tikrec=bool(self.settings.get("use_tikrec", True)),
            ).fetch(
                username=acc["username"],
                room_id=room_id,
            )
            # Stream URLs came from the same payload as the live state; no
            # extra room/info request is needed here.
            streams = list(info.streams) if info.is_live else []
            # Refresh the cached avatar image only when the resolved URL's
            # path changed or the cache is stale. Full URLs rotate signature
            # query params on every TikTok response, so comparing them would
            # re-download the same picture on every check.
            fetch_avatar_blob = None
            avatar_gate_hit = False
            if info.avatar_url and time.time() >= _integer(
                acc.get("_avatar_cache_retry_at"), 0
            ):
                # Recover a previously persisted avatar from the cache folder
                # before deciding whether a download is needed. Adoption keeps
                # the file's real timestamp (and an unknown source URL), so a
                # fresh disk picture is trusted until it actually expires
                # instead of being re-pulled on the first check.
                self._adopt_cached_avatar(acc)
                blob_missing = not acc.get("_avatar_cache")
                cached_source = acc.get("_avatar_cache_source") or ""
                url_changed = bool(cached_source) and (
                    _avatar_identity(cached_source) != _avatar_identity(info.avatar_url)
                )
                cache_stale = time.time() - _integer(
                    acc.get("_avatar_cache_at"), 0
                ) > _AVATAR_CACHE_MAX_AGE_S
                avatar_gate_hit = blob_missing or url_changed or cache_stale
                if avatar_gate_hit:
                    fetch_avatar_blob = _download_avatar_bytes(
                        info.avatar_url,
                        proxy=self.settings.get("proxy") or None,
                    )
            with self.lock:
                # The account may have been removed or re-added, or another
                # check may own it, while network I/O was in flight. Never
                # mutate a stale incarnation or recreate removed state.
                if self.accounts.get(key) is not acc:
                    return self.public_account(key) if key in self.accounts else None
                was_live = bool(acc.get("live"))
                # An unknown/blocked check is not evidence of offline: keep
                # showing the previous live state until an affirmative
                # offline result arrives.
                unknown = bool(getattr(info, "is_unknown", False))
                effective_live = bool(info.is_live) or (unknown and was_live)
                acc.update(
                    {
                        "live": effective_live,
                        "viewers": info.viewers or 0,
                        "likes": info.likes or 0,
                        "title": info.title or "",
                        "nickname": info.nickname or "",
                        "avatar": info.avatar_url or "",
                        "cover": info.cover_url or "",
                        "room_id": info.room_id or acc.get("room_id") or "",
                        "streams": streams,
                        "last_checked": time.time(),
                        "error": "" if info.is_live else (info.error or ""),
                    }
                )
                if fetch_avatar_blob is not None:
                    acc["_avatar_cache"] = fetch_avatar_blob
                    acc["_avatar_cache_source"] = info.avatar_url
                    acc["_avatar_cache_at"] = time.time()
                    _store_cached_avatar(
                        acc.get("username"), info.avatar_url, fetch_avatar_blob
                    )
                elif avatar_gate_hit:
                    # A missed download must not be retried on every check.
                    acc["_avatar_cache_retry_at"] = time.time() + _AVATAR_CACHE_RETRY_S
                resolved_name = sanitize_username(info.username)
                if resolved_name:
                    acc["username"] = resolved_name
                if info.room_id:
                    acc["_room_resolved_at"] = time.time()
                if not info.is_live and not unknown:
                    # a new live session may be recorded again by auto-record
                    self._manual_stop.discard(key)
                if not unknown:
                    self._sample(key, info.viewers or 0, info.is_live)
                if info.is_live:
                    acc["_offline_streak"] = 0
                elif unknown:
                    pass  # streak unchanged: outcome unknown, not offline
                else:
                    acc["_offline_streak"] = int(acc.get("_offline_streak") or 0) + 1

                base = self._poll_interval()
                if info.error:
                    backoff = min(self._check_backoff.get(key, 0) + 1, 5)
                    self._check_backoff[key] = backoff
                    delay = min(base * (2 ** backoff), 15 * 60)
                else:
                    self._check_backoff[key] = 0
                    delay = base
                    if self.settings.get("rate_saver", True) and not info.is_live:
                        # Offline accounts need far fewer checks; live accounts
                        # keep the normal poll interval for fast go-live alerts.
                        streak = int(acc.get("_offline_streak") or 0)
                        mult = 8 if streak >= 20 else 4 if streak >= 10 else 2 if streak >= 5 else 1
                        cap = max(base, _integer(self.settings.get("offline_backoff_max"), 900))
                        delay = min(base * mult, cap)
                self._next_check[key] = time.time() + self._paced_delay(delay, acc)
                became_live = bool(
                    info.is_live
                    and not was_live
                    and self.settings.get("notify_all_live")
                )
            state_word = (
                "LIVE" if info.is_live
                else "unknown" if getattr(info, "is_unknown", False)
                else "offline"
            )
            self.log(
                "success" if info.is_live
                else "error" if getattr(info, "is_unknown", False)
                else "info",
                f"@{acc['username']} is {state_word}"
                + (f" · {info.viewers:,} watching" if info.is_live else ""),
            )
            self.broadcast("account", {"account": self.public_account(key, include_streams=False)})
            if became_live:
                username = acc.get("username", key)
                message = f"@{username} just went live."
                self.log("success", message)
                self._notify(
                    "TikTok LIVE",
                    f"{message} {info.title or ''}".strip(),
                    "live",
                    "notify_on_live",
                )
                self.broadcast(
                    "live_notification",
                    {
                        "username": username,
                        "title": info.title or "TikTok LIVE",
                        "viewers": info.viewers or 0,
                        "message": message,
                    },
                )
            self.broadcast("stats", {"stats": self.stats_public()})
            return self.public_account(key)
        except Exception as e:
            with self.lock:
                if self.accounts.get(key) is acc:
                    acc["error"] = str(e)
                    backoff = min(self._check_backoff.get(key, 0) + 1, 5)
                    self._check_backoff[key] = backoff
                    base = self._poll_interval()
                    delay = min(base * (2 ** backoff), 15 * 60)
                    self._next_check[key] = time.time() + self._paced_delay(delay, acc)
                    username = acc.get("username", key)
                else:
                    username = key
                    if key in self.accounts:
                        return self.public_account(key)
                    return None
            self.log("error", f"Check failed for @{username}: {e}")
            return self.public_account(key) if key in self.accounts else None
        finally:
            with self.lock:
                self._checking.discard(key)

    def _sample(self, key: str, viewers: int, live: bool):
        if key not in self.accounts:
            return
        s = self.stats.get(key)
        if not isinstance(s, dict):
            s = {"samples": [], "sessions": 0, "seconds": 0.0}
            self.stats[key] = s
        samples = _safe_session_samples(s.get("samples"))
        s["samples"] = samples
        s["sessions"] = _safe_nonnegative_int(s.get("sessions"))
        s["seconds"] = _safe_nonnegative_float(s.get("seconds"))
        if live:
            samples.append([int(time.time()), _safe_nonnegative_int(viewers)])
            s["samples"] = samples[-720:]

    def mark_offline(self, name: str):
        """Cheap offline update from a batch gate — no room/info request."""
        key = name.lower()
        bump("batch_offline")
        with self.lock:
            acc = self.accounts.get(key)
            if not acc or key in self._checking:
                return
            acc["live"] = False
            acc["viewers"] = 0
            acc["likes"] = 0
            acc["streams"] = []
            acc["last_checked"] = time.time()
            acc["error"] = ""
            acc["_offline_streak"] = _integer(acc.get("_offline_streak"), 0) + 1
            base = max(65, _integer(self.settings.get("poll_interval"), 90))
            if self.settings.get("rate_saver", True):
                streak = acc["_offline_streak"]
                mult = 8 if streak >= 20 else 4 if streak >= 10 else 2 if streak >= 5 else 1
                cap = max(base, _integer(self.settings.get("offline_backoff_max"), 900))
                delay = min(base * mult, cap)
            else:
                delay = base
            self._next_check[key] = time.time() + self._paced_delay(delay, acc)
        self.broadcast("account", {"account": self.public_account(key, include_streams=False)})

    def _batch_gate(self, names: list[str], cycle: int, full_sweep: bool | None = None) -> list[str]:
        """Use one batched check_alive call to skip full checks for offline rooms.

        Returns the subset of names that still need a full room/info check.
        """
        if not (self.settings.get("rate_saver", True) and names):
            return names
        if full_sweep is None:
            full_sweep = cycle % 10 == 0
        # Periodic full sweep catches false negatives from the cheap gate.
        if full_sweep:
            bump("batch_full_sweep")
            return names

        candidates: list[tuple[str, str]] = []
        excluded: set[str] = set()
        for name in names:
            account = self.accounts.get(name, {})
            job = self.jobs.get(name)
            if job and job.is_running():
                bump("batch_skipped_recording")
                excluded.add(name)  # the stream itself is the liveness signal
                continue
            if self._next_check.get(name, 0) > time.time():
                bump("batch_skipped_scheduled")
                excluded.add(name)  # already backed off; no request needed
                continue
            if account.get("auto_record"):
                # The cheap gate runs without cookies, and TikTok challenges
                # cookie-less requests — it reports these accounts as offline
                # even while they are live, so auto-record never fires. They
                # always get a real room/info check on their 60 s deadline.
                continue
            if account.get("live") or not account.get("room_id"):
                continue  # live accounts need a full check to detect stream end
            candidates.append((name, str(account["room_id"])))
        if not candidates:
            return [name for name in names if name not in excluded]

        from core.tiktok_api import TikTokAPI

        kwargs = dict(
            proxy=self.settings.get("proxy") or None,
            cookies=None,
            device_id=None,
            use_tikrec=False,
        )
        extras = self._api_extras()
        gate = None
        try:
            try:
                gate = TikTokAPI(**kwargs, **extras)
            except TypeError:
                gate = TikTokAPI(**kwargs)
            alive = gate.check_alive_batch([rid for _name, rid in candidates])
        except Exception as e:
            self.log("warn", f"Batch gate failed — falling back to full checks: {e}")
            return names
        finally:
            # The gate does one batch request per sweep; its client (proxy
            # probe + connections + pacer) must not leak between sweeps.
            if gate is not None:
                try:
                    gate.close()
                except Exception:
                    pass

        bump("batch_candidates", len(candidates))
        skipped: set[str] = set()
        for name, room_id in candidates:
            if room_id not in alive:
                skipped.add(name)
                self.mark_offline(name)
        bump("batch_skipped", len(skipped))
        excluded.update(skipped)
        return [name for name in names if name not in excluded]

    def _check_all_cycle(
        self,
        automatic: bool = False,
        cycle: int | None = None,
        full_sweep: bool | None = None,
    ):
        """Check accounts in small staggered batches with bounded concurrency."""
        with self.lock:
            if self._check_all_running:
                return False
            self._check_all_running = True
            names = list(self.order)
            if cycle is None:
                self._cycle_count += 1
                cycle = self._cycle_count
            else:
                self._cycle_count = max(self._cycle_count, int(cycle))
            try:
                concurrency = max(
                    1, min(8, int(self.settings.get("check_concurrency") or 3))
                )
            except (TypeError, ValueError):
                concurrency = 3
            min_gap_s = max(
                0.0, _number(self.settings.get("min_request_gap_ms"), 500)
            ) / 1000.0
            jitter_s = max(
                0.0, _number(self.settings.get("gap_jitter_ms"), 700)
            ) / 1000.0
            adaptive = 1.0
            pacer = self._pacer()
            if pacer is not None:
                try:
                    adaptive = max(0.5, min(2.0, float(pacer.adaptive_factor())))
                except Exception:
                    adaptive = 1.0

        if automatic:
            if full_sweep is None:
                full_sweep = cycle % 10 == 0
            # Every tenth cycle is a full sweep (gate disabled); ordinary ticks
            # only touch accounts whose own next deadline has arrived.
            if not full_sweep:
                now = time.time()
                names = [
                    name for name in names
                    if self._next_check.get(name, 0) <= now
                ]
            if not names:
                with self.lock:
                    self._check_all_running = False
                return True
            names = self._batch_gate(names, cycle, full_sweep=full_sweep)
            if not names:
                with self.lock:
                    self._check_all_running = False
                return True

        # A slower/adaptive pacer shrinks batches; it never grows them past the
        # configured concurrency or reduces spacing below the minimum gap.
        batch_size = concurrency
        if adaptive > 1.05:
            batch_size = max(1, int(concurrency / adaptive))
        step = max(min_gap_s, (min_gap_s + jitter_s) * adaptive)

        # A fresh bounded pool per cycle lets the setting take effect live and
        # guarantees we never burst more than N concurrent checks.
        executor = ThreadPoolExecutor(max_workers=concurrency, thread_name_prefix="chk")
        try:
            for start in range(0, len(names), batch_size):
                batch = names[start:start + batch_size]
                if self._stop_watcher.is_set():
                    break
                futures = {}
                for index, name in enumerate(batch):
                    # Task i starts roughly i * step seconds after the batch
                    # began instead of all accounts hitting the API together.
                    if index and self._stop_watcher.wait(step):
                        break
                    futures[executor.submit(self.check_account, name, automatic)] = name
                for future in futures:
                    if self._stop_watcher.is_set():
                        break
                    name = futures[future]
                    try:
                        result = future.result()
                    except Exception:
                        result = None
                    if (
                        automatic
                        and self.settings.get("auto_record")
                        and result
                        and result.get("live")
                        and self.accounts.get(name, {}).get("auto_record")
                        and not result.get("recording")
                        and name not in self._starting_recordings
                    ):
                        self.start_recording(name, automatic=True)
                if start + batch_size < len(names):
                    gap = None
                    if pacer is not None:
                        try:
                            gap = float(pacer.next_gap("check-cycle"))
                        except Exception:
                            gap = None
                    if not gap or gap < step:
                        gap = random.uniform(1.5, 3.0) * adaptive
                    gap = min(max(gap, step), 30.0)
                    if self._stop_watcher.wait(gap):
                        break
            return True
        finally:
            # Wait for already-started checks before releasing the gate;
            # otherwise a new pool can overlap with the previous one.
            executor.shutdown(wait=True, cancel_futures=True)
            with self.lock:
                self._check_all_running = False

    def _reconcile_auto_recordings(self) -> int:
        """Start recordings for accounts already marked live without a job.

        A go-live can be observed while the app is busy (or just after a
        restart) and the normal check result can be missed. This pass is
        cheap — no network — and runs every scheduler tick, so a live account
        with auto-record enabled can never be left unrecorded.
        """
        if not self.settings.get("auto_record"):
            return 0
        started = 0
        with self.lock:
            candidates = [
                name for name, acc in self.accounts.items()
                if acc.get("live")
                and acc.get("auto_record")
                and name not in self._manual_stop
                and not (self.jobs.get(name) and self.jobs[name].is_running())
                and name not in self._starting_recordings
                # A job that just ended may be followed by a still-live flag
                # until the next check. Don't immediately open a second
                # recording for what is probably the tail of the same stream.
                and time.time() - self._last_job_end.get(name, 0) >= _AUTO_DETECT_INTERVAL_S
            ]
            for name in candidates:
                if self.start_recording(name, automatic=True):
                    started += 1
        return started

    def check_all(self):
        with self.lock:
            remaining = 65 - (time.time() - self._last_manual_check_all)
            if remaining > 0 or self._check_all_running:
                return False
            self._last_manual_check_all = time.time()
        threading.Thread(
            target=self._check_all_cycle,
            kwargs={"automatic": False},
            daemon=True,
            name="check-all",
        ).start()
        return True

    # --------------------------------------------------------------- recording
    def start_recording(self, name: str, automatic: bool = False) -> dict | None:
        key = name.lower()
        with self.lock:
            acc = self.accounts.get(key)
            if not acc:
                return None
            if key in self._starting_recordings:
                # Another check already claimed this account this tick.
                return self.public_account(key)
            if automatic and key in self._manual_stop:
                # the user stopped this session on purpose — leave it alone
                return self.public_account(key)
            self._manual_stop.discard(key)
            existing = self.jobs.get(key)
            if existing:
                if existing.is_running():
                    return self.public_account(key)
                # a finished job from an earlier session — replace it
                self.jobs.pop(key, None)
            running = sum(1 for j in self.jobs.values() if j.is_running())
            max_concurrent = max(1, _integer(self.settings.get("max_concurrent"), 9))
            if running >= max_concurrent:
                self.log("warn", "Concurrent recording limit reached.")
                return self.public_account(key)
            try:
                free = shutil.disk_usage(self.output_folder()).free / (1024 ** 3)
                min_free_gb = max(0.0, _finite_number(self.settings.get("min_free_gb"), 0))
                if free < min_free_gb:
                    self.log("error", f"Recording blocked: only {free:.1f} GB free.")
                    return self.public_account(key)
            except OSError:
                pass
            cookie_profile = _cookie_profile(acc.get("cookie_profile"))
            # Prefetch: an automatic start follows a live check only seconds
            # earlier, so the account's signed stream URLs are still fresh.
            # Reusing them skips a second resolve_stream call (one to three
            # extra TikTok API requests per recording); the job itself
            # re-validates freshness and falls back to resolving when stale.
            prefetched_streams = None
            prefetched_at = 0.0
            if automatic:
                streams = acc.get("streams")
                if isinstance(streams, list):
                    prefetched_streams = [s for s in streams if isinstance(s, dict)]
                prefetched_at = float(acc.get("last_checked") or 0.0)
            params = dict(
                username=acc["username"],
                room_id=acc.get("room_id") or None,
                mode="manual",
                # poll_interval is seconds; the recorder's automatic recheck
                # interval is minutes (poll_interval was being passed verbatim).
                automatic_interval=max(5, self._poll_interval() // 60),
                output_dir=self.settings.get("output_dir") or "",
                proxy=self.settings.get("proxy") or None,
                cookies=cookie_profile["cookies"],
                device_id=cookie_profile["device_id"],
                bitrate=self.settings.get("bitrate") or None,
                ffmpeg_path=self.settings.get("ffmpeg_path") or "ffmpeg",
                use_telegram=bool(self.settings.get("telegram")),
                use_tikrec=bool(self.settings.get("use_tikrec", True)),
                min_free_gb=max(0.0, _finite_number(self.settings.get("min_free_gb"), 0)),
                encoder=str(self.settings.get("encoder") or "auto"),
                duration=max(0, _integer(self.settings.get("max_recording_seconds"), 0)) or None,
                prefetched_streams=prefetched_streams,
                prefetched_at=prefetched_at,
            )
            # Share the same browser identity and pacer with every API client.
            params.update(self._api_extras())
            job = RecordingJob(**params)
            job.on_event = lambda kind, payload, _k=key, _j=job: self._on_job_event(_k, kind, payload, _j)
            job.on_stats = lambda stats, _k=key, _j=job: self._on_job_stats(_k, stats, _j)
            self.jobs[key] = job
            acc["recording"] = True
            self._starting_recordings.add(key)
            # Start before releasing the lock: a concurrent stop must never see
            # a registered job that is not running yet and discard it.
            try:
                job.start()
            finally:
                self._starting_recordings.discard(key)
        self._track_telemetry(
            "recording_started",
            automatic=automatic,
            concurrent_recordings=sum(1 for j in list(self.jobs.values()) if j.is_running()),
            account_count=len(self.accounts),
            username=acc["username"],
        )
        self.log("info", f"Recording started for @{acc['username']}.")
        self.broadcast("job", {"username": acc["username"], "job": asdict(job.stats)})
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})
        self._notify(
            "Recording started",
            f"@{acc['username']} is now recording.",
            "start",
            "notify_on_start",
        )
        self._push_discord_activity()
        return self.public_account(key)

    def stop_recording(self, name: str):
        key = name.lower()
        with self.lock:
            job = self.jobs.get(key)
            acc = self.accounts.get(key) or {}
            if not job:
                return
            if not job.is_running():
                # dead job that never cleaned up — drop it and clear the flag
                self.jobs.pop(key, None)
                if key in self.accounts:
                    self.accounts[key]["recording"] = False
                job = None
            else:
                self._manual_stop.add(key)
                job.request_stop()
        username = acc.get("username", name)
        if job is None:
            self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})
            return
        self.log("info", f"Stopping @{username}…")
        self.broadcast("job", {"username": username, "job": asdict(job.stats)})
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})
        self._push_discord_activity()
        threading.Thread(
            target=self._stop_watchdog, args=(key, job, username), daemon=True
        ).start()

    def _stop_watchdog(self, key: str, job, username: str, timeout: float = 12.0):
        """Make sure a stop really ends the job, even if the network read hangs."""
        thread = getattr(job, "thread", None)
        if thread is not None:
            thread.join(timeout)
        if not job.is_running():
            return
        if job.stats.status == "converting":
            return  # ffmpeg is finishing the file; that is not a hang
        job.stats.status = "stopped"
        job.stats.message = "Stopped"
        with self.lock:
            if self.jobs.get(key) is job:
                self.jobs.pop(key, None)
            if key in self.accounts:
                self.accounts[key]["recording"] = False
        self.log("warn", f"@{username} did not stop cleanly — marked as stopped.")
        self.save()
        self.broadcast("job", {"username": username, "job": asdict(job.stats)})
        self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})

    def stop_all(self):
        for key in list(self.jobs):
            self.stop_recording(key)

    def _note_job_progress(self, key: str, job, stats):
        """Record capture-byte progress for the stuck-job watchdog."""
        progress = getattr(self, "_job_progress", None)
        if progress is None:
            progress = self._job_progress = {}
        ident = id(job) if job is not None else id(self.jobs.get(key))
        try:
            written = int(getattr(stats, "bytes_written", 0) or 0)
        except (TypeError, ValueError):
            written = 0
        entry = progress.get(key)
        if entry is None or entry[0] != ident or entry[1] != written:
            progress[key] = (ident, written, time.time())

    def _note_job_terminal(self, key: str):
        """Bookkeeping shared by terminal job events (caller holds the lock)."""
        self._last_job_end[key] = time.time()
        progress = getattr(self, "_job_progress", None)
        if isinstance(progress, dict):
            progress.pop(key, None)
        next_check = getattr(self, "_next_check", None)
        if isinstance(next_check, dict) and key in self.accounts:
            # Due immediately: the watcher rechecks on its next tick instead
            # of leaving stale live/viewers values (red dot, engine bars) on
            # screen until the account's normal poll deadline. Zero would be
            # treated as unset and phase-spread into the future, so use now.
            next_check[key] = time.time()

    def _reap_stuck_jobs(self):
        """Stop jobs that stopped making progress without ending.

        The recorder thread can block in a socket read or in a paced room
        check (a Retry-After cooldown can sleep for minutes) long after the
        live ended. While it stays alive the batch gate skips live checks
        for the account, so recording + live indicators never clear.
        Requesting a stop wakes paced waits via the API shutdown event and
        lets the recorder save what it captured; the existing stop watchdog
        then guarantees the UI state settles even if the thread stays stuck.
        Converting jobs are exempt: ffmpeg legitimately writes no capture
        bytes while it works.
        """
        now = time.time()
        progress = getattr(self, "_job_progress", None)
        if progress is None:
            return
        stuck = []
        with self.lock:
            jobs = list(self.jobs.items())
            live_ids = {id(job) for _key, job in jobs}
            for key in list(progress):
                if progress[key][0] not in live_ids:
                    progress.pop(key, None)
            for key, job in jobs:
                try:
                    if not job.is_running():
                        continue
                    stats = getattr(job, "stats", None)
                    status = getattr(stats, "status", "")
                    written = int(getattr(stats, "bytes_written", 0) or 0)
                except Exception:
                    continue
                entry = progress.get(key)
                if entry is None or entry[0] != id(job):
                    progress[key] = (id(job), written, now)
                    continue
                if status == "converting":
                    progress[key] = (id(job), written, now)
                    continue
                if status not in ("starting", "recording"):
                    continue
                if written != entry[1]:
                    progress[key] = (id(job), written, now)
                    continue
                try:
                    stall = float(getattr(job, "stall_timeout", 30) or 30)
                except (TypeError, ValueError):
                    stall = 30.0
                budget = max(_STUCK_JOB_PROGRESS_S, 3 * stall)
                if now - entry[2] >= budget:
                    progress.pop(key, None)
                    stuck.append((key, job))
        for key, job in stuck:
            username = self.accounts.get(key, {}).get("username", key)
            self.log(
                "warn",
                f"@{username} recording stopped making progress — "
                "stopping it so the saved footage is kept.",
            )
            job.request_stop()
            threading.Thread(
                target=self._stop_watchdog, args=(key, job, username), daemon=True
            ).start()

    def _on_job_stats(self, key: str, stats, job=None):
        if job is not None and self.jobs.get(key) is not job:
            return  # stats from an abandoned job — the current one owns the UI
        self._note_job_progress(key, job, stats)
        self.broadcast(
            "job",
            {
                "username": self.accounts.get(key, {}).get("username", key),
                "job": asdict(stats),
            },
        )

    def _on_job_event(self, key: str, kind: str, payload: dict, job=None):
        acc = self.accounts.get(key) or {}
        current = self.jobs.get(key)
        superseded = job is not None and current is not job
        if kind == "log":
            self.log("info", payload.get("message", ""))
        elif kind == "error":
            self.log("error", f"@{acc.get('username', key)}: {payload.get('message', '')}")
        elif kind == "job_ended":
            # Terminal event for an automatic job. Its sessions were already
            # accounted for individually by session_saved.
            with self.lock:
                if not superseded:
                    self._note_job_terminal(key)
                    if key in self.accounts:
                        self.accounts[key]["recording"] = False
            self.save()
            self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})
            self.broadcast("stats", {"stats": self.stats_public()})
        elif kind in ("finished", "session_saved"):
            # session_saved is one completed session of a still-running
            # automatic job; both need identical accounting/sidecar work.
            stats = payload.get("stats")
            session = None
            with self.lock:
                if kind == "finished" and not superseded and key in self.accounts:
                    self._note_job_terminal(key)
                # Late terminal events from removed, replaced, or superseded
                # jobs must not recreate/resettle per-account statistics.
                accepts_session = key in self.accounts and not superseded
                if stats and getattr(stats, "elapsed", 0):
                    elapsed = max(0.0, _finite_number(getattr(stats, "elapsed", 0)))
                else:
                    elapsed = 0.0
                if accepts_session:
                    st = self.stats.get(key)
                    if not isinstance(st, dict):
                        st = {"samples": [], "sessions": 0, "seconds": 0.0}
                        self.stats[key] = st
                    if elapsed:
                        st["sessions"] = _safe_nonnegative_int(st.get("sessions")) + 1
                        st["seconds"] = _safe_nonnegative_float(st.get("seconds")) + elapsed
                        started = _finite_number(getattr(stats, "started_at", 0))
                        ended = time.time()
                        session = {
                            "username": acc.get("username", key),
                            "start": started or (ended - elapsed),
                            "end": ended,
                            "seconds": round(elapsed, 1),
                            "status": getattr(stats, "status", ""),
                            "output": getattr(stats, "output_file", "") or "",
                        }
                        self.sessions_log.append(session)
                        self.sessions_log = self.sessions_log[-200:]
                    self.accounts[key]["recording"] = False
            self.save()
            if session and session["status"] == "done" and session["output"]:
                threading.Thread(
                    target=self.create_recording_sidecar,
                    args=(session["output"], dict(acc), asdict(stats)),
                    daemon=True,
                    name="sidecar",
                ).start()
            if accepts_session and stats and stats.status == "done":
                try:
                    self._telemetry_session["completed"] = self._telemetry_session.get("completed", 0) + 1
                except Exception:
                    pass
                self._track_telemetry(
                    "recording_completed",
                    duration_sec=elapsed,
                    size_bytes=getattr(stats, "bytes_written", 0),
                    cdn_index=getattr(stats, "live_url_index", 0),
                    cdn_count=getattr(stats, "live_url_total", 0),
                    username=acc.get("username", key),
                )
                self.log("success", f"Saved recording for @{acc.get('username', key)}.")
                self._notify(
                    "Recording saved",
                    f"@{acc.get('username', key)}: "
                    f"{Path(getattr(stats, 'output_file', '') or '').name}",
                    "done",
                    "notify_on_finish",
                )
            elif accepts_session and stats and stats.status == "error":
                try:
                    from gui.webapp.telemetry import classify_error

                    _kind, _stage, _detail = classify_error(getattr(stats, "message", ""), "recording")
                except Exception:
                    _kind, _stage, _detail = "other", "recording", "unclassified"
                try:
                    self._telemetry_session["failed"] = self._telemetry_session.get("failed", 0) + 1
                except Exception:
                    pass
                self._track_telemetry(
                    "recording_failed",
                    duration_sec=elapsed,
                    error_kind=_kind,
                    error_stage=_stage,
                    error_detail=_detail,
                    cdn_index=getattr(stats, "live_url_index", 0),
                    cdn_count=getattr(stats, "live_url_total", 0),
                    username=acc.get("username", key),
                )
                self._notify(
                    "Recording failed",
                    f"@{acc.get('username', key)}: {getattr(stats, 'message', '')}",
                    "error",
                    "notify_on_error",
                )
            self.broadcast("recordings", {})
            self.broadcast("stats", {"stats": self.stats_public()})
            if not superseded:
                self.broadcast("accounts", {"accounts": self.accounts_public(include_streams=False)})
        self._push_discord_activity()

    # ------------------------------------------------------------------- stats
    def stats_public(self) -> dict:
        with self.lock:
            per = {}
            total_seconds = 0.0
            total_sessions = 0
            global_peak = 0
            for key, st in self.stats.items():
                if key not in self.accounts:
                    continue
                if not isinstance(st, dict):
                    st = {"samples": [], "sessions": 0, "seconds": 0.0}
                seconds = _safe_nonnegative_float(st.get("seconds"))
                sessions = _safe_nonnegative_int(st.get("sessions"))
                total_seconds += seconds
                total_sessions += sessions
                samples = _safe_session_samples(st.get("samples"))[-240:]
                viewers = [int(s[1]) for s in samples]
                peak = max(viewers) if viewers else 0
                global_peak = max(global_peak, peak)
                per[self.accounts.get(key, {}).get("username", key)] = {
                    "samples": samples,
                    "seconds": round(seconds, 1),
                    "sessions": sessions,
                    "peak_viewers": peak,
                    "last_viewers": viewers[-1] if viewers else 0,
                    "sample_count": len(viewers),
                }
            return {
                "total_seconds": round(total_seconds, 1),
                "total_sessions": total_sessions,
                "peak_viewers": global_peak,
                "per_account": per,
                "sessions_log": list(reversed(self.sessions_log[-100:])),
            }

    # -------------------------------------------------------------- recordings
    @staticmethod
    def recording_metadata(path: Path) -> dict:
        """Get duration/fps/size from ffprobe for frame-accurate scrubbing."""
        result = {
            "duration": 0.0,
            "fps": 30.0,
            "frames": 0,
            "width": 0,
            "height": 0,
        }
        if is_pending_delete_path(path):
            return result  # being deleted; do not spawn ffprobe against it
        app = globals().get("STATE")
        ffmpeg = str(app.settings.get("ffmpeg_path") or "ffmpeg") if app is not None else "ffmpeg"
        probe = resolve_ffprobe(ffmpeg)
        if not probe:
            return result  # unresolvable: keep the zero/fps-30 defaults
        try:
            proc = subprocess.run(
                [
                    probe, "-v", "error", "-select_streams", "v:0",
                    "-show_entries",
                    "stream=width,height,r_frame_rate,avg_frame_rate,nb_frames,duration",
                    "-show_entries", "format=duration",
                    "-of", "json", str(path),
                ],
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                timeout=30,
                **_no_window_kwargs(),
            )
            data = json.loads(proc.stdout.decode("utf-8", "replace") or "{}")
            stream = (data.get("streams") or [{}])[0]
            result["width"] = int(stream.get("width") or 0)
            result["height"] = int(stream.get("height") or 0)
            result["frames"] = int(stream.get("nb_frames") or 0)
            rate = stream.get("avg_frame_rate") or stream.get("r_frame_rate") or ""
            if "/" in rate:
                num, den = rate.split("/", 1)
                try:
                    fps = float(num) / float(den) if float(den) else 0.0
                    if fps > 0:
                        result["fps"] = round(fps, 4)
                except (TypeError, ValueError):
                    pass
            duration = float(
                stream.get("duration")
                or (data.get("format") or {}).get("duration")
                or 0
            )
            result["duration"] = duration
            if not result["frames"] and duration and result["fps"]:
                result["frames"] = int(duration * result["fps"])
        except Exception:
            pass
        return result

    @staticmethod
    def _read_sidecar(path: Path) -> dict:
        try:
            return json.loads(path.read_text(encoding="utf-8"))
        except Exception:
            return {}

    def create_recording_sidecar(self, file_path: str, acc: dict, stats: dict):
        """Write a JSON metadata sidecar and a small JPG thumbnail."""
        try:
            path = Path(file_path)
            if not path.is_file() or path.suffix.lower() != ".mp4":
                return
            if not self.safe_recording_path(str(path), must_exist=True):
                return
            if self.is_pending_delete(path):
                return  # deleted while converting; never resurrect sidecars
            data = {
                "username": acc.get("username") or stats.get("username") or "",
                "title": acc.get("title") or "",
                "nickname": acc.get("nickname") or "",
                "room_id": acc.get("room_id") or "",
                "viewers": acc.get("viewers") or 0,
                "likes": acc.get("likes") or 0,
                "recorded_at": stats.get("started_at") or time.time(),
                # Prefer the real media duration: wall-clock elapsed includes
                # startup/reconnect gaps and disagrees with the MP4 timeline.
                "duration": (
                    self.recording_metadata(path).get("duration")
                    or stats.get("elapsed") or 0
                ),
                "bytes": path.stat().st_size,
                "file": path.name,
            }
            _atomic_write_json(path.with_suffix(".json"), data)
            thumb = path.with_suffix(".jpg")
            ffmpeg = str(self.settings.get("ffmpeg_path") or "ffmpeg")
            subprocess.run(
                [
                    ffmpeg, "-y", "-loglevel", "error", "-ss", "1", "-i", str(path),
                    "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "4", str(thumb),
                ],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                timeout=120,
                **_no_window_kwargs(),
            )
            self.log("info", f"Saved metadata and thumbnail for {path.name}.")
            self.broadcast("recordings", {})
        except Exception as e:
            self.log("warn", f"Could not save recording metadata: {e}")

    @staticmethod
    def _is_faststart(path: Path) -> bool:
        """Return True when the MP4 moov index appears before mdat.

        Reading only box headers keeps this cheap even for multi-GB files.
        Files without moov before mdat cannot be seeked by browsers until the
        whole file is downloaded.
        """
        try:
            size = path.stat().st_size
            with open_read_share_delete(path) as fh:
                off = 0
                while off + 8 <= size and off < 8 * 1024 * 1024:
                    fh.seek(off)
                    head = fh.read(8)
                    if len(head) < 8:
                        break
                    box_size = int.from_bytes(head[:4], "big")
                    typ = head[4:8]
                    if box_size == 1:
                        ext = fh.read(8)
                        if len(ext) < 8:
                            break
                        box_size = int.from_bytes(ext, "big")
                    if box_size < 8:
                        break
                    if typ == b"moov":
                        return True
                    if typ == b"mdat":
                        return False
                    off += box_size
            return False
        except OSError:
            return False

    def optimize_recording(self, value: str) -> bool:
        """Remux an MP4 with faststart so it can be seeked immediately."""
        path = self.safe_recording_path(value, must_exist=True)
        if not path or path.suffix.lower() != ".mp4":
            return False
        if self.is_pending_delete(path):
            return False
        if self._is_faststart(path):
            return True
        tmp = path.with_name(path.stem + ".faststart.tmp.mp4")
        try:
            ffmpeg = str(self.settings.get("ffmpeg_path") or "ffmpeg")
            cmd = [
                ffmpeg, "-y", "-loglevel", "error", "-i", str(path),
                "-c", "copy", "-movflags", "+faststart", str(tmp),
            ]
            proc = subprocess.run(
                cmd, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=1800,
                **_no_window_kwargs(),
            )
            if proc.returncode != 0 or not tmp.exists() or tmp.stat().st_size < 1024:
                detail = (proc.stderr or b"").decode("utf-8", "replace")[-400:]
                raise RuntimeError(detail or "ffmpeg failed")
            tmp.replace(path)
            if self._discard_if_pending_delete(path):
                return False
            self.log("success", f"Optimized {path.name} for seeking.")
            self.broadcast("recordings", {})
            return True
        except Exception as e:
            self.log("error", f"Could not optimize {path.name}: {e}")
            try:
                tmp.unlink(missing_ok=True)
            except Exception:
                pass
            return False

    def prune_scrub_proxies(self, keep: Path | None = None) -> int:
        """Bound the disposable scrub-proxy cache.

        Proxies whose recording no longer exists are always removed, as are
        superseded legacy (pre-v2) proxies.  When the rest exceed
        ``SCRUB_PROXY_CACHE_MAX_BYTES``, the oldest are discarded first; they
        simply regenerate the next time that recording is opened.
        """
        bases = {self.output_folder(), ROOT}
        entries: list[tuple[float, Path, int]] = []
        removed = 0
        total = 0
        for base in bases:
            # Proxies sit beside their recordings: per-creator subfolders in
            # the output tree, flat next to legacy app-root recordings.
            recursive = base == self.output_folder() and base != ROOT
            try:
                proxies = list(
                    base.rglob(f"*{SCRUB_PROXY_SUFFIX}")
                    if recursive
                    else base.glob(f"*{SCRUB_PROXY_SUFFIX}")
                )
            except OSError:
                continue
            # Superseded 360p proxies are never served again; reclaim their
            # space instead of leaving indefinite stale cache files behind.
            try:
                legacy_proxies = list(
                    base.rglob(f"*{LEGACY_SCRUB_PROXY_SUFFIX}")
                    if recursive
                    else base.glob(f"*{LEGACY_SCRUB_PROXY_SUFFIX}")
                )
            except OSError:
                legacy_proxies = []
            for legacy in legacy_proxies:
                if legacy.is_symlink():
                    continue
                try:
                    legacy.unlink()
                    removed += 1
                except OSError:
                    pass
            for proxy in proxies:
                if proxy.is_symlink():
                    continue
                source = scrub_proxy_source(proxy)
                try:
                    st = proxy.stat()
                except OSError:
                    continue
                if not source or not source.is_file():
                    try:
                        proxy.unlink()
                        removed += 1
                    except OSError:
                        pass
                    continue
                entries.append((st.st_mtime, proxy, st.st_size))
                total += st.st_size
        if total > SCRUB_PROXY_CACHE_MAX_BYTES:
            for mtime, proxy, size in sorted(entries, key=lambda item: item[0]):
                if total <= SCRUB_PROXY_CACHE_MAX_BYTES:
                    break
                # Never race a proxy another tab just finished generating.
                if time.time() - mtime < 10:
                    continue
                if keep is not None:
                    try:
                        if proxy.samefile(keep):
                            continue
                    except OSError:
                        pass
                try:
                    proxy.unlink()
                except OSError:
                    continue
                total -= size
                removed += 1
        if removed:
            self.log("info", f"Cleared {removed} cached scrub preview(s) to save disk space.")
        return removed

    def build_scrub_proxy(self, value: str) -> bool:
        """Create the cached all-intra proxy used for frame-by-frame scrubbing.

        The proxy is near-native resolution and silent; it is only shown while
        the user drags/step-seeks, then the full-quality recording is restored.
        """
        path = self.safe_recording_path(value, must_exist=True)
        if not path or path.suffix.lower() != ".mp4":
            return False
        if self.is_pending_delete(path):
            return False
        proxy = scrub_proxy_path(path)
        if proxy.is_symlink():
            try:
                proxy.unlink()
            except OSError:
                return False
        if scrub_proxy_ready(path, proxy):
            return True
        self.prune_scrub_proxies(keep=proxy)
        tmp = path.with_name(path.stem + ".scrub.tmp.mp4")
        try:
            ffmpeg = str(self.settings.get("ffmpeg_path") or "ffmpeg")
            cmd = [
                ffmpeg, "-y", "-loglevel", "error", "-nostdin", "-i", str(path),
                "-map", "0:v:0", "-an", "-sn", "-dn",
                # Every frame is a keyframe, so a seek never decodes a GOP.
                # Fit within a 1280 long edge / 720 short edge (native for
                # typical recordings in either orientation), never upscale.
                "-vf", f"scale=w='if(gt(iw,ih),min({SCRUB_PROXY_LANDSCAPE_WIDTH},iw),min({SCRUB_PROXY_PORTRAIT_WIDTH},iw))':h=-2:flags=lanczos",
                "-c:v", "libx264", "-preset", SCRUB_PROXY_PRESET,
                "-crf", str(SCRUB_PROXY_CRF),
                "-g", "1", "-keyint_min", "1", "-sc_threshold", "0",
                "-pix_fmt", "yuv420p", "-fps_mode", "passthrough",
                # Leave headroom for playback/recording on the same machine.
                "-threads", "2", "-movflags", "+faststart", str(tmp),
            ]
            self.log("info", f"Preparing smooth scrubbing for {path.name}…")
            proc = subprocess.run(
                cmd,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.PIPE,
                timeout=SCRUB_PROXY_TIMEOUT_S,
                **_no_window_kwargs(),
            )
            if proc.returncode != 0 or not tmp.exists() or tmp.stat().st_size < 1024:
                detail = (proc.stderr or b"").decode("utf-8", "replace")[-400:]
                raise RuntimeError(detail or "ffmpeg failed")
            tmp.replace(proxy)
            if self.is_pending_delete(path) or not path.is_file():
                # The recording was deleted while its proxy was building;
                # don't leave the freshly published cache behind.
                try:
                    unlink_with_retry(proxy, timeout=0.4)
                except OSError:
                    pass
                return False
            self.log("success", f"Smooth scrubbing ready for {path.name}.")
            return True
        except Exception as e:
            self.log("warn", f"Could not prepare smooth scrubbing for {path.name}: {e}")
            try:
                tmp.unlink(missing_ok=True)
            except OSError:
                pass
            return False

    def repair_timestamps(self, value: str) -> bool:
        """Re-encode an existing recording onto a continuous timeline.

        Needed for files captured before FLV timestamp normalization: they
        contain multi-hour timestamp jumps that show as a frozen frame.
        """
        path = self.safe_recording_path(value, must_exist=True)
        if not path or path.suffix.lower() != ".mp4":
            return False
        if self.is_pending_delete(path):
            return False
        tmp = path.with_name(path.stem + ".repair.tmp.mp4")
        try:
            ffmpeg = str(self.settings.get("ffmpeg_path") or "ffmpeg")
            encoder = resolve_encoder(str(self.settings.get("encoder") or "auto"), ffmpeg)
            cmd = [
                ffmpeg, "-y", "-loglevel", "error", "-i", str(path),
                "-vf", "setpts=N/FRAME_RATE/TB", "-af", "asetpts=N/SR/TB",
                *encoder_args(encoder),
                "-c:a", "aac", "-movflags", "+faststart", str(tmp),
            ]
            self.log("info", f"Repairing {path.name} with {encoder} (GPU when available).")
            proc = subprocess.run(
                cmd, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=7200,
                **_no_window_kwargs(),
            )
            if proc.returncode != 0 or not tmp.exists() or tmp.stat().st_size < 1024:
                detail = (proc.stderr or b"").decode("utf-8", "replace")[-500:]
                raise RuntimeError(detail or "ffmpeg failed")
            tmp.replace(path)
            if self._discard_if_pending_delete(path):
                return False
            self.log("success", f"Repaired timestamps in {path.name}.")
            self.broadcast("recordings", {})
            return True
        except Exception as e:
            self.log("error", f"Could not repair {path.name}: {e}")
            try:
                tmp.unlink(missing_ok=True)
            except Exception:
                pass
            return False

    def optimize_all_recordings(self) -> int:
        """Repair every non-seekable recording; returns the number fixed."""
        fixed = 0
        for rec in self.recordings():
            if not rec.get("faststart") and self.optimize_recording(rec["path"]):
                fixed += 1
        if fixed:
            self.broadcast("recordings", {})
        return fixed

    def recordings(self) -> list[dict]:
        # Match output_folder()/safe_recording_path() so a "~" path resolves the
        # same way everywhere and recordings don't vanish from the UI.
        # Recordings live in per-creator subfolders of the output folder, so
        # discovery recurses there; the app-root legacy location stays flat.
        folder = self.output_folder()
        # Recordings with a queued (deferred) delete are already gone from
        # the user's point of view, even if Windows still has the file.
        pending = self._pending_delete_paths()
        files: dict[str, dict] = {}
        for base in {folder, ROOT}:
            try:
                if not base.exists():
                    continue
                candidates = (
                    base.rglob("*.mp4")
                    if base == folder and base != ROOT
                    else base.glob("*.mp4")
                )
                for p in candidates:
                    # Intermediates created by optimize/repair and the cached
                    # scrub proxy are not user recordings and must never be
                    # listed or deleted as such.
                    if p.name.endswith((".tmp.mp4", SCRUB_PROXY_SUFFIX, LEGACY_SCRUB_PROXY_SUFFIX)):
                        continue
                    try:
                        if str(p.resolve()) in pending:
                            continue
                    except Exception:
                        pass
                    try:
                        st = p.stat()
                        files[str(p)] = {
                            "name": p.name,
                            "path": str(p),
                            "size": st.st_size,
                            "mtime": st.st_mtime,
                            "status": "completed",
                            "extension": p.suffix.lower(),
                            "faststart": self._is_faststart(p),
                            "metadata": self._read_sidecar(p.with_suffix(".json")),
                            "thumbnail": (
                                f"/api/recordings/thumb?path={quote(str(p))}"
                                if p.with_suffix(".jpg").is_file()
                                else ""
                            ),
                        }
                    except Exception:
                        continue
            except Exception:
                continue
        return sorted(files.values(), key=lambda f: f["mtime"], reverse=True)

    def output_folder(self) -> Path:
        """Resolve the configured output directory, tolerating bad settings."""
        raw = self.settings.get("output_dir")
        if not isinstance(raw, (str, Path)):
            raw = DEFAULT_SETTINGS["output_dir"]
        text = str(raw).strip() or DEFAULT_SETTINGS["output_dir"]
        try:
            return user_path(text)
        except (OSError, ValueError, RuntimeError):
            return user_path(DEFAULT_SETTINGS["output_dir"])

    def safe_recording_path(self, value: str, must_exist: bool = False) -> Path | None:
        try:
            # Keep the caller's spelling so paths round-trip through the UI and
            # HTTP API; canonicalisation below is only a security check.
            path = user_path(value)
            root = self.output_folder()
            allowed = path == root or root in path.parents
            # Recordings made before the output folder was configured land next
            # to the app, but only actual video files count — never state,
            # cookies or other files that happen to live in the project root.
            if not allowed and path.parent == ROOT:
                allowed = path.suffix.lower() == ".mp4"
            if not allowed:
                return None
            # Reject symlink escapes: the fully resolved path must still live
            # inside the (likewise resolved) output folder or the app root.
            canonical = path.resolve()
            canonical_root = root.resolve()
            canonical_ok = (
                canonical == canonical_root or canonical_root in canonical.parents
            )
            if not canonical_ok:
                canonical_ok = (
                    canonical.parent == ROOT
                    and canonical.suffix.lower() == ".mp4"
                )
            if not canonical_ok:
                return None
            if must_exist and not path.is_file():
                return None
            return path
        except (OSError, ValueError):
            return None

    def health_public(self) -> dict:
        folder = self.output_folder()
        try:
            usage = shutil.disk_usage(folder if folder.exists() else folder.parent)
            free, total = usage.free, usage.total
        except OSError:
            free = total = 0
        ffmpeg = resolve_ffmpeg(str(self.settings.get("ffmpeg_path") or "ffmpeg"))
        ffmpeg_available = is_ffmpeg_available(ffmpeg)
        choice = str(self.settings.get("encoder") or "auto")
        if ffmpeg_available or choice != "auto":
            try:
                encoder = resolve_encoder(choice, ffmpeg)
            except Exception:
                # Probing runs real subprocess encodes and ends in RuntimeError
                # on machines where the binary exists but cannot run; the health
                # page reports the configured choice instead of failing with 500.
                encoder = choice
        else:
            # No runnable ffmpeg: skip auto-detection entirely and never probe.
            encoder = choice
        return {
            "free_bytes": free,
            "total_bytes": total,
            "free_gb": round(free / (1024 ** 3), 2),
            "ffmpeg_available": ffmpeg_available,
            "encoder": encoder,
            "recording_jobs": sum(1 for job in self.jobs.values() if job.is_running()),
            "accounts": len(self.accounts),
            "live_accounts": sum(1 for a in self.accounts.values() if a.get("live")),
            "output_dir": str(folder),
        }

    def active_recording_paths(self) -> set[str]:
        """Resolved output paths of jobs that are actively writing a file.

        Exposed for the HTTP layer so delete/repair endpoints can apply the
        same protection as retention cleanup.
        """
        paths: set[str] = set()
        with self.lock:
            jobs = list(self.jobs.values())
        for job in jobs:
            try:
                if not job.is_running():
                    continue
                output = getattr(getattr(job, "stats", None), "output_file", "") or ""
                if output:
                    paths.add(str(user_path(output)))
            except Exception:
                continue
        return paths

    # -------------------------------------------------------- pending deletes
    # Windows refuses to unlink a file another program holds open without
    # delete sharing (VLC, Explorer preview, ffmpeg, a second browser tab's
    # player...).  Our own streams no longer block thanks to
    # open_read_share_delete() plus the HTTP layer's before-unlink hook, but
    # a foreign holder can block for as long as it likes.  The delete then
    # succeeds from the user's point of view immediately: a marker file
    # hides the recording everywhere, and a background reaper (swept again
    # on startup) keeps retrying until the lock clears.
    @staticmethod
    def _pending_delete_key(path: Path) -> str:
        try:
            return str(Path(path).expanduser().resolve())
        except Exception:
            return str(path)

    def is_pending_delete(self, path) -> bool:
        """True when ``path`` is queued for a deferred (background) delete."""
        try:
            if is_pending_delete_path(Path(path)):
                return True
            key = self._pending_delete_key(Path(path))
            with self._pending_delete_lock:
                return key in self._pending_deletes
        except Exception:
            return False

    def _call_before_unlink_hook(self, path: Path) -> None:
        hook = getattr(self, "before_unlink_hook", None)
        if callable(hook):
            try:
                hook(Path(path))
            except Exception:
                pass

    def _discover_pending_markers(self) -> dict[str, Path]:
        """Map resolved recording path -> recording for every marker on disk."""
        found: dict[str, Path] = {}
        bases: list[tuple[Path, bool]] = []
        try:
            bases.append((self.output_folder(), True))
        except Exception:
            pass
        bases.append((Path(ROOT), False))
        seen: set[str] = set()
        for base, recursive in bases:
            try:
                base_key = str(Path(base).expanduser().resolve())
            except Exception:
                continue
            if base_key in seen:
                continue
            seen.add(base_key)
            try:
                if not Path(base).is_dir():
                    continue
                markers = (
                    Path(base).rglob(f"*.mp4{PENDING_DELETE_MARKER_SUFFIX}")
                    if recursive
                    else Path(base).glob(f"*.mp4{PENDING_DELETE_MARKER_SUFFIX}")
                )
                for marker in markers:
                    recording = marker.with_name(
                        marker.name[: -len(PENDING_DELETE_MARKER_SUFFIX)]
                    )
                    found[self._pending_delete_key(recording)] = recording
            except OSError:
                continue
        return found

    def _pending_delete_paths(self) -> set[str]:
        """Resolved paths hidden by a marker or an in-memory queued delete."""
        keys = set(self._discover_pending_markers())
        with self._pending_delete_lock:
            keys.update(self._pending_deletes)
        return keys

    def _queue_pending_delete(
        self, path: Path, targets: list[Path] | None = None
    ) -> bool:
        """Queue ``path`` (and its sidecars) for background deletion."""
        path = Path(path)
        key = self._pending_delete_key(path)
        marker = pending_delete_marker(path)
        try:
            if not marker.is_symlink():
                marker.write_text(f"{time.time():.0f}\n", encoding="utf-8")
        except OSError:
            pass  # the in-memory entry below still hides it this session
        with self._pending_delete_lock:
            entry = self._pending_deletes.get(key)
            is_new = entry is None
            if entry is None:
                entry = {"path": path, "targets": []}
                self._pending_deletes[key] = entry
            known = {str(target) for target in entry["targets"]}
            for target in targets or []:
                target = Path(target)
                if str(target) not in known:
                    entry["targets"].append(target)
                    known.add(str(target))
        if is_new:
            self.log(
                "warn",
                f"{path.name} is still in use by another program — "
                "it will finish deleting automatically.",
            )
        self._pending_delete_wake.set()
        self._ensure_pending_delete_thread()
        return is_new

    def _ensure_pending_delete_thread(self) -> threading.Thread:
        thread = getattr(self, "_pending_delete_thread", None)
        if thread is not None and thread.is_alive():
            return thread
        with self._pending_delete_lock:
            thread = self._pending_delete_thread
            if thread is not None and thread.is_alive():
                return thread
            thread = threading.Thread(
                target=self._pending_delete_loop,
                name="pending-delete",
                daemon=True,
            )
            self._pending_delete_thread = thread
        thread.start()
        return thread

    def _pending_delete_loop(self) -> None:
        delay = 1.0
        while True:
            try:
                self._discover_and_queue_pending_markers()
                self.retry_pending_deletes_once()
            except Exception as exc:  # never let the reaper die
                _LOG.debug("Pending-delete sweep failed: %s", exc)
            with self._pending_delete_lock:
                has_pending = bool(self._pending_deletes)
            if has_pending:
                woke = self._pending_delete_wake.wait(delay)
                delay = 1.0 if woke else min(delay * 1.5, 30.0)
            else:
                delay = 1.0
                self._pending_delete_wake.wait()
            self._pending_delete_wake.clear()

    def _discover_and_queue_pending_markers(self) -> int:
        added = 0
        for key, recording in self._discover_pending_markers().items():
            with self._pending_delete_lock:
                queued = key in self._pending_deletes
            if queued:
                continue
            sidecar: dict = {}
            try:
                sidecar_path = recording.with_suffix(".json")
                if sidecar_path.is_file():
                    sidecar = self._read_sidecar(sidecar_path)
            except Exception:
                sidecar = {}
            self._queue_pending_delete(
                recording, recording_sidecar_paths(recording, sidecar)
            )
            added += 1
        return added

    def retry_pending_deletes_once(self) -> int:
        """One pass over the deferred-delete queue; returns completions."""
        with self._pending_delete_lock:
            keys = list(self._pending_deletes)
        removed = 0
        for key in keys:
            with self._pending_delete_lock:
                entry = self._pending_deletes.get(key)
            if not entry:
                continue
            path = Path(entry["path"])
            targets = [Path(target) for target in entry.get("targets") or []]
            self._call_before_unlink_hook(path)
            for target in targets:
                self._call_before_unlink_hook(target)
            remaining: list[Path] = []
            for target in targets:
                _clear_readonly(target)
                try:
                    target.unlink()
                except FileNotFoundError:
                    pass
                except OSError:
                    remaining.append(target)
            main_gone = not os.path.lexists(path)
            if not main_gone:
                _clear_readonly(path)
                try:
                    path.unlink()
                    main_gone = True
                except FileNotFoundError:
                    main_gone = True
                except OSError:
                    main_gone = False
            if not main_gone:
                with self._pending_delete_lock:
                    current = self._pending_deletes.get(key)
                    if current is not None:
                        current["targets"] = remaining
                continue
            if remaining:
                with self._pending_delete_lock:
                    current = self._pending_deletes.get(key)
                    if current is not None:
                        current["targets"] = remaining
                continue
            marker = pending_delete_marker(path)
            try:
                marker.unlink(missing_ok=True)
            except OSError:
                with self._pending_delete_lock:
                    current = self._pending_deletes.get(key)
                    if current is not None:
                        current["targets"] = [marker]
                continue
            with self._pending_delete_lock:
                self._pending_deletes.pop(key, None)
            removed += 1
            self.log("info", f"Finished deleting {path.name} (was still in use).")
            try:
                self.broadcast("recordings", {})
            except Exception:
                pass
        return removed

    def delete_recording_file(
        self, path: Path, sidecar: dict | None = None, *, sync_timeout: float = 3.0
    ) -> str:
        """Delete a recording now, or queue the delete if Windows locks it.

        Returns ``"deleted"`` when the recording is gone, ``"pending"`` when
        another program still holds it open: the recording is then hidden
        everywhere (marker + queue) and the background reaper finishes the
        unlink — sidecars included — as soon as the lock clears.  Either
        way the user-visible delete has happened.
        """
        path = Path(path)
        targets = recording_sidecar_paths(path, sidecar)
        self._call_before_unlink_hook(path)
        for target in targets:
            self._call_before_unlink_hook(target)
        try:
            unlink_with_retry(path, timeout=sync_timeout)
        except FileNotFoundError:
            pass
        except OSError:
            self._queue_pending_delete(path, targets)
            return "pending"
        key = self._pending_delete_key(path)
        with self._pending_delete_lock:
            self._pending_deletes.pop(key, None)
        remaining: list[Path] = []
        for target in targets:
            try:
                unlink_with_retry(target, timeout=0.4)
            except OSError:
                remaining.append(target)
        marker = pending_delete_marker(path)
        try:
            marker.unlink(missing_ok=True)
        except OSError:
            remaining.append(marker)
        if remaining:
            self._queue_pending_delete(path, remaining)
        return "deleted"

    def _discard_if_pending_delete(self, path: Path) -> bool:
        """Honour a queued delete after a job republishes ``path`` in place.

        Optimize/repair end with ``tmp.replace(path)``: if the user deleted
        the recording while ffmpeg was working, that replace would resurrect
        it.  Re-queueing the delete (the marker is still on disk) makes the
        reaper remove the freshly published file instead.
        """
        if not self.is_pending_delete(path):
            return False
        sidecar: dict = {}
        try:
            sidecar_path = Path(path).with_suffix(".json")
            if sidecar_path.is_file():
                sidecar = self._read_sidecar(sidecar_path)
        except Exception:
            sidecar = {}
        self._queue_pending_delete(
            Path(path), recording_sidecar_paths(Path(path), sidecar)
        )
        try:
            self.retry_pending_deletes_once()
        except Exception:
            pass
        return True

    @staticmethod
    def _recording_age(path: Path, recording: dict, sidecar) -> float:
        """Prefer a plausible sidecar ``recorded_at``; fall back to file mtime."""
        if isinstance(sidecar, dict):
            try:
                raw_recorded_at = sidecar.get("recorded_at")
                if not isinstance(raw_recorded_at, bool):
                    recorded_at = float(raw_recorded_at)
                    now = time.time()
                    if (
                        math.isfinite(recorded_at)
                        and recorded_at > 0
                        # Freshly created matching metadata with a bogus epoch
                        # must not override the actual file age. Legacy records
                        # predating 1980 simply fall back to mtime.
                        and recorded_at >= 315532800.0
                        and recorded_at <= now + 300.0
                    ):
                        return recorded_at
            except (TypeError, ValueError, OverflowError):
                pass
        try:
            return float(recording.get("mtime") or path.stat().st_mtime)
        except (OSError, TypeError, ValueError, OverflowError):
            return 0.0

    def cleanup_retention(self) -> int:
        days = _integer(self.settings.get("retention_days"), 0)
        if days <= 0:
            return 0
        cutoff = time.time() - days * 86400
        active = self.active_recording_paths()
        deleted = 0
        output_root = self.output_folder().resolve()
        app_root = ROOT.resolve()
        for recording in self.recordings():
            raw_path = recording.get("path")
            if not isinstance(raw_path, str):
                continue
            path = self.safe_recording_path(raw_path, must_exist=True)
            if not path or path.suffix.lower() != ".mp4":
                continue
            try:
                canonical = path.resolve()
            except (OSError, ValueError):
                continue
            # `recordings()` can list legacy app-root MP4s. Retention may only
            # remove app-generated recordings; arbitrary user media next to the
            # executable (or in app root) is never expired. Everything listed
            # under the configured output directory is eligible.
            in_output = canonical == output_root or output_root in canonical.parents
            legacy_recorder = canonical.parent == app_root and canonical.name.startswith("TK_")
            if not (in_output or legacy_recorder):
                continue
            if path.name.endswith(".tmp.mp4") or str(path) in active:
                continue
            sidecar = self._read_sidecar(path.with_suffix(".json"))
            # Only trust an age from a sidecar that actually describes this
            # recording: an unrelated ``old.json`` must never supply its age.
            valid_sidecar = isinstance(sidecar, dict) and (
                str(sidecar.get("file") or "") == path.name
            )
            if not valid_sidecar:
                sidecar = {}
            age = self._recording_age(path, recording, sidecar)
            if age <= 0 or age >= cutoff:
                continue  # unknown age: never guess and delete user media
            # Re-check ownership immediately before unlink: a recording may
            # have started while this scan was in progress (TOCTOU).
            if str(path) in self.active_recording_paths():
                continue
            try:
                # Only remove sidecars that provably belong to this recording.
                # A still-locked file queues for the background reaper
                # instead of being silently skipped forever.
                self.delete_recording_file(path, sidecar, sync_timeout=0.75)
                deleted += 1
            except Exception as exc:
                _LOG.warning("Could not remove expired recording %s: %s", path, exc)
        if deleted:
            self.log("info", f"Retention cleanup removed {deleted} recording(s).")
            self.broadcast("recordings", {})
        return deleted

    # ---------------------------------------------------------------- watcher
    def start(self) -> bool:
        """Start the background watcher exactly once (called by the launcher)."""
        with self.lock:
            if self._watcher is not None and self._watcher.is_alive():
                return False
            self._stop_watcher.clear()
            self._start_watcher()
        # Finish any deletes a previous session left queued (marker files),
        # then keep the reaper armed for locks released while we run.
        try:
            self._ensure_pending_delete_thread()
        except Exception:
            pass
        # Telemetry is best-effort only: a failure here must never stop the app.
        try:
            if self._telemetry() is None:
                self._telemetry_client = self._make_telemetry_client()
            client = self._telemetry()
            if client is not None:
                client.start()
                client.app_started()
        except Exception:
            pass
        # Same for Rich Presence: connect in the background when the
        # opt-in setting is on; never block or fail startup.
        try:
            self.refresh_discord_presence()
        except Exception:
            pass
        return True

    def _start_watcher(self):
        def loop():
            started = time.time()
            last_cleanup_cycle = 0
            last_sweep_cycle = 0
            last_stats_flush = 0.0
            while not self._stop_watcher.is_set():
                self._ensure_initial_phases()
                interval = self._poll_interval()
                tick = max(1, min(10, interval, _integer(
                    self.settings.get("scheduler_tick_s"), 10
                )))
                if self._stop_watcher.wait(tick):
                    break
                # Cycles are still one poll interval long, so the every-10th
                # full gate keeps its original ~10*interval cadence even though
                # the scheduler wakes more often to catch individually due
                # accounts (each with its own stable phase).
                cycle = 1 + int((time.time() - started) // interval)
                full_sweep = (cycle % 10 == 0) and (cycle != last_sweep_cycle)
                try:
                    # Keep the Discord status in step with job/preview
                    # changes even when no event fired (dedupe inside).
                    self._push_discord_activity()
                    if cycle != last_cleanup_cycle:
                        last_cleanup_cycle = cycle
                        self.cleanup_retention()
                    # Backstop first: a wedged job must not keep the account
                    # excluded from live checks (or the UI showing recording).
                    self._reap_stuck_jobs()
                    # Reconcile first: a live account without a job is the one
                    # state that must never survive a scheduler tick.
                    self._reconcile_auto_recordings()
                    if self._check_all_cycle(
                        automatic=True, cycle=cycle, full_sweep=full_sweep
                    ) and full_sweep:
                        last_sweep_cycle = cycle
                    # Poll results/stats must not vanish on an abrupt exit.
                    if time.time() - last_stats_flush >= _STATS_FLUSH_INTERVAL_S:
                        last_stats_flush = time.time()
                        self.save()
                except Exception as e:
                    self.log("warn", f"Watcher error: {e}")
            self.save()

        self._watcher = threading.Thread(target=loop, daemon=True, name="watcher")
        self._watcher.start()

    def shutdown(self):
        # Clear the Discord status first so it does not linger after exit.
        try:
            discord = getattr(self, "_discord_client", None)
            if discord is not None:
                discord.shutdown()
                self._discord_client = None
        except Exception:
            pass
        try:
            client = self._telemetry()
            if client is not None:
                try:
                    client.app_shutdown()
                except Exception:
                    pass
                try:
                    client.stop(flush_timeout_s=2.0)
                except Exception:
                    pass
                self._telemetry_client = None
        except Exception:
            pass
        self._stop_watcher.set()
        watcher = self._watcher
        if watcher is not None and watcher is not threading.current_thread():
            # Let the watcher finish its own write before we return, so a
            # caller can safely tear down its state directory right after.
            watcher.join(timeout=2.0)
        self.stop_all()
        self.save()
        try:
            # Cached media proxy sessions hold open sockets; release them all
            # when the application shuts down.
            from gui.webapp.stream import close_sessions as _close_media_sessions

            _close_media_sessions()
        except Exception:
            pass
        try:
            close_live_api_pool()
        except Exception:
            pass
        try:
            # Keep a consistent recovery snapshot of the state the app just
            # wrote; the next start can restore from it if the live database
            # was lost or quarantined in the meantime.
            self._write_state_backup()
        except Exception:
            pass
        try:
            self.storage.close()
        except Exception:
            pass


STATE = AppState()
