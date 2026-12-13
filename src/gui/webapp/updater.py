"""GitHub Releases update checker and one-click updater.

Restored (adapted) from the v7.7.5 implementation that was removed in v7.7.6.

The app is shipped as a portable PyInstaller *onedir* folder. Releases publish a
single ``TikTokLiveRecorder-vX.Y.Z-win64.zip`` asset, so an update is just:

1. ask ``/releases/latest`` for the newest tag, zip and matching ``.sha256``
   checksum asset,
2. stream the zip into the per-user app-data folder while hashing it,
3. refuse to stage anything unless the digest matches the published checksum,
   every archive entry passes a containment check, and the host is allow-listed,
4. when the user clicks **Restart**, hand off to a Windows batch helper
   that waits for this process to exit, copies the staged files over the
   installed folder and relaunches it.

Nothing is written into the installed folder while the app is running, and the
update source is always HTTPS with the asset host verified. A release without a
checksum file is never installable: an unsigned, unverifiable package is exactly
how a fake "update" can deliver malware. Source checkouts can check for updates
but cannot replace themselves, so ``can_install`` is false outside a frozen
build (the UI falls back to the **Open release** link there).
"""
from __future__ import annotations

import hashlib
import hmac
import os
import re
import shutil
import stat
import subprocess
import sys
import threading
import time
import zipfile
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import urlparse

import requests

from gui.webapp.paths import APP_DATA_DIR, ensure_app_data_dir
from utils.enums import Info
from utils.logger_manager import logger

__all__ = ["UPDATER", "UpdateManager", "is_newer_version", "parse_version"]

# Canonical slug (the repo was renamed from TikTokLiveRecorderStudio; GitHub
# redirects the old name, but the updater should not rely on that).
REPO = "fervids/Live-Recorder-Studio"
API_URL = f"https://api.github.com/repos/{REPO}/releases/latest"
RELEASES_URL = f"https://github.com/{REPO}/releases"
EXE_NAME = "TikTokLiveRecorder.exe"
ASSET_RE = re.compile(r"^TikTokLiveRecorder-v(\d+\.\d+\.\d+)-win64\.zip$", re.I)
CHECKSUM_ASSET_RE = re.compile(
    r"^TikTokLiveRecorder-v(\d+\.\d+\.\d+)-win64\.zip\.sha256$", re.I
)
PACKAGE_RE = re.compile(r"^TikTokLiveRecorder-v(\d+\.\d+\.\d+)-win64$", re.I)
VERSION_RE = re.compile(r"^v?(\d+)\.(\d+)\.(\d+)$", re.I)
DIGEST_RE = re.compile(r"^[0-9a-f]{64}$", re.I)
# Only these entries may appear at the root of a release archive. Everything
# else must live under the versioned package folder or ``_internal``. Kept
# current with scripts/build.bat's staged layout (exe + README.txt +
# licenses\ + _internal\) so a flat archive stages as well as the usual
# folder-wrapped one.
SAFE_TOP_LEVEL = frozenset({
    "_internal",
    "licenses",
    EXE_NAME,
    "LICENSE",
    "LICENSE.txt",
    "FFMPEG-LICENSE.txt",
    "FFMPG-LICENSE",
    "README.md",
    "README.txt",
    "live-recorder-studio-logo.png",
    "live-recorder-studio-logo.svg",
})
# Top-level folders whose nested entries are expected in a flat archive.
_SAFE_NESTED_TOP = frozenset({"_internal", "licenses"})

UPDATE_DIR = APP_DATA_DIR / "updates"
STAGING_DIR = UPDATE_DIR / "staging"
PART_PATH = UPDATE_DIR / "release.zip.part"
BATCH_PATH = UPDATE_DIR / "apply-update.bat"
LOG_PATH = UPDATE_DIR / "updater.log"

