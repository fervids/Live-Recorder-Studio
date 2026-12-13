"""Live-info fetcher: resolves room/user and extracts display metadata."""
from __future__ import annotations

import logging
import re
import sys
import threading
from dataclasses import dataclass, field
from pathlib import Path

# One guarded insertion at import time instead of on every _api() call.
_SRC_DIR = str(Path(__file__).resolve().parent.parent)
if _SRC_DIR not in sys.path:
    sys.path.insert(0, _SRC_DIR)

_log = logging.getLogger(__name__)


@dataclass
class LiveInfo:
    is_live: bool = False
    # True when the check itself failed (block/403, rate limit, transient
    # transport error): liveness is UNKNOWN, not verified offline. Callers
    # must not present is_unknown results as "offline"; is_live stays False
    # only for backwards compatibility with boolean-only consumers.
    is_unknown: bool = False
    room_id: str | None = None
    username: str | None = None
    nickname: str | None = None
    title: str | None = None
    viewers: int = 0
    likes: int = 0
    shares: int = 0
    cover_url: str | None = None
    avatar_url: str | None = None
    live_url: str | None = None
    live_urls: list = field(default_factory=list)
    streams: list = field(default_factory=list)
    error: str | None = None
    raw_status: str = ""


def _pick(*values):
    for v in values:
        if v not in (None, "", 0, "0"):
            return v
    return None


def _pick_num(*values):
    """First numeric field that is present; explicit zero is a real value."""
    for v in values:
        if v is None or v == "":
            continue
        return v
    return None


def _avatar_url(value) -> str | None:
    """TikTok avatar objects may carry an empty url_list; never index it blind."""
    if isinstance(value, dict):
        urls = value.get("url_list") or []
        if isinstance(urls, list):
            for url in urls:
                if isinstance(url, str) and url.strip():
                    return url
        url = value.get("url")
        return url if isinstance(url, str) and url.strip() else None
    if isinstance(value, str):
        return value or None
    return None


def _int(v, default=0) -> int:
    try:
        if v is None:
            return default
        if isinstance(v, bool):
            return int(v)
        if isinstance(v, (int, float)):
            return int(v)
        s = str(v).replace(",", "").strip()
        if s.endswith("K") or s.endswith("k"):
            return int(float(s[:-1]) * 1000)
        if s.endswith("M") or s.endswith("m"):
            return int(float(s[:-1]) * 1_000_000)
        return int(float(s))
    except Exception:
        return default


def parse_room_payload(data: dict, room_id: str | None = None) -> LiveInfo:
    """Best-effort parse of webcast/room/info payload into LiveInfo."""
    info = LiveInfo(room_id=room_id)
    try:
        if not isinstance(data, dict):
            return info
        room = data.get("data") or {}
        owner = room.get("owner") or {}
        stats = room.get("stats") or room.get("room_stats") or {}

        info.username = _pick(
            owner.get("display_id"), owner.get("unique_id"),
            room.get("owner_display_id"),
        )
        info.nickname = _pick(owner.get("nickname"), owner.get("display_id"))
        info.title = _pick(room.get("title"), room.get("live_title"), room.get("desc"))
        info.viewers = _int(_pick_num(
            stats.get("user_count"), stats.get("viewer_count"),
            room.get("user_count"), room.get("viewer_count"),
            room.get("audience_count"),
        ))
        info.likes = _int(_pick_num(stats.get("like_count"), room.get("like_count")))
        info.avatar_url = _pick(
            _avatar_url(owner.get("avatar_large")),
            _avatar_url(owner.get("avatar_medium")),
            _avatar_url(owner.get("avatar_thumb")),
            owner.get("avatar_url"),
        )
        cover = room.get("cover") or room.get("cover_url") or {}
        if isinstance(cover, dict):
            lst = cover.get("url_list") or []
            info.cover_url = lst[0] if lst else cover.get("url")
        elif isinstance(cover, str):
            info.cover_url = cover
        if not info.cover_url:
            stream = room.get("stream_url") or {}
            # sometimes cover nested under stream_url
            c2 = stream.get("cover") or {}
            if isinstance(c2, dict):
                lst = c2.get("url_list") or []
                if lst:
                    info.cover_url = lst[0]
        info.raw_status = str(room.get("status", ""))
    except Exception:
        pass
    return info


