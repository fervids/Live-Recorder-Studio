"""Stream resolution + same-origin proxying for browser playback.

Browsers cannot play TikTok FLV directly (no CORS + no FLV support), so we
resolve the CDN URLs server-side and proxy the bytes through localhost.
HLS playlists are rewritten so every segment also goes through the proxy.
Media requests deliberately use one long-lived plain ``requests`` session:
the CDN TLS stack is not impersonated (a full impersonation handshake buys
nothing for replaying bytes to localhost) and no pacing delays byte
delivery, but every proxy fetch still carries the shared browser identity,
fetch metadata and per-request device hints the rest of the app sends.

``requests`` is imported lazily (via :class:`_LazyModule`): importing the web
app must not pay for the HTTP stack until a media request actually happens.
"""
from __future__ import annotations

import importlib
import ipaddress
import re
import socket
import ssl
import threading
import time
from collections import OrderedDict
from urllib.parse import quote, urljoin, urlparse


class _LazyModule:
    """Proxy that imports a module on first attribute access.

    Attribute writes (notably ``patch('...requests.post')``) are stored on the
    proxy itself, so test monkeypatching keeps working without importing the
    real module up front.
    """

    def __init__(self, name: str) -> None:
        object.__setattr__(self, "_name", name)
        object.__setattr__(self, "_module", None)

    def _load(self):
        module = object.__getattribute__(self, "_module")
        if module is None:
            module = importlib.import_module(object.__getattribute__(self, "_name"))
            object.__setattr__(self, "_module", module)
        return module

    def __getattr__(self, name):
        return getattr(self._load(), name)


requests = _LazyModule("requests")

try:
    from http_utils.fingerprint import (
        BrowserProfile,
        KIND_MEDIA,
        KIND_XHR,
        is_tiktok_host,
    )
except ImportError:  # pragma: no cover - standalone launch without src on path
    import sys
    from pathlib import Path

    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))
    from http_utils.fingerprint import (
        BrowserProfile,
        KIND_MEDIA,
        KIND_XHR,
        is_tiktok_host,
    )

try:
    from utils.logger_manager import logger
except ImportError:  # pragma: no cover - standalone launch without src on path
    import logging

    logger = logging.getLogger(__name__)

_MEDIA_PROFILE = BrowserProfile()

# Kept for callers that imported these constants before the shared profile.
_UA = _MEDIA_PROFILE.user_agent()
_HEADERS = _MEDIA_PROFILE.full_headers(KIND_MEDIA)

# Exact host names (and their subdomains) TikTok is known to serve media from.
# A substring test here would let lookalikes such as ``tiktok.evil.example``
# through, so every candidate must match a whole label boundary.
_ALLOWED_HOSTS = (
    "tiktok.com",
    "tiktokcdn.com",
    "tiktokcdn-us.com",
    "realcrius.com",
    "ibytedtos.com",
    "byteoversea.com",
    "byteoversea.cn",
    "ttlivecdn.com",
    "byteimg.com",
)

_FLV_TIMEOUT = (10, 30)
_PLAYLIST_TIMEOUT = 15
_COOKIE_DOMAIN = ".tiktok.com"
_MAX_REDIRECTS = 3
# Bounded retry policy for transport-level TLS failures. These are blips, not
# a dead stream: retry a few times with exponential backoff, then give up so a
# broken CDN cannot hold a preview handler in a tight loop forever.
_TLS_MAX_FAILURES = 3
_TLS_RETRY_DELAY = 0.8
_TLS_MAX_DELAY = 3.0
_TLS_MARKERS = (
    "ssl:",
    "tls",
    "decryption failed or bad record mac",
    "bad record mac",
    "certificate verify failed",
    "handshake failure",
    "unknown protocol",
    "sslv3 alert",
    "tlsv1 alert",
    "ssl_connect",
    "curlerror(35",
    "curlerror(51",
    "curlerror(58",
    "curlerror(60",
    "curlerror(77",
)