CHECK_TIMEOUT = (5, 12)
DOWNLOAD_TIMEOUT = (10, 60)
CHUNK_BYTES = 64 * 1024
MAX_ASSET_BYTES = 300 * 1024 * 1024
MAX_CHECKSUM_BYTES = 8 * 1024
CHECK_COOLDOWN_S = 60
# Archive-extraction bounds: a zip whose entries claim far more than the
# release could ever expand to (zip bomb) or an absurd entry count is refused
# before anything is written to disk.
MAX_ENTRIES = 100_000
MAX_UNCOMPRESSED_BYTES = 2 * 1024 * 1024 * 1024
# Windows reserved device names: never valid as path components of a file the
# installer writes, and extracting one can silently swallow or misdirect data.
_DEVICE_NAMES = frozenset(
    {"CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"}
    | {f"COM{d}" for d in range(10)}
    | {f"LPT{d}" for d in range(10)}
)

# GitHub release assets redirect to one of their own CDN hosts. Both names
# occur in the wild (the newer releases use release-assets.githubusercontent.com).
_ALLOWED_HOSTS = {
    "github.com",
    "objects.githubusercontent.com",
    "release-assets.githubusercontent.com",
    "github-releases.githubusercontent.com",
}
_ACTIVE_STATES = ("downloading", "staging", "ready", "restarting")
# CREATE_NO_WINDOW only. DETACHED_PROCESS must NOT be combined in: a
# detached cmd's console children (tasklist in the wait loop above all)
# hang indefinitely, so the helper would never copy or relaunch anything.
# CREATE_NO_WINDOW gives the helper subtree its own hidden console, which
# is enough for it to outlive this (GUI) process on Windows.
_HELPER_CREATION_FLAGS = getattr(subprocess, "CREATE_NO_WINDOW", 0)


def parse_version(value) -> tuple[int, int, int] | None:
    """Return ``(major, minor, patch)`` for ``vX.Y.Z`` / ``X.Y.Z``."""
    match = VERSION_RE.match(str(value or "").strip())
    if not match:
        return None
    return tuple(int(part) for part in match.groups())


def is_newer_version(candidate, current) -> bool:
    """True when ``candidate`` is a strictly newer release than ``current``."""
    new = parse_version(candidate)
    old = parse_version(current)
    if new is None or old is None:
        return False
    return new > old