class LiveInfoFetcher:
    """Thin wrapper around TikTokAPI that never raises to the GUI thread."""

    def __init__(self, proxy=None, cookies=None, device_id=None, use_tikrec: bool = True):
        self.proxy = proxy
        self.cookies = cookies or {}
        self.device_id = device_id
        self.use_tikrec = bool(use_tikrec)

    def _api(self):
        from core.tiktok_api import TikTokAPI
        return TikTokAPI(
            proxy=self.proxy or None,
            cookies=self.cookies or None,
            device_id=self.device_id,
            use_tikrec=self.use_tikrec,
        )

    @staticmethod
    def parse_input(value: str) -> dict:
        """Parse anything a user might paste into the add box.

        Handles @usernames, profile URLs, /live URLs with query strings, and
        vm.tiktok.com short links (kept as a URL so the network layer can
        follow the redirect to the real creator).
        """
        v = (value or "").strip()
        if not v:
            return {"username": "", "url": ""}

        # Plain username, with or without the @ (dots and underscores allowed).
        if re.fullmatch(r"@?[A-Za-z0-9._]{1,40}", v):
            return {"username": v.lstrip("@"), "url": ""}

        # Any TikTok URL containing @username (www, vm, mobile, with queries).
        m = re.search(
            r"(?:https?://)?(?:www\.|vm\.|vt\.)?tiktok\.com/@([^/?#\s]+)",
            v,
            re.IGNORECASE,
        )
        if m:
            return {"username": m.group(1).strip("/"), "url": v}

        # Short links without @ still need the network to resolve them.
        if re.search(r"(?:https?://)?(?:vm|vt)\.tiktok\.com/[^\s]+", v, re.IGNORECASE):
            return {
                "username": "",
                "url": v if re.match(r"^https?://", v, re.IGNORECASE) else "https://" + v,
            }

        # Fallback: legacy behaviour (strip query/path fragments).
        return {"username": re.split(r"[/?#\s]", v.lstrip("@"))[0], "url": ""}

    @staticmethod
    def normalise_username(value: str) -> str:
        return LiveInfoFetcher.parse_input(value)["username"]

    def fetch(self, username: str = "", live_url: str = "", room_id: str | None = None) -> LiveInfo:
        api = None
        try:
            api = self._api()
            parsed = (
                self.parse_input(username)
                if username
                else {"username": "", "url": ""}
            )
            user = parsed["username"] or None
            url = (live_url or "").strip() or (parsed["url"] or None)

            resolved_user = user
            resolved_room = (room_id or "").strip() or None

            if url and not resolved_user and not resolved_room:
                try:
                    resolved_user, resolved_room = api.get_room_and_user_from_url(url)
                except Exception as e:
                    return LiveInfo(is_live=False, is_unknown=True, error=str(e))

            if not resolved_user and resolved_room:
                try:
                    resolved_user = api.get_user_from_room_id(resolved_room)
                except Exception:
                    pass

            if not resolved_room and resolved_user:
                try:
                    resolved_room = api.get_room_id_from_user(resolved_user)
                except Exception as e:
                    msg = str(e)
                    # user never live / not found -> offline, not error
                    room_lookup_is_offline = (
                        "Error extracting RoomID" in msg
                        or "room id" in msg.lower() and "error" in msg.lower()
                    )
                    room_lookup_is_offline = (
                        room_lookup_is_offline
                        or "never" in msg.lower()
                        or "not found" in msg.lower()
                    )
                    return LiveInfo(
                        is_live=False, username=resolved_user,
                        room_id=None,
                        # Preserved errors are unknown/blocked checks, not
                        # verified-offline results; only the never-live /
                        # not-found mapping above counts as offline.
                        is_unknown=not room_lookup_is_offline,
                        error=None if room_lookup_is_offline else msg,
                    )

            if not resolved_room:
                return LiveInfo(is_live=False, username=resolved_user, error="Could not resolve room. User may have never been live.")

            # One resolver call gives us live state, the metadata payload and
            # every stream URL. No second room/info or CDN-list request.
            alive, payload, streams = api.resolve_stream(resolved_room, user=resolved_user)

            # Room ids are per-live-session: a caller-supplied cached room
            # that answers affirmative offline is the previous live's room,
            # and the creator may since have started a new one. Re-resolve
            # by username once and adopt the fresh room when it differs.
            # (Exceptional/unknown outcomes from resolve_stream raise out
            # to the handler below and never reach this branch.)
            if not alive and room_id and resolved_user:
                fresh_room = None
                try:
                    fresh_room = api.get_room_id_from_user(resolved_user)
                except Exception:
                    fresh_room = None
                if fresh_room and str(fresh_room) != str(resolved_room):
                    resolved_room = str(fresh_room)
                    alive, payload, streams = api.resolve_stream(
                        resolved_room, user=resolved_user
                    )

            info = LiveInfo(is_live=alive, username=resolved_user, room_id=resolved_room)
            info.streams = list(streams or [])
            info.live_urls = [s.get("url") for s in info.streams if s.get("url")]

            # Enrich with title/viewers/cover from the same payload.
            if isinstance(payload, dict):
                parsed = parse_room_payload(payload, room_id=resolved_room)
                if parsed.username:
                    info.username = parsed.username
                info.nickname = parsed.nickname or info.nickname
                info.title = parsed.title
                info.viewers = parsed.viewers
                info.likes = parsed.likes
                info.cover_url = parsed.cover_url
                info.avatar_url = parsed.avatar_url
                info.raw_status = parsed.raw_status

            # Prefer progressive FLV for preview: it plays in real time, while
            # HLS arrives in 3-6s segments which makes previews look frozen.
            if info.live_urls:
                flv = [u for u in info.live_urls if ".flv" in u]
                info.live_url = flv[-1] if flv else info.live_urls[0]

            return info
        except Exception as e:
            # resolve_stream re-raises persistent-403/rate-limit and other
            # unknown outcomes instead of answering offline. Preserve that
            # distinction: unknown/blocked is not verified offline.
            return LiveInfo(is_live=False, is_unknown=True, error=f"{e}")
        finally:
            if api is not None:
                release = getattr(self, "_release_api", None)
                if callable(release):
                    try:
                        release(api)
                    except Exception:
                        pass
                else:
                    close = getattr(api, "close", None)
                    if callable(close):
                        try:
                            close()
                        except Exception:
                            pass

    def fetch_async(self, username="", live_url="", room_id=None, callback=None):
        def _run():
            try:
                result = self.fetch(username=username, live_url=live_url, room_id=room_id)
            except Exception:
                _log.exception("Async live-info fetch failed")
                return
            if callback:
                try:
                    callback(result)
                except Exception:
                    # A GUI callback must never kill the background worker.
                    _log.exception("Live-info callback failed")
        t = threading.Thread(target=_run, daemon=True)
        t.start()
        return t