def _is_ssl_error(exc: BaseException | None) -> bool:
    """True for SSL/TLS transport failures from requests/curl_cffi/urllib3.

    These must be treated as retryable *upstream* errors: never as a client
    disconnect (the write callback has its own, separate client-gone path).
    A classifier from ``http_utils.http_client`` is honoured if one is
    available, with this local implementation as the fallback.
    """
    if exc is None:
        return False
    seen: set[int] = set()
    current: BaseException | None = exc
    while current is not None and id(current) not in seen:
        seen.add(id(current))
        if isinstance(current, ssl.SSLError):
            return True
        name = type(current).__name__.lower()
        if "sslerror" in name or "ssl" in name and "error" in name:
            return True
        text = str(current).lower()
        if any(marker in text for marker in _TLS_MARKERS):
            return True
        current = current.__cause__ or current.__context__
    return False


_SHUTDOWN = threading.Event()


def signal_shutdown() -> None:
    """Ask all active preview streams/proxies to stop promptly."""
    _SHUTDOWN.set()


def reset_shutdown() -> None:
    """Clear the preview shutdown flag (call when starting a server)."""
    _SHUTDOWN.clear()


def is_shutting_down() -> bool:
    return _SHUTDOWN.is_set()


def _stopped(should_stop) -> bool:
    """Accept a ``threading.Event``, a callable, or ``None``."""
    if _SHUTDOWN.is_set():
        return True
    if should_stop is None:
        return False
    if isinstance(should_stop, threading.Event):
        return should_stop.is_set()
    try:
        return bool(should_stop())
    except Exception:
        return True


def _wait_for_retry(should_stop, delay: float) -> bool:
    """Cancellable backoff. Returns False if the client stopped waiting."""
    waited = 0.0
    while waited < delay:
        if _stopped(should_stop):
            return False
        time.sleep(0.1)
        waited += 0.1
    return not _stopped(should_stop)


def _retry_delay_for(failure: int) -> float:
    """Exponential backoff capped at :data:`_TLS_MAX_DELAY`."""
    return min(_TLS_RETRY_DELAY * (2 ** max(0, failure - 1)), _TLS_MAX_DELAY)


def _close_response(response) -> None:
    if response is None:
        return
    close = getattr(response, "close", None)
    if close:
        try:
            close()
        except Exception:
            pass


def _unsafe_address(ip) -> bool:
    """True for any address that must never be proxied to."""
    try:
        parsed = ipaddress.ip_address(str(ip).split("%", 1)[0])
    except ValueError:
        return True
    return bool(
        parsed.is_loopback
        or parsed.is_private
        or parsed.is_link_local
        or parsed.is_reserved
        or parsed.is_multicast
        or parsed.is_unspecified
    )


def _allowed(url: str) -> bool:
    """Validate a media URL before the local proxy fetches it.

    Checks, in order: HTTPS, no userinfo, exact/dot-suffix host match against
    :data:`_ALLOWED_HOSTS`, default TLS port, and DNS answers that are all
    globally routable.  Anything else is refused so the proxy cannot be used
    as an SSRF relay to loopback, RFC1918 or link-local services.
    """
    try:
        parsed = urlparse(str(url))
        if parsed.scheme != "https":
            return False
        if parsed.username or parsed.password:
            return False
        host = (parsed.hostname or "").lower().rstrip(".")
        if not host:
            return False
        if not any(host == name or host.endswith("." + name) for name in _ALLOWED_HOSTS):
            return False
        try:
            port = parsed.port
        except ValueError:
            return False
        if port is not None and port != 443:
            return False
        answers = socket.getaddrinfo(host, port or 443, type=socket.SOCK_STREAM)
        if not answers:
            return False
        # Every resolved address must be safe: a mixed A/AAAA answer with one
        # private record must not let the connection slip through.
        return not any(_unsafe_address(info[4][0]) for info in answers)
    except Exception:
        return False


def _clear_proxy_for_direct_retry(session) -> bool:
    """Drop a failed explicitly-configured proxy and retry this URL directly.

    Account discovery already falls back to a direct connection when a proxy
    cannot reach TikTok. Preview must make the same choice or it can find a
    live stream and then have no playable URLs. Any proxies on the session are
    cleared and environment proxies are disabled for its direct retry.
    """
    if getattr(session, "_tlr_proxy_disabled", False):
        return False
    proxies = getattr(session, "proxies", None)
    if not proxies:
        return False
    try:
        proxies.clear()
    except AttributeError:
        return False
    session._tlr_proxy_disabled = True
    try:
        session.trust_env = False
    except Exception:
        pass
    return True