class UpdateManager:
    """Small thread-safe state machine shared by the API and the UI."""

    def __init__(self):
        self._lock = threading.RLock()
        self._status = self._blank_status()
        self._last_check = 0.0
        self._package: Path | None = None
        self._restarting = False
        self._private_url = ""
        self._private_checksum_url = ""
        # Snapshot of the install job claimed by start_install, and the state
        # a claimed check must fall back to when it is throttled away.
        self._install_job: tuple | None = None
        self._state_before_check = "idle"

    # -------------------------------------------------------------- status
    @staticmethod
    def _blank_status() -> dict:
        return {
            "state": "idle",
            "version": str(Info.VERSION),
            "available": False,
            "latest": "",
            "tag": "",
            "notes": "",
            "url": RELEASES_URL,
            "asset": "",
            "size": 0,
            "published_at": "",
            "progress": 0,
            "can_install": bool(getattr(sys, "frozen", False)),
            "error": "",
        }

    def status(self) -> dict:
        with self._lock:
            result = dict(self._status)
        result["version"] = str(Info.VERSION)
        result["can_install"] = bool(getattr(sys, "frozen", False))
        return result

    def _set(self, **changes):
        with self._lock:
            self._status.update(changes)
            snapshot = dict(self._status)
        self._broadcast("update_status", {"update": snapshot})
        return snapshot

    @staticmethod
    def _broadcast(kind: str, payload: dict):
        """Notify SSE subscribers. Imported lazily to avoid an import cycle."""
        try:
            from gui.webapp.state import STATE

            STATE.broadcast(kind, payload)
        except Exception as exc:  # a UI notification must never break an update
            logger.warning("Update notification failed: %s", exc)

    @staticmethod
    def _save_last_check() -> None:
        try:
            from gui.webapp.state import STATE

            with STATE.lock:
                STATE.settings["update_last_check"] = datetime.now(timezone.utc).isoformat()
                STATE.save()
        except Exception as exc:
            logger.warning("Could not persist last update check: %s", exc)

    @staticmethod
    def _recordings_active() -> bool:
        try:
            from gui.webapp.state import STATE

            return any(job.is_running() for job in STATE.jobs.values())
        except Exception as exc:
            # Fail closed, mirroring the server's recording guard: if we
            # cannot prove nothing is recording, refuse to swap files out
            # from under a recording that may exist.
            logger.warning("Could not verify recordings before updating: %s", exc)
            return True

    @staticmethod
    def _asset_size(value) -> int:
        """Sanitize an untrusted asset ``size``: unknown/invalid becomes 0.

        The published SHA-256 remains the integrity gate; a garbage size must
        never crash the check (``int(float('inf'))`` raises OverflowError) or
        poison progress math with a negative/bool value.
        """
        if isinstance(value, bool):
            return 0
        try:
            size = int(value)
        except (TypeError, ValueError, OverflowError):
            return 0
        if size < 0 or size > MAX_ASSET_BYTES:
            return 0
        return size

    @staticmethod
    def _release_page_url(value) -> str:
        """Accept only this repo's GitHub release pages as the banner link.

        Anything else in the API payload (including a ``javascript:`` URL)
        falls back to the canonical releases page, so the UI can never be
        handed a navigable URL the updater did not vet.
        """
        url = str(value or "")
        parsed = urlparse(url)
        if (
            UpdateManager._allowed_url(url)
            and parsed.hostname == "github.com"
            and parsed.path.lower().startswith(f"/{REPO.lower()}/releases")
        ):
            return url
        return RELEASES_URL

    @staticmethod
    def _version_of_asset(name: str, pattern: re.Pattern):
        """Version tuple named by a release asset/package name, or None."""
        match = pattern.match(str(name or ""))
        if not match:
            return None
        return parse_version(match.group(1))

    @staticmethod
    def _safe_unlink(path: Path) -> None:
        """Best-effort delete: a locked file must never mask the real error."""
        try:
            path.unlink(missing_ok=True)
        except OSError as exc:
            logger.warning("Could not remove %s: %s", path, exc)

    def _clear_private_urls(self) -> None:
        with self._lock:
            self._private_url = ""
            self._private_checksum_url = ""

    @staticmethod
    def _allowed_url(url: str) -> bool:
        """Only HTTPS downloads from GitHub's own hosts are ever requested."""
        parsed = urlparse(str(url or ""))
        return parsed.scheme == "https" and parsed.hostname in _ALLOWED_HOSTS

    @classmethod
    def _find_asset(cls, data: dict, pattern: re.Pattern) -> dict | None:
        """Pick the single HTTPS release asset matching ``pattern``."""
        for item in data.get("assets") or []:
            if (
                isinstance(item, dict)
                and pattern.match(str(item.get("name") or ""))
                and cls._allowed_url(item.get("browser_download_url"))
            ):
                return item
        return None

    @staticmethod
    def parse_checksum(text: str, asset_name: str) -> str:
        """Parse a ``sha256sum``-style line and return the expected digest.

        Both ``<hash>  <name>`` (what the build produces) and a bare hash are
        accepted; the ``*<name>`` binary-mode marker and a directory prefix on
        the name are tolerated. The file must hold exactly one non-empty line
        naming the package we are about to install, so a checksum file for a
        different asset (or a padded multi-line file) can never authorize this
        download. The digest itself must still match the downloaded bytes, so
        these tolerances change nothing about what gets trusted.
        """
        lines = [
            line.strip()
            for line in str(text or "").lstrip("\ufeff").splitlines()
            if line.strip()
        ]
        if not lines:
            raise ValueError("Checksum file is empty")
        if len(lines) > 1:
            raise ValueError("Checksum file has unexpected contents")
        fields = lines[0].split()
        if len(fields) == 1:
            digest, name = fields[0], asset_name
        elif len(fields) == 2:
            digest = fields[0]
            name = fields[1].lstrip("*").replace("\\", "/").rsplit("/", 1)[-1]
        else:
            raise ValueError("Checksum file has unexpected contents")
        if not DIGEST_RE.fullmatch(digest):
            raise ValueError("Checksum file does not contain a SHA-256 digest")
        if name != asset_name:
            raise ValueError("Checksum file names a different release asset")
        return digest.lower()

    @staticmethod
    def _download_checksum(url: str, asset_name: str) -> str:
        """Fetch and validate the published checksum for ``asset_name``.

        Streamed with a hard size cap so a hostile or broken endpoint cannot
        make us buffer an unbounded body before the size check runs.
        """
        if not UpdateManager._allowed_url(url):
            raise ValueError("Checksum URL is not an allowed HTTPS host")
        raw = bytearray()
        with requests.get(url, timeout=CHECK_TIMEOUT, stream=True) as response:
            response.raise_for_status()
            if urlparse(response.url).hostname not in _ALLOWED_HOSTS:
                raise ValueError("Checksum came from an unexpected host")
            for chunk in response.iter_content(8192):
                if not chunk:
                    continue
                raw += chunk
                if len(raw) > MAX_CHECKSUM_BYTES:
                    raise ValueError("Checksum file has an unexpected size")
        if not raw:
            raise ValueError("Checksum file has an unexpected size")
        # utf-8-sig accepts plain ASCII (what the build writes) plus a BOM.
        return UpdateManager.parse_checksum(raw.decode("utf-8-sig"), asset_name)

    # --------------------------------------------------------------- check
    def check(self, current=None, force=False) -> dict:
        """Query GitHub once (optionally throttled) and return the new status."""
        current = str(current or Info.VERSION)
        now = time.monotonic()
        if not force and now - self._last_check < CHECK_COOLDOWN_S:
            if self._status["state"] == "checking":
                # start_check claimed this check but the throttle says no:
                # hand the state back instead of stranding it on "checking".
                self._set(state=self._state_before_check or "idle", error="", progress=0)
            return self.status()
        if self._status["state"] in _ACTIVE_STATES:
            return self.status()

        self._last_check = now
        status = self._set(state="checking", error="", progress=0, version=current)
        try:
            response = requests.get(
                API_URL,
                timeout=CHECK_TIMEOUT,
                headers={
                    "Accept": "application/vnd.github+json",
                    "User-Agent": "TikTokLiveRecorder-Studio",
                },
            )
            response.raise_for_status()
            if urlparse(str(getattr(response, "url", "") or "")).hostname != "api.github.com":
                raise ValueError("Release response came from an unexpected host")
            data = response.json()
            if not isinstance(data, dict):
                raise ValueError("Unexpected release response")

            tag = str(data.get("tag_name") or "").strip()
            latest = parse_version(tag)
            if latest is None:
                raise ValueError("Release tag is not a version number")

            asset = self._find_asset(data, ASSET_RE)
            checksum_asset = self._find_asset(data, CHECKSUM_ASSET_RE)
            # The tag must be the version the assets actually name: a release
            # tagged v8 whose zip is v7 must not pose as an upgrade to v8.
            if asset and self._version_of_asset(asset.get("name"), ASSET_RE) != latest:
                asset = None
            if checksum_asset and (
                self._version_of_asset(checksum_asset.get("name"), CHECKSUM_ASSET_RE)
                != latest
            ):
                checksum_asset = None
            newest = is_newer_version(tag, current)
            base = {
                "latest": ".".join(str(n) for n in latest),
                "tag": tag,
                "notes": str(data.get("body") or "")[:4000],
                "published_at": str(data.get("published_at") or ""),
                "url": self._release_page_url(data.get("html_url")),
                "asset": str(asset.get("name") or "") if asset else "",
                "size": self._asset_size(asset.get("size")) if asset else 0,
                "download_url": str(asset.get("browser_download_url") or "") if asset else "",
                "checksum_url": (
                    str(checksum_asset.get("browser_download_url") or "")
                    if checksum_asset else ""
                ),
                "version": current,
            }
            # Direct asset URLs are kept private: the UI only needs the release
            # page, and nothing unauthenticated should be handed to the browser.
            # They are kept only for a release that is actually installable;
            # every other outcome clears any previously remembered URLs so a
            # later install can never act on stale release metadata.
            installable = bool(newest and asset and checksum_asset)
            download_url = base.pop("download_url")
            checksum_url = base.pop("checksum_url")
            with self._lock:
                self._private_url = download_url if installable else ""
                self._private_checksum_url = checksum_url if installable else ""
            self._save_last_check()

            if not newest:
                self._set(state="up_to_date", available=False, progress=100, **base)
                return self.status()
            if not asset:
                self._set(
                    state="unavailable",
                    available=True,
                    error="No Windows package was attached to the release.",
                    **base,
                )
                return self.status()
            if not checksum_asset:
                self._set(
                    state="unavailable",
                    available=False,
                    error=(
                        "The release has no published SHA-256 checksum, so it "
                        "cannot be installed safely. Download it manually only "
                        "from the official release page."
                    ),
                    **base,
                )
                return self.status()

            self._set(state="available", available=True, progress=0, **base)
            self._broadcast("update_available", {"update": self.status()})
            return self.status()
        except Exception as exc:
            # Any failure (network, malformed JSON, an unconvertible size…)
            # lands in the same terminal state: a checker thread dying with
            # an uncaught exception would strand the UI on "checking".
            logger.warning("Update check failed: %s", exc)
            self._clear_private_urls()
            return self._set(
                state="error",
                available=False,
                error="Could not check for updates. Try again later.",
            )

    def start_check(self, current=None, force=True) -> dict:
        with self._lock:
            if self._status["state"] in _ACTIVE_STATES + ("checking",):
                return dict(self._status)
            # Claim "checking" synchronously so concurrent callers (double
            # click, API spam) cannot each spawn a duplicate GitHub query.
            self._state_before_check = self._status["state"]
            self._status["state"] = "checking"
        try:
            threading.Thread(
                target=self.check, args=(current, force), daemon=True, name="update-check"
            ).start()
        except Exception as exc:
            logger.warning("Could not start update check: %s", exc)
            with self._lock:
                self._status["state"] = self._state_before_check or "idle"
        return self.status()

    # ------------------------------------------------------------- install
    def start_install(self, current=None) -> dict:
        """Begin a background download + stage. Only frozen builds can apply it."""
        with self._lock:
            if self._status["state"] in _ACTIVE_STATES:
                return dict(self._status)
            available = bool(self._status.get("available"))
            asset_name = str(self._status.get("asset") or "")
            size = self._asset_size(self._status.get("size"))
            url = self._private_url
            checksum_url = self._private_checksum_url
        if not getattr(sys, "frozen", False):
            return self._set(
                state="error",
                error="Automatic updates work in the installed Windows app only.",
            )
        asset_version = self._version_of_asset(asset_name, ASSET_RE)
        current_version = parse_version(current) or parse_version(Info.VERSION)
        if (
            not available
            or not asset_name
            or not url
            or not checksum_url
            or asset_version is None
            or current_version is None
            or asset_version <= current_version
        ):
            return self._set(
                state="error",
                error="No verified update is ready to install.",
            )
        if self._recordings_active():
            return self._set(
                state="available",
                error="Stop active recordings before installing an update.",
            )
        # Claim the job (its snapshot of URLs/size) and flip to "downloading"
        # atomically under the lock, all before spawning the worker: a
        # fast-failing worker must never be overwritten back to "downloading"
        # by this caller, and a concurrent caller must never spawn a second
        # worker racing on the same part file and staging directory.
        with self._lock:
            if self._status["state"] in _ACTIVE_STATES:
                return dict(self._status)
            self._install_job = (url, checksum_url, asset_name, size)
            self._status.update(state="downloading", progress=0, error="")
            snapshot = dict(self._status)
        self._broadcast("update_status", {"update": snapshot})
        try:
            threading.Thread(
                target=self._install_worker, args=(current,), daemon=True, name="update-install"
            ).start()
        except Exception as exc:
            logger.warning("Could not start update installer: %s", exc)
            with self._lock:
                self._install_job = None
            return self._set(
                state="available",
                error="Could not start the update. Try again.",
            )
        return self.status()

    def _install_worker(self, current=None) -> None:
        with self._lock:
            job = self._install_job
            self._install_job = None
            if job is None:
                job = (
                    self._private_url,
                    self._private_checksum_url,
                    str(self._status.get("asset") or ""),
                    self._asset_size(self._status.get("size")),
                )
        url, checksum_url, asset_name, expected = job
        try:
            if (
                not self._allowed_url(url)
                or not self._allowed_url(checksum_url)
                or not asset_name
            ):
                raise ValueError("Release metadata is incomplete or not HTTPS")
            ensure_app_data_dir()
            UPDATE_DIR.mkdir(parents=True, exist_ok=True)

            self._set(state="downloading", progress=0, error="")
            expected_digest = self._download_checksum(checksum_url, asset_name)

            written = 0
            reported = -1
            digest = hashlib.sha256()
            with requests.get(url, stream=True, timeout=DOWNLOAD_TIMEOUT) as response:
                response.raise_for_status()
                if urlparse(response.url).hostname not in _ALLOWED_HOSTS:
                    raise ValueError("Update asset came from an unexpected host")
                with PART_PATH.open("wb") as handle:
                    for chunk in response.iter_content(CHUNK_BYTES):
                        if not chunk:
                            continue
                        written += len(chunk)
                        if written > MAX_ASSET_BYTES:
                            raise ValueError("Update package is too large")
                        digest.update(chunk)
                        handle.write(chunk)
                        # Download occupies progress 0-90 (staging is 92,
                        # ready is 100); broadcast only on whole-% changes.
                        if expected:
                            pct = min(90, written * 90 // expected)
                            if pct != reported:
                                reported = pct
                                self._set(state="downloading", progress=pct)
            if written == 0:
                raise ValueError("Update package is empty")
            if expected and written != expected:
                raise ValueError("Update package size does not match the release")
            if not hmac.compare_digest(digest.hexdigest(), expected_digest):
                raise ValueError("Update package failed SHA-256 verification")

            self._set(state="staging", progress=92)
            package = self._stage(PART_PATH)
            with self._lock:
                self._package = package
            # The verified zip has served its purpose; do not leave a second
            # full copy of the release sitting in the updates folder.
            self._safe_unlink(PART_PATH)
            self._set(state="ready", progress=100)
            self._broadcast("update_ready", {"update": self.status()})
            logger.info("Update %s staged at %s", self._status.get("latest"), package)
            # No automatic restart: the UI shows a Restart button and the swap
            # only happens when the user clicks it, so the app never exits or
            # replaces its own files unprompted.
        except Exception as exc:
            logger.warning("Update installation failed: %s", exc)
            # Never leave an unverified archive (or a half-extracted staging
            # tree) behind where a later run or a local process could pick it
            # up as trusted. Cleanup itself must never mask the real failure
            # or strand the state machine mid-download.
            self._safe_unlink(PART_PATH)
            try:
                shutil.rmtree(STAGING_DIR, ignore_errors=True)
            except Exception as cleanup_exc:  # pragma: no cover - rmtree is guarded
                logger.warning("Could not clean update staging: %s", cleanup_exc)
            with self._lock:
                self._package = None
                retryable = bool(
                    self._status.get("available")
                    and self._status.get("asset")
                    and self._private_checksum_url
                )
            self._set(
                state="available" if retryable else "error",
                error="Download failed verification. Nothing was installed.",
            )

    @staticmethod
    def _validate_entry_name(name: str) -> list:
        """Return safe path parts for one archive entry or raise ValueError."""
        parts = name.replace("\\", "/").split("/")
        if (
            not name
            or name.startswith(("/", "\\"))
            or re.match(r"^[A-Za-z]:", name)
        ):
            raise ValueError("Unsafe path in update archive")
        for part in parts:
            if not part:
                continue  # '//' or the trailing component of a directory entry
            if (
                part in (".", "..")
                # Windows silently strips trailing dots/spaces, so ".. .",
                # "..." and the like must not smuggle a parent reference (or
                # a different filename than the one validated) past us.
                or part.endswith((" ", "."))
                # A colon anywhere else names an NTFS alternate data stream
                # (or a nested drive-relative path) rather than a plain file.
                or ":" in part
                or any(ord(char) < 0x20 for char in part)
                or part.split(".", 1)[0].upper() in _DEVICE_NAMES
            ):
                raise ValueError("Unsafe path in update archive")
        return parts

    @staticmethod
    def _stage(archive: Path) -> Path:
        """Validate and extract a release zip; return its package root.

        Every entry is validated before anything is extracted, and any
        failure removes the whole staging tree: a rejected or half-extracted
        archive must never linger where it could be mistaken for a staged,
        verified update.
        """
        if STAGING_DIR.is_dir():
            shutil.rmtree(STAGING_DIR)
        elif STAGING_DIR.exists():
            STAGING_DIR.unlink()
        STAGING_DIR.mkdir(parents=True, exist_ok=True)
        try:
            try:
                with zipfile.ZipFile(archive) as bundle:
                    infos = bundle.infolist()
                    if len(infos) > MAX_ENTRIES:
                        raise ValueError("Update archive has too many entries")
                    total = sum(
                        info.file_size for info in infos if not info.is_dir()
                    )
                    if total > MAX_UNCOMPRESSED_BYTES:
                        raise ValueError(
                            "Update archive is too large when extracted"
                        )
                    seen = set()
                    for info in infos:
                        name = info.filename
                        parts = UpdateManager._validate_entry_name(name)
                        key = "/".join(parts).rstrip("/").casefold()
                        if key in seen:
                            raise ValueError("Duplicate entry in update archive")
                        seen.add(key)
                        if info.flag_bits & 0x1:
                            raise ValueError(
                                "Update archive contains an encrypted entry"
                            )
                        if stat.S_ISLNK(info.external_attr >> 16):
                            raise ValueError(
                                "Update archive contains a symbolic link"
                            )
                        top = parts[0]
                        if top not in SAFE_TOP_LEVEL and not PACKAGE_RE.match(top):
                            raise ValueError("Unexpected entry in update archive")
                        if (
                            len(parts) > 1
                            and top not in _SAFE_NESTED_TOP
                            and not PACKAGE_RE.match(top)
                        ):
                            raise ValueError(
                                "Unexpected nested entry in update archive"
                            )
                    bundle.extractall(STAGING_DIR)
            except (zipfile.BadZipFile, zipfile.LargeZipFile) as exc:
                raise ValueError("Update archive is not a valid zip file") from exc

            children = list(STAGING_DIR.iterdir())
            roots = [
                path for path in children
                if path.is_dir() and PACKAGE_RE.match(path.name)
            ]
            stray_files = [
                path for path in children
                if path.is_file() and PACKAGE_RE.match(path.name)
            ]
            if stray_files:
                raise ValueError("Update archive does not contain the application")
            if roots:
                # A folder-wrapped archive must be exactly one package folder
                # holding the exe; a mixed layout (package folder *and* flat
                # files) is ambiguous and fails closed rather than copying
                # stray top-level junk into the install folder.
                if len(roots) == 1 and (roots[0] / EXE_NAME).is_file():
                    return roots[0]
                raise ValueError("Update archive does not contain the application")
            if (STAGING_DIR / EXE_NAME).is_file():
                return STAGING_DIR
            raise ValueError("Update archive does not contain the application")
        except BaseException:
            shutil.rmtree(STAGING_DIR, ignore_errors=True)
            raise

    # ------------------------------------------------------------- restart
    def request_restart(self) -> dict:
        """Launch the swap helper and exit so files can be replaced."""
        with self._lock:
            if self._restarting or self._status["state"] != "ready":
                return dict(self._status)
            package = self._package
            self._restarting = True
        if package is None or not package.is_dir():
            self._restarting = False
            return self._set(state="error", error="Staged update is missing. Try again.")
        if self._recordings_active():
            self._restarting = False
            return self._set(
                state="ready",
                error="A recording is still running. Use Restart when it finishes.",
            )
        if os.name != "nt":
            self._restarting = False
            return self._set(state="error", error="Automatic restart needs Windows.")
        try:
            contained = package.resolve().is_relative_to(STAGING_DIR.resolve())
        except (OSError, RuntimeError):
            contained = False
        if not contained:
            # Only a directory _stage produced may ever be copied over the
            # install folder; anything else is not a staged update.
            self._restarting = False
            return self._set(state="error", error="Staged update is missing. Try again.")

        target = Path(sys.executable).resolve().parent
        exe = target / EXE_NAME
        if not exe.is_file():
            self._restarting = False
            return self._set(state="error", error="Installed application was not found.")

        try:
            ensure_app_data_dir()
            UPDATE_DIR.mkdir(parents=True, exist_ok=True)
            BATCH_PATH.write_text(
                self._batch_script(target, package, exe, os.getpid()),
                encoding="utf-8",
            )
            subprocess.Popen(
                ["cmd", "/c", str(BATCH_PATH)],
                cwd=str(target),
                creationflags=_HELPER_CREATION_FLAGS,
                close_fds=True,
            )
        except Exception as exc:
            self._restarting = False
            logger.warning("Could not start update helper: %s", exc)
            # Transient (helper could not launch): stay ready so the user can
            # simply click Restart again instead of re-downloading.
            return self._set(
                state="ready", error="Could not start the updater. Try again."
            )

        self._set(state="restarting", progress=100)
        logger.info("Update helper started; exiting for file replacement.")
        # Best-effort flush before the hard exit below bypasses launcher
        # shutdown; state.save() locks internally.
        try:
            from gui.webapp.state import STATE

            STATE.save()
        except Exception as exc:
            logger.warning("Could not save state before update restart: %s", exc)
        threading.Timer(2.0, lambda: os._exit(0)).start()
        return self.status()

    @staticmethod
    def _batch_script(target: Path, package: Path, exe: Path, pid: int) -> str:
        """Build a tiny cmd helper that swaps files after this process exits.

        robocopy is part of Windows 10/11 and copies over a running executable
        once its process is gone; a separate cmd process does not hold a lock on
        the old EXE. The script deletes itself when finished.

        Literal paths are %-escaped (``%`` starts expansion in batch files, so
        an install folder like ``C:\\Users\\100%Cool`` would otherwise be
        mangled), the file is UTF-8 with ``chcp 65001`` so non-ASCII profile
        paths survive cmd's OEM codepage, robocopy gets ``/IS`` so a same-size,
        same-timestamp executable is still overwritten, and the log lands
        beside the batch file itself (``%~dp0``) whose folder the caller has
        already created.
        """

        def literal(path: Path) -> str:
            return str(path).replace("%", "%%")

        return (
            "@echo off\r\n"
            "chcp 65001 >nul\r\n"
            "setlocal\r\n"
            f'set "TARGET={literal(target)}"\r\n'
            f'set "STAGING={literal(package)}"\r\n'
            f'set "EXE={literal(exe)}"\r\n'
            f"set \"PID={int(pid)}\"\r\n"
            ":wait\r\n"
            'tasklist /FI "PID eq %PID%" /NH | findstr /R /C:" *%PID% " >nul\r\n'
            "if not errorlevel 1 (\r\n"
            "  ping -n 2 127.0.0.1 >nul\r\n"
            "  goto wait\r\n"
            ")\r\n"
            "ping -n 2 127.0.0.1 >nul\r\n"
            'robocopy "%STAGING%" "%TARGET%" /E /IS /R:5 /W:1 /NFL /NDL /NJH /NJS /NP > "%~dp0updater.log" 2>&1\r\n'
            'start "" "%EXE%"\r\n'
            'del "%~f0" >nul 2>&1\r\n'
        )


UPDATER = UpdateManager()
