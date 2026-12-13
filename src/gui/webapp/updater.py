"""Lightweight update notifier.

The app checks the latest GitHub Release on startup. If a newer tag exists the
UI shows a short "New update: vX.Y.Z" banner with an **Open release** button
that points straight to that release page. Downloading and installing are left
to the user and the browser — no background downloads, checksums, staging or
process restarts.
"""
from __future__ import annotations

import re
import threading
import time
from datetime import datetime, timezone

import requests

from utils.enums import Info
from utils.logger_manager import logger

__all__ = ["UPDATER", "UpdateManager", "is_newer_version", "parse_version"]

REPO = "fervids/TikTokLiveRecorderStudio"
API_URL = f"https://api.github.com/repos/{REPO}/releases/latest"
RELEASES_URL = f"https://github.com/{REPO}/releases"
VERSION_RE = re.compile(r"^v?(\d+)\.(\d+)\.(\d+)$")

CHECK_TIMEOUT = (5, 12)
CHECK_COOLDOWN_S = 60


def parse_version(value) -> tuple[int, int, int] | None:
    """Return ``(major, minor, patch)`` for ``vX.Y.Z`` / ``X.Y.Z``."""
    match = VERSION_RE.match(str(value or "").strip())
    if not match:
        return None
    return tuple(int(part) for part in match.groups())


def is_newer_version(candidate, current) -> bool:
    """True when ``candidate`` is strictly newer than ``current``."""
    new, old = parse_version(candidate), parse_version(current)
    if new is None or old is None:
        return False
    return new > old


class UpdateManager:
    """Thread-safe state shared by the API and the web UI."""

    def __init__(self):
        self._lock = threading.RLock()
        self._status = self._blank_status()
        self._last_check = 0.0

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
            "published_at": "",
            "error": "",
        }

    def status(self) -> dict:
        with self._lock:
            result = dict(self._status)
        result["version"] = str(Info.VERSION)
        return result

    def _set(self, **changes) -> dict:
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
        except Exception as exc:  # a UI notification must never break a check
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

    def check(self, current=None, force=False) -> dict:
        """Query GitHub once and return the new status."""
        current = str(current or Info.VERSION)
        now = time.monotonic()
        if not force and now - self._last_check < CHECK_COOLDOWN_S:
            return self.status()
        if self._status["state"] == "checking":
            return self.status()

        self._last_check = now
        self._set(state="checking", error="", version=current)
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
            data = response.json()
            if not isinstance(data, dict):
                raise ValueError("Unexpected release response")

            tag = str(data.get("tag_name") or "").strip()
            if parse_version(tag) is None:
                raise ValueError("Release tag is not a version number")

            base = {
                "tag": tag,
                "latest": ".".join(str(n) for n in parse_version(tag)),
                "notes": str(data.get("body") or "")[:2000],
                "url": str(data.get("html_url") or RELEASES_URL),
                "published_at": str(data.get("published_at") or ""),
                "version": current,
            }
            self._save_last_check()

            if is_newer_version(tag, current):
                self._set(state="available", available=True, error="", **base)
                self._broadcast("update_available", {"update": self.status()})
            else:
                self._set(state="up_to_date", available=False, error="", **base)
            return self.status()
        except (requests.RequestException, ValueError, TypeError, KeyError) as exc:
            logger.warning("Update check failed: %s", exc)
            return self._set(
                state="error",
                available=False,
                error="Could not check for updates. Try again later.",
            )

    def start_check(self, current=None, force=True) -> dict:
        if self._status["state"] == "checking":
            return self.status()
        threading.Thread(
            target=self.check, args=(current, force), daemon=True, name="update-check"
        ).start()
        return self.status()


UPDATER = UpdateManager()