def _safe_get(session, url: str, *, validate: bool = False, **kwargs):
    """GET with redirects disabled and re-validated at every hop.

    ``validate=True`` applies :func:`_allowed` to the initial URL and to each
    redirect target.  Callers that only accept server-derived URLs (the FLV
    live URL) can skip host validation but still get bounded, checked hops.
    A transport failure through a configured proxy is retried directly,
    matching account discovery's dead-proxy fallback.
    """
    if validate and not _allowed(url):
        raise ValueError("Media URL is not an allowed CDN endpoint")
    kwargs.setdefault("allow_redirects", False)
    for _ in range(_MAX_REDIRECTS + 1):
        try:
            response = session.get(url, **kwargs)
        except Exception:
            if not _clear_proxy_for_direct_retry(session):
                raise
            response = session.get(url, **kwargs)
        status = getattr(response, "status_code", None)
        if not isinstance(status, int) or not (300 <= status < 400):
            return response
        location = None
        headers = getattr(response, "headers", None)
        try:
            location = headers.get("Location") if headers is not None else None
        except Exception:
            location = None
        close = getattr(response, "close", None)
        if close:
            try:
                close()
            except Exception:
                pass
        if not location:
            return response
        url = urljoin(url, location)
        if validate and not _allowed(url):
            raise ValueError("Media redirect points outside the CDN allowlist")
    raise ValueError("Too many media redirects")


# A requests.Session is not thread-safe, so each thread gets its own session
# for a given (proxy, device, cookies) configuration. The cache is a bounded
# LRU: editing cookies or switching threads must not leak sockets forever.
_MAX_MEDIA_SESSIONS = 64
_MEDIA_SESSIONS: "OrderedDict[tuple, requests.Session]" = OrderedDict()
_MEDIA_SESSION_LOCK = threading.Lock()


def _session_key(cookies=None, device_id=None, proxy=None) -> tuple:
    return (
        threading.get_ident(),
        proxy or "",
        str(device_id or ""),
        _cookie_items(cookies),
    )


def _invalidate_session(cookies=None, device_id=None, proxy=None) -> None:
    """Drop and close the current thread's cached session after a TLS error."""
    key = _session_key(cookies, device_id, proxy)
    with _MEDIA_SESSION_LOCK:
        session = _MEDIA_SESSIONS.pop(key, None)
    if session is not None:
        _close_session(session)


def _cookie_items(cookies) -> tuple:
    """Stable cookie fingerprint, usable as part of a session cache key."""
    if not cookies:
        return ()
    if hasattr(cookies, "items"):
        try:
            return tuple(sorted((str(k), str(v)) for k, v in cookies.items()))
        except Exception:
            pass
    try:
        return tuple(sorted((str(c.name), str(c.value)) for c in cookies))
    except Exception:
        return ()


def _close_session(session: requests.Session):
    try:
        session.close()
    except Exception:
        pass


def close_sessions():
    """Close every cached media session (call on application shutdown)."""
    with _MEDIA_SESSION_LOCK:
        sessions = list(_MEDIA_SESSIONS.values())
        _MEDIA_SESSIONS.clear()
    for session in sessions:
        _close_session(session)


def _session(cookies: dict | None = None, device_id: str | None = None, proxy: str | None = None) -> requests.Session:
    # The thread id is part of the key: never hand one Session to two threads.
    key = _session_key(cookies, device_id, proxy)
    with _MEDIA_SESSION_LOCK:
        session = _MEDIA_SESSIONS.get(key)
        if session is None:
            session = requests.Session()
            session.headers.update(_HEADERS)
            if proxy:
                session.proxies.update({"http": proxy, "https": proxy})
            _MEDIA_SESSIONS[key] = session
        else:
            _MEDIA_SESSIONS.move_to_end(key)

        # Cookies live in the jar with an explicit TikTok domain. requests
        # enforces that scope, so CDN assets never receive them.
        for name, value in key[3]:
            try:
                session.cookies.set(name, value, domain=_COOKIE_DOMAIN, path="/")
            except (AttributeError, TypeError):
                # A jar that cannot store a domain-scoped cookie would turn
                # this into a domain-less cookie sent to every CDN/third-party
                # host. Dropping it is the only safe option.
                logger.debug(
                    "Skipping cookie %r: media session jar cannot store a "
                    "domain-scoped cookie",
                    name,
                )

        while len(_MEDIA_SESSIONS) > _MAX_MEDIA_SESSIONS:
            _, evicted = _MEDIA_SESSIONS.popitem(last=False)
            _close_session(evicted)
    return session


def _request_headers(url: str, device_id: str | None = None) -> dict:
    """Media identity from the shared profile; device id only for TikTok."""
    headers = _MEDIA_PROFILE.headers_for(KIND_MEDIA, url=url)
    if device_id and is_tiktok_host(url):
        headers["X-Device-Id"] = str(device_id)
    return headers


def _api(cookies=None, proxy=None, device_id=None, use_tikrec: bool = True):
    import sys
    from pathlib import Path
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))
    from core.tiktok_api import TikTokAPI
    return TikTokAPI(
        proxy=proxy or None,
        cookies=cookies or None,
        device_id=device_id,
        use_tikrec=use_tikrec,
    )


def fetch_streams(
    room_id: str,
    user: str | None = None,
    cookies=None,
    proxy=None,
    device_id=None,
    payload: dict | None = None,
) -> list[dict]:
    """Return [{label, url, format, level}] best-first.

    Pass an already-fetched room/info `payload` to avoid a second request.
    Parsing lives in the core API so checks, previews and recording all use
    the same logic.
    """
    from core.tiktok_api import TikTokAPI

    if payload is None:
        api = None
        try:
            api = _api(cookies=cookies, proxy=proxy, device_id=device_id)
            # Go through the same paced, measured, retried request path the
            # rest of the app uses: a raw session GET skips pacing, metrics,
            # retry and the per-request header overrides (X-Device-Id, fetch
            # metadata) every other consumer gets.
            response = api._get_browser(
                f"{api.WEBCAST_URL}/webcast/room/info/?aid=1988&room_id={room_id}",
                KIND_XHR,
            )
            try:
                payload = response.json()
            finally:
                close = getattr(response, "close", None)
                if close:
                    close()
        except Exception:
            payload = {}
        finally:
            close_api = getattr(api, "close", None)
            if callable(close_api):
                try:
                    close_api()
                except Exception:
                    pass

    out: list[dict] = TikTokAPI.parse_room_streams(payload or {})

    if not out:
        # Last resort: the recorder's own candidate list.
        api = None
        try:
            api = _api(cookies=cookies, proxy=proxy, device_id=device_id)
            for i, url in enumerate(api.get_live_url_candidates(room_id, user=user)):
                out.append(
                    {
                        "label": f"Stream {i + 1}",
                        "url": url,
                        "format": "hls" if ".m3u8" in url else "flv",
                        "level": -i,
                    }
                )
        except Exception:
            pass
        finally:
            close_api = getattr(api, "close", None)
            if callable(close_api):
                try:
                    close_api()
                except Exception:
                    pass
    return out


# ---------------------------------------------------------------- FLV proxy
def pipe_flv(
    url: str,
    write,
    cookies=None,
    device_id=None,
    should_stop=None,
    proxy=None,
    normalize: bool = True,
    on_splice=None,
    reconnect: bool = False,
    max_failures: int = 3,
    retry_delay: float = 0.8,
) -> None:
    """Stream bytes to `write(bytes)` until stopped.

    TikTok CDN reconnects resume with tag timestamps tens of minutes ahead of
    the bytes already sent. The recorder splices those jumps onto one
    continuous timeline (``FlvTimestampNormalizer``), so the preview does the
    same here.

    A CDN connection also ends on its own every few minutes. Closing the HTTP
    response at that point looks like a clean EOF to mpegts.js: the picture
    freezes and the player never recovers. When ``reconnect`` is set we reopen
    the upstream transparently on the *same* HTTP response, keeping one
    normalizer (hence one continuous timestamp timeline) across all attempts.
    Consecutive empty attempts are capped so an offline account cannot keep a
    retry loop alive forever. SSL/TLS transport errors are classified as
    retryable *upstream* failures (never as a client hangup) and retried with
    bounded exponential backoff; ``should_stop`` cancels the backoff. A client
    write error always propagates so the handler can tear the connection down.
    """
    from gui.recorder_service import FlvTimestampNormalizer

    client_gone = False

    def emit(data: bytes):
        # *Any* failure delivering bytes means the browser is gone (closed
        # socket, aborted request, torn-down handler). Treat it as fatal for
        # this stream: an upstream retry on a dead client would loop forever.
        # This is the ONLY path that sets client_gone: a TLS failure from the
        # CDN is an upstream error and must never be treated as a hangup.
        nonlocal client_gone
        try:
            write(data)
        except Exception:
            client_gone = True
            raise

    # One normalizer for the whole response: retries (including TLS
    # reconnects) keep timestamps, splices and partial-tag state, so the
    # browser sees one continuous timeline and no replayed bytes.
    normalizer = FlvTimestampNormalizer(on_splice=on_splice) if normalize else None
    failures = 0
    tls_failures = 0
    while True:
        if _stopped(should_stop):
            return
        s = _session(cookies, device_id, proxy)
        got_bytes = False
        tags_before = normalizer.tag_count if normalizer else 0
        response = None
        tls_error = False
        try:
            response = _safe_get(
                s,
                url,
                stream=True,
                timeout=_FLV_TIMEOUT,
                headers=_request_headers(url, device_id),
            )
            response.raise_for_status()
            chunks = response.iter_content(chunk_size=64 * 1024)
            while True:
                if _stopped(should_stop):
                    return
                try:
                    chunk = next(chunks)
                except StopIteration:
                    break
                except Exception as exc:
                    # A TLS alert mid-stream is an upstream blip, not a clean
                    # EOF: retry on the same normalizer below.
                    if _is_ssl_error(exc):
                        tls_error = True
                    break
                if not chunk:
                    continue
                got_bytes = True
                fixed = normalizer.feed(chunk) if normalizer else chunk
                if fixed:
                    emit(fixed)
            if normalizer is not None:
                tail = normalizer.finish()
                if tail:
                    emit(tail)
        except Exception as exc:
            if client_gone:
                raise
            # Upstream connect/HTTP/read failure. Raw TLS text is never sent
            # to the browser; only the bounded retry counters are updated.
            if _is_ssl_error(exc):
                tls_error = True
        finally:
            _close_response(response)

        # Bytes without a new tag (e.g. an FLV header from a stream that has
        # already ended) are not progress: don't spin forever on them.
        progressed = (normalizer.tag_count > tags_before) if normalizer else got_bytes
        if tls_error:
            _invalidate_session(cookies, device_id, proxy)
            # Consecutive TLS failures are capped even when a few tags were
            # emitted before the alert. A clean attempt resets this counter.
            tls_failures += 1
            if tls_failures >= max(1, max_failures):
                return
            delay = _retry_delay_for(tls_failures)
        elif progressed:
            failures = 0
            tls_failures = 0
            delay = retry_delay
        else:
            failures += 1
            tls_failures = 0
            if failures >= max(1, max_failures):
                return
            delay = min(retry_delay * (2 ** (failures - 1)), 3.0)

        # TLS blips are retried even when the caller did not request CDN-EOF
        # reconnects; ordinary clean EOFs keep the previous behaviour.
        if not (reconnect or tls_error):
            return
        # Cancellable backoff in small slices so a disconnect stops promptly.
        if not _wait_for_retry(should_stop, delay):
            return


# ---------------------------------------------------------------- HLS proxy
def fetch_playlist(
    url: str,
    name: str,
    q: int,
    cookies=None,
    device_id=None,
    proxy=None,
    should_stop=None,
    max_failures: int = 3,
    retry_delay: float = 0.8,
) -> str:
    """Fetch and rewrite one HLS playlist.

    SSL/TLS transport failures are retried a bounded number of times with
    cancellable backoff. ``should_stop`` (Event or callable) is checked before
    each attempt and during the backoff. The final error raised to the HTTP
    handler is generic — raw TLS details never reach the browser.
    """
    failures = 0
    r = None
    while True:
        if _stopped(should_stop):
            raise RuntimeError("Playlist fetch cancelled") from None
        s = _session(cookies, device_id, proxy)
        try:
            r = _safe_get(
                s,
                url,
                timeout=_PLAYLIST_TIMEOUT,
                headers=_request_headers(url, device_id),
            )
            r.raise_for_status()
            break
        except Exception as exc:
            _close_response(r)
            r = None
            if not _is_ssl_error(exc):
                raise
            _invalidate_session(cookies, device_id, proxy)
            failures += 1
            if failures >= max(1, max_failures):
                raise RuntimeError(
                    "Playlist unavailable after repeated TLS failures"
                ) from None
            delay = min(
                retry_delay * (2 ** (failures - 1)), _TLS_MAX_DELAY
            )
            if not _wait_for_retry(should_stop, delay):
                raise RuntimeError("Playlist fetch cancelled") from None

    try:
        text = r.text
        # Relative references resolve against the final retrieval URI after
        # redirects, not against the original playlist address.
        final_url = str(getattr(r, "url", None) or url)
    finally:
        _close_response(r)

    def proxied(target: str) -> str:
        absolute = urljoin(final_url, target)
        return f"/hls/{quote(name)}/asset?q={q}&u={quote(absolute, safe='')}"

    lines = []
    for line in text.splitlines():
        stripped = line.strip()
        if not stripped:
            lines.append(line)
            continue
        if stripped.startswith("#"):
            lines.append(
                re.sub(
                    r'URI="([^"]+)"',
                    lambda m: f'URI="{proxied(m.group(1))}"',
                    line,
                )
            )
        else:
            lines.append(proxied(stripped))
    return "\n".join(lines) + "\n"


def pipe_asset(
    url: str,
    write,
    cookies=None,
    device_id=None,
    should_stop=None,
    proxy=None,
    max_failures: int = 3,
    retry_delay: float = 0.8,
) -> None:
    """Proxy one HLS asset (segment/key/init) to ``write(bytes)``.

    ``should_stop`` may be a :class:`threading.Event` or a zero-argument
    callable. The HTTP handler is expected to pass an event set by its
    write-error callback, so an abandoned segment fetch stops promptly. The
    event is checked before each attempt/chunk and during backoff, and every
    upstream response is closed on exit.

    SSL/TLS transport failures during connect are retried a bounded number of
    times. A TLS failure *after* bytes were written is never retried here: the
    response is ended cleanly and hls.js re-requests the fragment, which
    avoids appending a second copy of an already-started segment.

    Errors are split by origin: an upstream failure is swallowed, while *any*
    exception raised by ``write`` means the browser hung up and is propagated
    so the handler tears the connection down. No TLS detail is forwarded to
    the HTTP client.
    """
    if not _allowed(url):
        return
    if _stopped(should_stop):
        return

    failures = 0
    while True:
        if _stopped(should_stop):
            return
        s = _session(cookies, device_id, proxy)
        response = None
        try:
            response = _safe_get(
                s,
                url,
                validate=True,
                stream=True,
                timeout=_FLV_TIMEOUT,
                headers=_request_headers(url, device_id),
            )
            response.raise_for_status()
            chunks = response.iter_content(chunk_size=64 * 1024)
            break
        except Exception as exc:
            _close_response(response)
            if not _is_ssl_error(exc):
                return
            _invalidate_session(cookies, device_id, proxy)
            failures += 1
            if failures >= max(1, max_failures):
                return
            if not _wait_for_retry(should_stop, _retry_delay_for(failures)):
                return

    try:
        while True:
            if _stopped(should_stop):
                return
            try:
                chunk = next(chunks)
            except StopIteration:
                break
            except Exception:
                # Upstream dropped mid-fragment (including TLS alerts): end
                # this response. Retrying here would duplicate segment bytes.
                break
            if chunk:
                # Outside every upstream try block: write failures propagate.
                write(chunk)
    finally:
        _close_response(response)
