import html
import json
import math
import random
import re
import secrets
import threading
import time
from http.client import HTTPException
from urllib.parse import quote, urlencode, urljoin, urlparse

from http_utils.http_client import HttpClient, is_transient_transport_error
from utils import request_metrics as _metrics
from utils.enums import StatusCode, TikTokError
from utils.logger_manager import logger
from utils.request_metrics import bump
from utils.custom_exceptions import (
    ArgsParseError,
    UserLiveError,
    TikTokRecorderError,
    LiveNotFound,
    TikRecUnavailableError,
)

try:
    import requests as _requests
except ImportError:  # pragma: no cover - requests is a hard dependency in practice
    _requests = None

# The polite-client modules are integrated alongside this file. Import them
# defensively so a partial checkout can still import and run this module.
try:
    from http_utils import fingerprint as _fingerprint
except ImportError:
    _fingerprint = None
try:
    from http_utils import pacing as _pacing
except ImportError:
    _pacing = None
try:
    from utils.request_metrics import record_outcome as _record_metrics
except ImportError:
    _record_metrics = None

_BrowserProfile = getattr(_fingerprint, "BrowserProfile", None)
_RequestPacer = getattr(_pacing, "RequestPacer", None)

KIND_NAV = getattr(_fingerprint, "KIND_NAV", "web_navigation")
KIND_XHR = getattr(_fingerprint, "KIND_XHR", "web_xhr")
KIND_MEDIA = getattr(_fingerprint, "KIND_MEDIA", "web_media")
KIND_API = getattr(_fingerprint, "KIND_API", "third_party_api")

DEFAULT_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"
)

# One pacer is shared by every TikTokAPI instance in the process so independent
# recorders cannot each open their own gap. Profiles stay per-instance because
# HttpClient keeps their device id in sync with the owning session.
_DEFAULT_LOCK = threading.Lock()
_DEFAULT_PACER = None

_RETRY_STATUSES = frozenset({403, 429, 503})
# All genuine redirects (302 alone misses 301/303/307/308 short links).
_REDIRECT_STATUSES = frozenset({300, 301, 302, 303, 307, 308})

# Bounded recovery for TLS/transport failures in the streaming download. A
# retry is only attempted before the first byte is yielded: a live CDN stream
# restarted mid-file would duplicate bytes already sent to the recorder.
# Delays stay tiny because a live edge does not wait: backing off for seconds
# before the first frame only widens the missing gap at recording start.
_DOWNLOAD_TLS_RETRIES = 2
_DOWNLOAD_RETRY_BASE_S = 0.1
_DOWNLOAD_RETRY_MAX_S = 0.5
# 16 KiB reads keep delivery latency in the low milliseconds at live bitrates
# while avoiding the per-4-KiB Python overhead of the old chunk size.
_DOWNLOAD_CHUNK_SIZE = 16 * 1024

# A redirect is only a country/login gate when it actually points at one of
# these path/host segments. Bare URL normalisation (``/live`` -> ``/live/`` via
# 308) must not look like a block to callers.
_GATE_SEGMENTS = frozenset(
    {
        "login", "passport", "signup", "signin", "sign-in", "auth",
        "authenticate", "challenge", "captcha", "verify", "verification",
        "region", "restricted", "blocked", "unavailable",
    }
)
_GATE_QUERY_MARKERS = (
    "login", "challenge", "captcha", "verify", "region_block",
    "country_block", "access_denied",
)

_REGION_TZ = {
    "US": "America/New_York",
    "IT": "Europe/Rome",
    "GB": "Europe/London",
    "DE": "Europe/Berlin",
    "FR": "Europe/Paris",
    "ES": "Europe/Madrid",
    "JP": "Asia/Tokyo",
    "CH": "Europe/Zurich",
}


class InvalidRedirectError(LiveNotFound, ArgsParseError):
    """A 3xx response whose Location is missing, looped, or unusable."""


def _trusted_tiktok_hostname(value: str) -> str | None:
    """Return a normalized trusted TikTok hostname, or None."""
    try:
        parsed = urlparse(value)
    except (TypeError, ValueError):
        return None
    host = (parsed.hostname or "").lower().rstrip(".")
    if host == "tiktok.com" or host.endswith(".tiktok.com"):
        return host
    return None


class RateLimitedError(TikTokRecorderError):
    """A request stayed rate-limited after its single bounded retry."""

    def __init__(self, message, status=None, retry_after=None):
        super().__init__(message)
        self.status = status
        self.retry_after = retry_after


def _room_check_is_unknown(exc: BaseException) -> bool:
    """Whether a failed check means UNKNOWN rather than verified OFFLINE."""
    if isinstance(exc, RateLimitedError):
        return True
    if is_transient_transport_error(exc):
        return True
    if isinstance(exc, (ConnectionError, TimeoutError, OSError, ValueError)):
        return True
    if _requests is not None and isinstance(exc, _requests.RequestException):
        return True
    if isinstance(exc, HTTPException):
        return True
    # WAF/challenge and transport failures are not affirmative offline data.
    text = str(exc).lower()
    return any(
        marker in text
        for marker in ("captcha", "challenge", "rate limit", "rate-limit", "429", "403", "503", "waf")
    )


def _default_profile(device_id=None):
    if _BrowserProfile is None:
        return None
    kwargs = {
        "version": "136",
        "locale": "en-US",
        "impersonate": "chrome136",
        "http2_enabled": True,
        "tls_version": "auto",
    }
    if device_id:
        kwargs["device_id"] = str(device_id)
    try:
        return _BrowserProfile(**kwargs)
    except TypeError:
        try:
            return _BrowserProfile()
        except Exception:
            return None
    except Exception:
        return None


def _default_pacer():
    global _DEFAULT_PACER
    if _RequestPacer is None:
        return None
    with _DEFAULT_LOCK:
        if _DEFAULT_PACER is None:
            try:
                # One pacer owns AIMD; metrics observe it through the hook
                # instead of recomputing a second factor.
                _DEFAULT_PACER = _RequestPacer(on_outcome=_record_metrics)
            except TypeError:  # older pacer without the hook keyword
                try:
                    _DEFAULT_PACER = _RequestPacer()
                except Exception:
                    return None
            except Exception:
                return None
        pacer = _DEFAULT_PACER
    factor = getattr(pacer, "adaptive_factor", None)
    if callable(factor):
        try:
            _metrics.bind_factor_provider(factor)
        except Exception:
            pass
    return pacer


def _normalise_timeout(value, fallback=(10.0, 30.0)) -> tuple[float, float]:
    """Coerce a configured timeout to a positive finite ``(connect, read)`` pair.

    A bare number applies to both phases; malformed values fall back to the
    historical defaults so a bad setting can never disable timeouts.
    """
    if value is None:
        return tuple(fallback)
    pair = value if isinstance(value, (tuple, list)) and len(value) == 2 else (value, value)
    try:
        connect, read = float(pair[0]), float(pair[1])
    except (TypeError, ValueError, OverflowError):
        return tuple(fallback)
    if not all(math.isfinite(v) and v > 0 for v in (connect, read)):
        return tuple(fallback)
    return min(connect, 300.0), min(read, 3600.0)


def _safe_level(value) -> int:
    """TikTok sometimes sends non-numeric quality levels; never crash sorting."""
    try:
        return int(value or 0)
    except (TypeError, ValueError):
        return 0


def _is_only_audio_url(url) -> bool:
    """True for the SDK ``ao`` rendition shape (``only_audio=1`` in query)."""
    if not isinstance(url, str):
        return False
    return "only_audio=1" in url.lower().replace("%3d", "=")


def _stream_format_for_url(url, default: str) -> str:
    """Label a stream by URL shape, falling back to the source field's format.

    ``rtmp_pull_url`` in live payloads is usually an ``https://...flv`` URL;
    labelling it ``rtmp`` made the core recorder's flv-only filter drop a
    working FLV candidate. A true ``rtmp://`` URL keeps the ``rtmp`` label.
    """
    if not isinstance(url, str) or not url:
        return default
    try:
        parsed = urlparse(url)
    except (TypeError, ValueError):
        return default
    path = parsed.path.lower()
    if path.endswith(".flv"):
        return "flv"
    if path.endswith((".m3u8", ".m3u")):
        return "hls"
    if parsed.scheme.lower() in ("rtmp", "rtmps"):
        return "rtmp"
    return default


def _close_response(response) -> None:
    """Best-effort close of an HTTP response so pooled connections stay reusable."""
    if response is None:
        return
    close = getattr(response, "close", None)
    if callable(close):
        try:
            close()
        except Exception:
            pass


class TikTokAPI:
    def __init__(
        self,
        proxy,
        cookies,
        device_id=None,
        use_tikrec: bool = True,
        profile=None,
        pacing=None,
        default_timeout=None,
        shared_client=None,
    ):
        self.use_tikrec = bool(use_tikrec)
        self.BASE_URL = "https://www.tiktok.com"
        self.WEBCAST_URL = "https://webcast.tiktok.com"
        self.API_URL = "https://www.tiktok.com/api-live/user/room/"
        self.EULER_API = "https://tiktok.eulerstream.com"
        self.TIKREC_API = "https://tikrec.com"

        self.device_id = str(device_id or secrets.randbelow(9_000_000_000_000_000_000) + 1_000_000_000_000_000_000)
        self.cookies = cookies
        self.profile = profile or _default_profile(self.device_id)
        self.pacer = pacing or _default_pacer()
        self._shutdown_event = threading.Event()
        self._history_len = str(random.randint(2, 9))
        # Request-timeout setting (request_timeout_s) is threaded through here.
        # Streaming keeps generous floors so a configured short API timeout
        # cannot break slow CDN downloads.
        self.default_timeout = _normalise_timeout(default_timeout)
        self.stream_timeout = (
            max(10.0, self.default_timeout[0]),
            max(30.0, self.default_timeout[1]),
        )

        # A single HttpClient owns every session: two clients meant two proxy
        # probes and two unrelated cookie jars for the same identity.
        self._owns_client = shared_client is None
        if shared_client is not None:
            self._shared_client = shared_client
        else:
            client_kwargs = {
                "proxy": proxy,
                "cookies": cookies,
                "device_id": self.device_id,
                "default_timeout": self.default_timeout,
            }
            if self.profile is not None:
                client_kwargs["profile"] = self.profile
            if self.pacer is not None:
                client_kwargs["pacing"] = self.pacer
            try:
                self._shared_client = HttpClient(**client_kwargs)
            except TypeError:
                # Older HttpClient builds only understand the original three args.
                self._shared_client = HttpClient(proxy, cookies, self.device_id)

        self.http_client = self._shared_client.req
        self._http_client_stream = (
            getattr(self._shared_client, "req_stream", None)
            or (_requests if _requests is not None else self.http_client)
        )
        self.headers = getattr(self._shared_client, "headers", None) or {}
        self.profile = self.profile or getattr(self._shared_client, "profile", None)
        self.pacer = self.pacer or getattr(self._shared_client, "pacer", None)

        # One pacer is the single source of truth for AIMD. Bind its factor to
        # the metrics facade so /api/request-stats displays the real value, and
        # route outcomes through its hook so they are not recorded twice.
        self._metrics_via_pacer = False
        pacer = self.pacer
        if pacer is not None:
            setter = getattr(pacer, "set_outcome_hook", None)
            if callable(setter) and _record_metrics is not None:
                try:
                    setter(_record_metrics)
                    self._metrics_via_pacer = True
                except Exception:
                    self._metrics_via_pacer = False
            factor = getattr(pacer, "adaptive_factor", None)
            if callable(factor):
                try:
                    _metrics.bind_factor_provider(factor)
                except Exception:
                    pass

        # Third-party signers get a cookie-free session with no X-Device-Id.
        self._http_client_third_party = getattr(
            self._shared_client, "req_third_party", None
        )
        self._owns_third_party = False
        if self._http_client_third_party is None and _requests is not None:
            try:
                self._http_client_third_party = _requests.Session()
                self._owns_third_party = True
                proxies = getattr(self.http_client, "proxies", None)
                if proxies:
                    self._http_client_third_party.proxies.update(proxies)
            except Exception:
                self._http_client_third_party = self.http_client
                self._owns_third_party = False
        if self._http_client_third_party is None:
            self._http_client_third_party = self.http_client
            self._owns_third_party = False

    # ------------------------------------------------------------------
    # Polite request plumbing (browser/API requests only; media is exempt)
    # ------------------------------------------------------------------
    def shutdown(self):
        """Interrupt any in-progress pacing wait."""
        self._shutdown_event.set()

    def close(self):
        """Stop pacing waits and release the sessions owned by this API."""
        self.shutdown()
        if getattr(self, "_owns_third_party", False):
            close_third_party = getattr(self._http_client_third_party, "close", None)
            if callable(close_third_party):
                try:
                    close_third_party()
                except Exception as e:
                    logger.warning(f"Failed to close third-party HTTP client: {e}")
        if not getattr(self, "_owns_client", True):
            return
        client = getattr(self, "_shared_client", None)
        close = getattr(client, "close", None)
        if callable(close):
            try:
                close()
            except Exception as e:
                # Closing is best-effort: older clients may not support it.
                logger.warning(f"Failed to close HTTP client: {e}")

    @staticmethod
    def _is_redirect(status) -> bool:
        """True for any HTTP 3xx redirect (304 is not a redirect)."""
        try:
            status = int(status)
        except (TypeError, ValueError):
            return False
        return status in _REDIRECT_STATUSES or (300 <= status < 400 and status != 304)

    def _sleep(self, seconds):
        try:
            seconds = float(seconds or 0)
        except (TypeError, ValueError):
            return
        if seconds <= 0:
            return
        event = getattr(self, "_shutdown_event", None)
        if event is not None and hasattr(event, "wait"):
            event.wait(seconds)
        else:
            time.sleep(seconds)

    def _refresh_http_sessions(self) -> bool:
        """Replace poisoned pooled connections after a TLS/transport failure.

        The owning :class:`HttpClient` keeps proxy, cookie, identity and pacer
        state, so a rebuild touches none of them and consumes no pacing slot.
        Returns False when no shared client is available (injected fakes).
        """
        client = getattr(self, "_shared_client", None)
        invalidate = getattr(client, "invalidate_sessions", None)
        if not callable(invalidate):
            return False
        try:
            invalidate()
        except Exception:
            return False
        self.http_client = getattr(client, "req", self.http_client)
        self._http_client_stream = (
            getattr(client, "req_stream", None) or self._http_client_stream
        )
        self._http_client_third_party = (
            getattr(client, "req_third_party", None) or self._http_client_third_party
        )
        self.headers = getattr(client, "headers", None) or self.headers
        return True

    def _wait_for_gap(self, context="api"):
        client = getattr(self, "_shared_client", None)
        pause = getattr(client, "pause", None)
        delay = None
        if callable(pause):
            try:
                delay = pause(context)
            except Exception:
                delay = None
        if delay is None:
            pacer = getattr(self, "pacer", None)
            next_gap = getattr(pacer, "next_gap", None)
            if callable(next_gap):
                try:
                    delay = next_gap(context)
                except Exception:
                    delay = 0
        self._sleep(delay)
        # The slot was claimed atomically in pause(); re-anchor it to when the
        # request actually goes out so the next caller measures its gap from
        # the send time instead of the earlier decision time. Defensive so
        # injected clients/pacers without commit() keep working unchanged.
        commit = getattr(client, "commit", None)
        if callable(commit):
            try:
                commit(context)
            except Exception:
                pass

    @staticmethod
    def _retry_after_header(response):
        headers = getattr(response, "headers", None) or {}
        try:
            return headers.get("Retry-After") or headers.get("retry-after")
        except Exception:
            return None

    def _retry_delay(self, status, response, attempt):
        pacer = getattr(self, "pacer", None)
        retry_delay = getattr(pacer, "retry_delay", None)
        if not callable(retry_delay):
            return 0
        try:
            return retry_delay(
                status, getattr(response, "headers", None) or {}, attempt
            )
        except Exception:
            return 0

    def _record_outcome(self, kind, status, latency, response=None):
        """Record one outcome; both pacer and metrics work in milliseconds."""
        retry_after = self._retry_after_header(response)
        latency_ms = latency * 1000.0
        pacer = getattr(self, "pacer", None)
        record = getattr(pacer, "record_outcome", None)
        if callable(record):
            try:
                record(kind, status, latency_ms, retry_after)
            except TypeError:
                try:
                    record(kind, status, latency_ms)
                except Exception:
                    pass
            except Exception:
                pass
        # When the pacer owns the metrics hook, its record_outcome() already
        # fed the counters; calling the facade again would double-count.
        if _record_metrics is not None and not getattr(self, "_metrics_via_pacer", False):
            try:
                _record_metrics(kind, status, latency_ms, retry_after)
            except TypeError:
                try:
                    _record_metrics(kind, status, latency_ms)
                except Exception:
                    pass
            except Exception:
                pass

    def browser_identity(self) -> dict:
        """Single source of truth for UA/version/locale used in query params."""
        profile = getattr(self, "profile", None)
        ua = None
        if profile is not None:
            user_agent = getattr(profile, "user_agent", None)
            if callable(user_agent):
                try:
                    ua = user_agent()
                except Exception:
                    ua = None
            elif isinstance(user_agent, str):
                ua = user_agent
            ua = (
                ua
                or getattr(profile, "ua", None)
                or getattr(profile, "user_agent_str", None)
            )
        ua = ua or DEFAULT_UA
        version = getattr(profile, "version", None) if profile is not None else None
        match = re.search(r"(?:Chrome|CriOS)/(\d+(?:\.\d+)*)", ua)
        if not version:
            version = match.group(1) if match else "136.0.0.0"
        locale = getattr(profile, "locale", None) if profile is not None else None
        locale = locale or "en-US"
        parts = str(locale).replace("_", "-").split("-")
        language = parts[0].lower() if parts and parts[0] else "en"
        region = parts[-1].upper() if len(parts) > 1 and parts[-1] else "US"
        if "Windows" in ua:
            platform = "Win32"
        elif "Macintosh" in ua:
            platform = "MacIntel"
        elif "Linux" in ua:
            platform = "Linux x86_64"
        else:
            platform = "Win32"
        # Must describe the same OS the UA does: "mac" here matches the
        # Macintosh UA a native macOS handshake requires (a Windows UA with
        # os=mac, or vice versa, is a fingerprint contradiction).
        os_map = {"Win32": "windows", "MacIntel": "mac", "Linux x86_64": "linux"}
        return {
            "ua": ua,
            "version": str(version),
            "locale": locale,
            "language": language,
            "region": region,
            "platform": platform,
            "os": os_map.get(platform, "windows"),
            "device_id": self.device_id,
        }

    def _has_cookies(self) -> bool:
        for source in (getattr(self, "cookies", None),):
            if source:
                return True
        cookies = getattr(getattr(self, "http_client", None), "cookies", None)
        if cookies:
            try:
                return len(cookies) > 0
            except TypeError:
                return True
        return False

    def _fallback_headers(self, kind, url=None, referer=None):
        identity = self.browser_identity()
        headers = {
            "User-Agent": identity["ua"],
            "Accept-Language": identity["locale"],
        }
        if kind == KIND_API or kind == KIND_XHR:
            headers["Accept"] = "application/json, text/plain, */*"
            headers["Sec-Fetch-Site"] = "same-site"
            headers["Sec-Fetch-Mode"] = "cors"
            headers["Sec-Fetch-Dest"] = "empty"
        elif kind == KIND_MEDIA:
            # Last-resort only: the media pair must still look like a browser's
            # no-cors subresource fetch, even without a live profile.
            headers["Accept"] = "*/*"
            headers["Sec-Fetch-Dest"] = "video"
            headers["Sec-Fetch-Mode"] = "no-cors"
            headers["Sec-Fetch-Site"] = "cross-site"
            headers["Referer"] = "https://www.tiktok.com/"
        else:
            headers["Accept"] = (
                "text/html,application/xhtml+xml,application/xml;q=0.9,"
                "image/avif,image/webp,*/*;q=0.8"
            )
            headers["Sec-Fetch-Site"] = "none"
            headers["Sec-Fetch-Mode"] = "navigate"
            headers["Sec-Fetch-Dest"] = "document"
        if referer or url:
            headers["Referer"] = referer or "https://www.tiktok.com/"
        return headers

    def _headers_for(self, kind, url=None, referer=None):
        for source in (
            getattr(self, "http_client", None),
            getattr(self, "_shared_client", None),
            getattr(self, "profile", None),
        ):
            headers_for = getattr(source, "headers_for", None)
            if not callable(headers_for):
                continue
            try:
                headers = headers_for(kind, url, referer)
            except TypeError:
                try:
                    headers = headers_for(kind, url=url, referer=referer)
                except Exception:
                    continue
            except Exception:
                continue
            if isinstance(headers, dict):
                return dict(headers)
        return self._fallback_headers(kind, url, referer)

    def _get_browser(self, url, kind=KIND_XHR, referer=None, retry=True, **kwargs):
        """Paced, measured GET for TikTok first-party browser/API endpoints."""
        headers = self._headers_for(kind, url, referer)
        self._wait_for_gap("api")
        attempt = 0
        while True:
            started = time.monotonic()
            response = None
            try:
                response = self.http_client.get(url, headers=headers, **kwargs)
                status = getattr(response, "status_code", None)
                if status is None:
                    # Lightweight test doubles omit status_code (implicit 200).
                    status = StatusCode.OK
            except Exception as exc:
                self._record_outcome(kind, 0, time.monotonic() - started, None)
                if is_transient_transport_error(exc):
                    self._refresh_http_sessions()
                raise
            self._record_outcome(kind, status, time.monotonic() - started, response)
            if status >= 400:
                logger.warning(
                    f"[!] {kind} request returned HTTP {status}: {str(url)[:120]}"
                )
            if status in _RETRY_STATUSES and retry and attempt == 0:
                delay = self._retry_delay(status, response, attempt)
                _close_response(response)
                if delay > 0:
                    self._sleep(delay)
                attempt += 1
                continue
            # One bounded retry for 403/429/503; if the server is still
            # complaining afterwards the answer is a rate limit, not data.
            # ``retry=False`` callers (the redirect gate, the page fallback)
            # always receive the raw response, exactly as before.
            if retry and status in (403, 429, 503) and attempt:
                retry_after = self._retry_after_header(response)
                _close_response(response)
                raise RateLimitedError(
                    f"TikTok refused the request (HTTP {status}).",
                    status=status,
                    retry_after=retry_after,
                )
            return response

    def _get_third_party(self, url, extra_headers=None, **kwargs):
        """Paced, measured GET for cookie-free third-party signer services."""
        headers = self._headers_for(KIND_API, url)
        # Signer services must never see the TikTok identity or cookies.
        for key in list(headers):
            if key.lower() in ("x-device-id", "cookie", "set-cookie"):
                headers.pop(key, None)
        if extra_headers:
            headers.update(extra_headers)
        self._wait_for_gap("api")
        started = time.monotonic()
        try:
            response = self._http_client_third_party.get(
                url, headers=headers, **kwargs
            )
        except Exception as exc:
            self._record_outcome(KIND_API, 0, time.monotonic() - started, None)
            if is_transient_transport_error(exc):
                self._refresh_http_sessions()
            raise
        status = getattr(response, "status_code", None)
        if status is None:
            status = StatusCode.OK
        self._record_outcome(KIND_API, status, time.monotonic() - started, response)
        if status >= 400:
            logger.warning(
                f"[!] third-party signer returned HTTP {status}: {str(url)[:120]}"
            )
        return response

    _DEFAULT_VERIFY_FP = (
        # Captured placeholder for the anonymous flow. Whenever the caller
        # provides a real `verifyFp`/`__ac_verifyfp` cookie (the authenticated
        # case) the per-user value wins over this shipped sample, so a stale
        # shared token is never sent alongside a per-instance device id.
        "verify_mh4yf0uq_rdjp1Xwt_OoTk_4Jrf_AS8H_sp31opbnJFre"
    )

    def _odin_id(self) -> str:
        """A stable, per-instance Odin id (generated once, cached on self)."""
        value = getattr(self, "_odin_id_value", None)
        if value:
            return value
        value = str(
            secrets.randbelow(9_000_000_000_000_000_000) + 1_000_000_000_000_000_000
        )
        self._odin_id_value = value
        return value

    def _verify_fp_value(self) -> str:
        """Per-user verifyFp from cookies when available; a placeholder otherwise."""
        cookies = getattr(self, "cookies", None)
        try:
            items = dict(cookies or {})
        except AttributeError:  # a jar-like iterable of (name, value) pairs
            try:
                items = {str(c.name): str(c.value) for c in cookies}
            except Exception:
                items = {}
        except Exception:
            items = {}
        for name, value in items.items():
            if str(name).strip().lower() in ("verifyfp", "__ac_verifyfp") and value:
                return str(value)
        return self._DEFAULT_VERIFY_FP

    def _followers_url(
        self,
        identity: dict,
        *,
        ms_token: str = "",
        max_cursor: int = 0,
        sec_uid: str | None = None,
    ) -> str:
        """Build the followers list query from live identity data.

        Unlike the previous string-swap layer, every identity field (locale,
        region, platform, UA, tz) comes from the profile at request time; the
        only baked-in values are fixed page-format fields (scene, count, screen
        size, history_len) and the signature tokens, which are per-instance.
        """
        params = {
            "WebIdLastTime": str(int(time.time())),
            "aid": "1988",
            "app_language": identity["locale"],
            "app_name": "tiktok_web",
            "browser_language": identity["locale"],
            "browser_name": "Mozilla",
            "browser_online": "true",
            "browser_platform": identity["platform"],
            "browser_version": identity["ua"],
            "channel": "tiktok_web",
            "cookie_enabled": "true",
            "count": "5",
            "data_collection_enabled": "true",
            "device_id": identity["device_id"],
            "device_platform": "web_pc",
            "focus_state": "true",
            "from_page": "user",
            "history_len": "3",
            "is_fullscreen": "false",
            "is_page_visible": "true",
            "maxCursor": str(int(max_cursor or 0)),
            "minCursor": "0",
            "odinId": self._odin_id(),
            "os": identity["os"],
            "priority_region": identity["region"],
            "referer": "",
            "scene": "21",
            "screen_height": "1080",
            "screen_width": "1920",
            "tz_name": _REGION_TZ.get(identity["region"], "Etc/UTC"),
            "user_is_login": "true" if self._has_cookies() else "false",
            "webcast_language": identity["locale"],
            "msToken": ms_token,
            "verifyFp": self._verify_fp_value(),
        }
        if sec_uid:
            params["secUid"] = str(sec_uid)
        return f"{self.BASE_URL}/api/user/list/?" + urlencode(params)

    @staticmethod
    def _read_ms_token(result) -> str:
        """Pull the msToken a response refreshed, from jar or header."""
        if result is None:
            return ""
        jar = getattr(result, "cookies", None)
        if jar is not None:
            try:
                value = jar.get("msToken") or jar.get("mstoken")
            except Exception:
                value = None
            if value:
                return str(value)
        headers = getattr(result, "headers", None) or {}
        try:
            items = (
                headers.items()
                if hasattr(headers, "items")
                else [(str(k), v) for k, v in headers]
            )
            for key, value in items:
                if str(key).lower() == "mstoken" and value:
                    return str(value)
        except Exception:
            pass
        return ""

    def _is_authenticated(self) -> bool:
        response = self._get_browser(f"{self.BASE_URL}/foryou", KIND_NAV)
        try:
            response.raise_for_status()
            content = response.text
            return "login-title" not in content
        finally:
            _close_response(response)

    @staticmethod
    def _redirect_is_gate(target: str) -> bool:
        """True when a redirect destination is a login/CAPTCHA/region gate."""
        parsed = urlparse(target)
        host_parts = re.split(r"[.\-_]", (parsed.hostname or "").lower())
        path_parts = re.split(r"[/.\-_]+", parsed.path.lower())
        # ``/@username/live`` is an ordinary profile URL, not a gate even if
        # the username happens to contain a marker word.
        path_parts = [part for part in path_parts if part and not part.startswith("@")]
        if any(part in _GATE_SEGMENTS for part in host_parts + path_parts):
            return True
        query = parsed.query.lower()
        return any(marker in query for marker in _GATE_QUERY_MARKERS)

    def is_country_blacklisted(self) -> bool:
        """Check whether the LIVE page is behind a login/CAPTCHA/region gate.

        A bare 3xx is not a block: TikTok routinely normalises ``/live`` to
        ``/live/`` with a 308. Follow benign same-host redirects and flag only
        destinations that actually look like a gate, so a harmless
        normalisation cannot abort a recording run.
        """
        return self._is_gated_redirect(f"{self.BASE_URL}/live", 0)

    def _is_gated_redirect(self, url: str, depth: int) -> bool:
        response = self._get_browser(url, KIND_NAV, allow_redirects=False)
        try:
            if not self._is_redirect(getattr(response, "status_code", None)):
                return False

            headers = getattr(response, "headers", None) or {}
            try:
                location = headers.get("Location") or headers.get("location") or ""
            except Exception:
                location = ""
        finally:
            _close_response(response)
        if not isinstance(location, str) or not location.strip():
            # A Location-less 3xx cannot be identified as a gate.
            return False

        # Relative Locations resolve against the URL that produced them.
        target = urljoin(url, location.strip())
        parsed = urlparse(target)
        host = (parsed.hostname or "").lower().rstrip(".")
        request_host = (urlparse(url).hostname or "").lower().rstrip(".")
        trusted_host = host == "tiktok.com" or host.endswith(".tiktok.com")
        if (
            parsed.scheme not in ("http", "https")
            or not parsed.netloc
            or parsed.username
            or parsed.password
            or not trusted_host
            or depth >= 3
            or target == url
        ):
            # Off-site, looping or unknown destinations are not a provable
            # country gate; never abort the run on them. Validate destination
            # BEFORE inspecting path/query gate markers.
            return False
        if self._redirect_is_gate(target):
            return True
        if host != request_host:
            return False
        # Benign same-host normalisation: judge the destination, not the 3xx.
        return self._is_gated_redirect(target, depth + 1)

    @staticmethod
    def parse_room_streams(data: dict) -> list[dict]:
        """Parse quality-labelled stream URLs out of a room/info payload.

        Pure function (no I/O) so callers can reuse one payload for live state,
        metadata and playback URLs. Returns dicts of {label, url, format,
        level}, best-first, with FLV ahead of HLS because it starts sooner.
        """
        out: list[dict] = []
        seen: set[str] = set()

        def add(label, url, fmt, level=0):
            if not url or not isinstance(url, str) or url in seen:
                return
            if _is_only_audio_url(url):
                # Audio-only renditions must never splice into a recording.
                return
            seen.add(url)
            out.append(
                {
                    "label": label or "Stream",
                    "url": url,
                    "format": fmt,
                    "level": level,
                }
            )

        room_data = data if isinstance(data, dict) else {}
        room = room_data.get("data")
        room = room if isinstance(room, dict) else {}
        stream_url = room.get("stream_url")
        stream_url = stream_url if isinstance(stream_url, dict) else {}

        live_core = stream_url.get("live_core_sdk_data")
        live_core = live_core if isinstance(live_core, dict) else {}
        sdk = live_core.get("pull_data")
        sdk = sdk if isinstance(sdk, dict) else {}
        raw = sdk.get("stream_data")
        options = sdk.get("options")
        options = options if isinstance(options, dict) else {}
        qualities = options.get("qualities")
        qualities = qualities if isinstance(qualities, list) else []
        level_map = {q.get("sdk_key"): q for q in qualities if isinstance(q, dict)}

        # Malformed SDK data must not discard independently valid legacy URLs.
        if raw:
            try:
                sd_root = json.loads(raw)
            except (TypeError, ValueError, UnicodeDecodeError):
                sd_root = {}
            sd_root = sd_root if isinstance(sd_root, dict) else {}
            sd = sd_root.get("data", {})
            sd = sd if isinstance(sd, dict) else {}
            try:
                ordered = sorted(
                    sd.keys(),
                    key=lambda k: _safe_level(
                        (level_map.get(k) if isinstance(level_map.get(k), dict) else {}).get("level", -1)
                    ),
                    reverse=True,
                )
            except Exception:
                ordered = list(sd.keys())
            for key in ordered:
                try:
                    meta = level_map.get(key)
                    meta = meta if isinstance(meta, dict) else {}
                    entry = sd.get(key)
                    entry = entry if isinstance(entry, dict) else {}
                    main = entry.get("main")
                    main = main if isinstance(main, dict) else {}
                    if str(key).lower() == "ao":
                        continue
                    label = meta.get("name") or meta.get("sdk_key") or key
                    lvl = meta.get("level", 0) or 0
                    flv_url = main.get("flv")
                    add(label, flv_url, _stream_format_for_url(flv_url, "flv"), lvl)
                    hls_url = main.get("hls") or main.get("m3u8")
                    add(label, hls_url, _stream_format_for_url(hls_url, "hls"), lvl)
                except Exception:
                    continue

        # Independent legacy sources are processed even when SDK shape checks
        # failed. Iterate every key: TikTok keeps adding quality labels.
        flv_pull = stream_url.get("flv_pull_url") or {}
        if isinstance(flv_pull, dict):
            for key, url in flv_pull.items():
                add(key, url, _stream_format_for_url(url, "flv"))
        elif isinstance(flv_pull, str):
            add("FLV", flv_pull, _stream_format_for_url(flv_pull, "flv"))
        for hls_field in ("hls_pull_url", "hls_pull_url_map"):
            hls_pull = stream_url.get(hls_field)
            if isinstance(hls_pull, dict):
                for key, url in hls_pull.items():
                    add(key, url, _stream_format_for_url(url, "hls"))
            elif isinstance(hls_pull, str):
                add(
                    "HLS" if hls_field == "hls_pull_url" else hls_field,
                    hls_pull,
                    _stream_format_for_url(hls_pull, "hls"),
                )

        rtmp_pull = stream_url.get("rtmp_pull_url")
        if isinstance(rtmp_pull, dict):
            for key, url in rtmp_pull.items():
                add(key, url, _stream_format_for_url(url, "rtmp"))
        elif isinstance(rtmp_pull, str):
            add("RTMP", rtmp_pull, _stream_format_for_url(rtmp_pull, "rtmp"))

        out.sort(key=lambda s: (s["format"] != "flv", -_safe_level(s.get("level"))))
        return out

    def _room_info_payload(self, room_id: str, referer: str | None = None) -> dict:
        """Fetch the room/info payload once (the single source of live state).

        ``referer`` is the page a browser would be on when firing this XHR
        (the creator's live page when known), so the fetch metadata matches
        the navigation that precedes it instead of always claiming the root.
        """
        bump("room_info")
        response = self._get_browser(
            f"{self.WEBCAST_URL}/webcast/room/info/?aid=1988&room_id={room_id}",
            KIND_XHR,
            referer=referer,
        )
        try:
            return response.json()
        finally:
            _close_response(response)

    def check_alive_batch(self, room_ids: list[str], chunk_size: int = 50) -> set[str]:
        """Check many rooms for liveness in one request per chunk.

        Used as a cheap gate before fetching full room info for each account.
        """
        alive: set[str] = set()
        identity = self.browser_identity()
        region = identity["region"] if getattr(self, "profile", None) else "CH"
        user_is_login = "true" if self._has_cookies() else "false"
        for start in range(0, len(room_ids), chunk_size):
            chunk = room_ids[start:start + chunk_size]
            response = None
            try:
                bump("check_alive_batch")
                response = self._get_browser(
                    f"{self.WEBCAST_URL}/webcast/room/check_alive/"
                    f"?aid=1988&region={region}&room_ids={','.join(chunk)}"
                    f"&user_is_login={user_is_login}",
                    KIND_XHR,
                )
                data = response.json()
            except Exception as exc:
                # Cheap gate, but an unknown/blocked outcome is not evidence
                # the rooms are offline: propagate so callers fall back to
                # full checks instead of marking accounts offline.
                if _room_check_is_unknown(exc):
                    raise
                continue
            finally:
                _close_response(response)
            entries = data.get("data") if isinstance(data, dict) else None
            if not isinstance(entries, list):
                continue
            for index, entry in enumerate(entries):
                if not isinstance(entry, dict) or not entry.get("alive"):
                    continue
                room_id = str(
                    entry.get("room_id")
                    or entry.get("roomId")
                    or entry.get("id")
                    or ""
                )
                if not room_id and len(entries) == len(chunk):
                    # Some responses omit the id but preserve request order.
                    room_id = chunk[index]
                if room_id:
                    alive.add(room_id)
        return alive

    def resolve_stream(
        self, room_id: str, user: str | None = None
    ) -> tuple[bool, dict, list[dict]]:
        """Resolve live state, payload and stream URLs in one pass.

        Uses a single room/info request in the normal case. The restricted-room
        (4003110) branch keeps the page/CDN fallback, which may add one probe.
        """
        if not room_id:
            return False, {}, []

        # room/info alone is authoritative: status_code + status + stream URLs.
        # Dropping the separate check_alive call halves every full check.
        # A persistent WAF/rate-limit refusal is *not* a "not live" answer and
        # must not be reported as one.
        try:
            payload = self._room_info_payload(
                room_id,
                referer=f"{self.BASE_URL}/@{user}/live" if user else None,
            )
        except RateLimitedError:
            raise
        except Exception as exc:
            # UNKNOWN is not OFFLINE. Transient transport, timeout, challenge
            # and malformed-response failures must not end a live recording.
            if _room_check_is_unknown(exc):
                raise
            return False, {}, []
        if not isinstance(payload, dict):
            return False, {}, []

        status_code = payload.get("status_code", 0)
        streams = self.parse_room_streams(payload)
        room_data = payload.get("data") or {}
        if not isinstance(room_data, dict):
            # A list/string in `data` is not room state: treat it as no data
            # instead of crashing the whole resolve with AttributeError.
            room_data = {}
        owner = room_data.get("owner") or {}
        if not isinstance(owner, dict):
            owner = {}

        if status_code == 4003110:
            # 4003110 can mean a restricted room or a stale room id. The
            # check_alive gate alone is not enough to keep ended streams live.
            if streams and self._has_playable_stream_from_page(payload):
                return True, payload, streams
            page_user = owner.get("display_id") or owner.get("unique_id") or user
            if not streams:
                # A restricted room often exposes no URLs at all in its payload.
                # Recover one from the creator's public LIVE page before giving up.
                if not page_user:
                    return False, payload, []
                fallback_url = self._get_stream_url_from_page(page_user)
                if not fallback_url:
                    return False, payload, []
                fmt = "hls" if ".m3u8" in fallback_url.lower() else "flv"
                streams = [
                    {
                        "label": "Live page",
                        "url": fallback_url,
                        "format": fmt,
                        "level": 0,
                    }
                ]
                return True, payload, streams
            page_room_id = self._get_room_id_from_live_page(page_user) if page_user else None
            return bool(page_room_id and str(page_room_id) == str(room_id)), payload, streams

        if status_code != 0:
            return False, payload, []
        room_status = room_data.get("status")
        if room_status is not None and str(room_status) != "2":
            return False, payload, []
        if not streams:
            return False, payload, []
        return True, payload, streams

    def is_room_alive(self, room_id: str) -> bool:
        """Check whether the user is live (thin wrapper around resolve_stream)."""
        if not room_id:
            raise UserLiveError(TikTokError.USER_NOT_CURRENTLY_LIVE)
        return self.resolve_stream(room_id)[0]

    def _has_playable_stream_from_page(self, room_info: dict) -> bool:
        """Check whether a restricted room response still exposes stream data."""
        room_data = room_info.get("data") or {}
        stream_url = room_data.get("stream_url") or {}
        sdk = (stream_url.get("live_core_sdk_data") or {}).get("pull_data") or {}
        return self._has_playable_stream_from_room_data(
            stream_url, sdk.get("stream_data")
        )

    def _has_playable_stream_from_room_data(
        self, stream_url: dict, sdk_stream_data: str | None
    ) -> bool:
        """Probe one current CDN URL so stale room metadata is not considered live."""
        bump("cdn_probe")
        candidates: list[str] = []
        if sdk_stream_data:
            try:
                sdk_data = json.loads(sdk_stream_data).get("data", {})
                for sdk_key, entry in sdk_data.items():
                    if str(sdk_key).lower() == "ao":
                        continue
                    url = (entry.get("main") or {}).get("flv") or (
                        entry.get("main") or {}
                    ).get("hls")
                    if url:
                        candidates.append(url)
            except (TypeError, ValueError, AttributeError):
                pass

        flv_pull_url = stream_url.get("flv_pull_url") or {}
        if isinstance(flv_pull_url, dict):
            candidates.extend(flv_pull_url.values())
        for key in ("hls_pull_url", "rtmp_pull_url"):
            url = stream_url.get(key)
            if isinstance(url, str):
                candidates.append(url)

        probe_client = getattr(self, "_http_client_stream", None) or self.http_client
        for url in candidates:
            if _is_only_audio_url(url):
                continue
            if not isinstance(url, str) or not url.startswith(("http://", "https://")):
                continue
            try:
                response = probe_client.get(
                    url,
                    headers=self._headers_for(KIND_MEDIA, url),
                    stream=True,
                    timeout=(5, 8),
                    allow_redirects=True,
                )
                try:
                    if response.status_code != StatusCode.OK:
                        continue
                    first_chunk = next(response.iter_content(chunk_size=1), b"")
                    if first_chunk:
                        return True
                finally:
                    response.close()
            except Exception:
                continue
        return False

    def get_sec_uid(self):
        """
        Returns the sec_uid of the authenticated user.
        """
        response = self._get_browser(f"{self.BASE_URL}/foryou", KIND_NAV)
        try:
            text = response.text
        finally:
            _close_response(response)

        sec_uid = re.search('"secUid":"(.*?)",', text)
        if sec_uid:
            sec_uid = sec_uid.group(1)

        return sec_uid

    def get_user_from_room_id(self, room_id) -> str:
        """
        Given a room_id, I get the username
        """
        response = self._get_browser(
            f"{self.WEBCAST_URL}/webcast/room/info/?aid=1988&room_id={room_id}",
            KIND_XHR,
        )
        try:
            data = response.json()
        finally:
            _close_response(response)

        if "Follow the creator to watch their LIVE" in json.dumps(data):
            raise UserLiveError(TikTokError.ACCOUNT_PRIVATE_FOLLOW)

        if "This account is private" in json.dumps(data):
            raise UserLiveError(TikTokError.ACCOUNT_PRIVATE)

        data_dict = data if isinstance(data, dict) else {}
        inner = data_dict.get("data")
        inner = inner if isinstance(inner, dict) else {}
        owner = inner.get("owner")
        owner = owner if isinstance(owner, dict) else {}
        display_id = owner.get("display_id")
        if display_id is None:
            raise TikTokRecorderError(TikTokError.USERNAME_ERROR)

        return display_id

    def get_room_and_user_from_url(self, live_url: str, depth: int = 0):
        """Resolve a creator from any TikTok URL: profile, /live, or short link."""
        if not isinstance(live_url, str) or not live_url.strip():
            raise InvalidRedirectError(TikTokError.INVALID_TIKTOK_LIVE_URL)
        live_url = live_url.strip()
        try:
            parsed_input = urlparse(live_url)
            parsed_port = parsed_input.port
        except (TypeError, ValueError):
            raise InvalidRedirectError(TikTokError.INVALID_TIKTOK_LIVE_URL)
        if (
            parsed_input.scheme.lower() not in ("http", "https")
            or not parsed_input.netloc
            or parsed_input.username
            or parsed_input.password
            or parsed_port not in (None, 80, 443)
            or _trusted_tiktok_hostname(live_url) is None
        ):
            raise InvalidRedirectError(TikTokError.INVALID_TIKTOK_LIVE_URL)
        parsed_input = parsed_input._replace(scheme=parsed_input.scheme.lower())

        response = self._get_browser(
            live_url, KIND_NAV, allow_redirects=False
        )
        try:
            content = response.text or ""
            status = response.status_code
            location = ""
            if self._is_redirect(status):
                try:
                    location = response.headers.get("Location", "") or ""
                except Exception:
                    pass
        finally:
            _close_response(response)

        if self._is_redirect(status):
            if not location or not isinstance(location, str):
                raise InvalidRedirectError(TikTokError.INVALID_TIKTOK_LIVE_URL)
            # Location may be relative ("/@user/live") — resolve it against the
            # URL that produced the redirect, not against the site root.
            target = urljoin(live_url, location)
            try:
                parsed = urlparse(target)
                parsed_port = parsed.port
            except (TypeError, ValueError):
                raise InvalidRedirectError(TikTokError.INVALID_TIKTOK_LIVE_URL)
            if (
                parsed.scheme.lower() not in ("http", "https")
                or not parsed.netloc
                or parsed.username
                or parsed.password
                or parsed_port not in (None, 80, 443)
                or _trusted_tiktok_hostname(target) is None
                or depth >= 5
                or target.rstrip("/") == live_url.rstrip("/")
            ):
                # Loop, bad scheme or off-site Location: never label this as a
                # country block (it is a broken/short link, not a region gate).
                raise InvalidRedirectError(TikTokError.INVALID_TIKTOK_LIVE_URL)
            # vm.tiktok.com and region redirects land on the real profile.
            return self.get_room_and_user_from_url(target, depth + 1)

        user = None
        # /live URLs, profile URLs, and URLs with query strings all work.
        for source in (live_url, content):
            match = re.search(
                r"(?:https?://)?(?:www\.|vm\.|vt\.)?tiktok\.com/@([^/?#\s\"'<>]+)",
                source,
                re.IGNORECASE,
            )
            if match:
                user = match.group(1).strip("/")
                break

        if not user:
            raise LiveNotFound(TikTokError.INVALID_TIKTOK_LIVE_URL)

        return user, self.get_room_id_from_user(user)

    def _old_get_room_id_from_user(self, user: str) -> str:
        bump("room_lookup_legacy")
        params = {"uniqueId": user, "giftInfo": "false"}

        response = self._get_third_party(
            f"{self.EULER_API}/webcast/room_info",
            extra_headers={"x-api-key": ""},
            params=params,
        )
        try:
            if response.status_code != 200:
                raise UserLiveError(TikTokError.ROOM_ID_ERROR)

            data = response.json()
        finally:
            _close_response(response)

        data_dict = data if isinstance(data, dict) else {}
        inner = data_dict.get("data")
        inner = inner if isinstance(inner, dict) else {}
        room_info = inner.get("room_info")
        room_info = room_info if isinstance(room_info, dict) else {}
        room_id = room_info.get("id")
        if not room_id:
            raise UserLiveError(TikTokError.ROOM_ID_ERROR)

        return room_id

    def _get_room_id_from_tiktok_api(self, user: str) -> str | None:
        """Resolve a live room through TikTok's own user-room endpoints."""
        bump("room_lookup_tiktok")
        identity = self.browser_identity()
        web_params = {
            "aid": 1988,
            "app_language": identity["locale"],
            "app_name": "tiktok_web",
            "browser_language": identity["locale"],
            "browser_name": "Mozilla",
            "browser_online": "true",
            "browser_platform": identity["platform"],
            "browser_version": identity["ua"],
            "channel": "tiktok_web",
            "cookie_enabled": "true",
            "device_id": identity["device_id"],
            "device_platform": "web_pc",
            "focus_state": "true",
            "from_page": "user",
            "history_len": getattr(self, "_history_len", "4"),
            "is_fullscreen": "false",
            "is_page_visible": "true",
            "os": identity["os"],
            "priority_region": identity["region"],
            "region": identity["region"],
            "user_is_login": "true" if self._has_cookies() else "false",
            "webcast_language": identity["language"],
            "uniqueId": user,
            "sourceType": 54,
        }
        endpoints = (
            (self.API_URL, web_params),
            (
                f"{self.WEBCAST_URL}/webcast/user/room/",
                web_params,
            ),
        )

        for endpoint, params in endpoints:
            response = None
            try:
                response = self._get_browser(
                    endpoint, KIND_XHR, params=params,
                    referer=f"{self.BASE_URL}/@{user}",
                )
                if response.status_code != StatusCode.OK:
                    continue
                data = response.json()
            except Exception:
                # A rate-limited or malformed endpoint simply falls through to
                # the next resolver; the bounded retry lives in _get_browser.
                continue
            finally:
                _close_response(response)

            if not isinstance(data, dict):
                continue
            room = data.get("room") or data.get("data") or {}
            if not isinstance(room, dict):
                continue
            room_info = room.get("room_info")
            room_info = room_info if isinstance(room_info, dict) else {}
            room_user = room.get("user")
            room_user = room_user if isinstance(room_user, dict) else {}

            room_id = (
                room.get("room_id")
                or room.get("roomId")
                or room_info.get("id")
                or room_info.get("room_id")
                or room_user.get("roomId")
                or room_user.get("room_id")
            )
            if room_id:
                return str(room_id)

        return None

    def _get_room_id_from_live_page(self, user: str) -> str | None:
        """Extract a room ID embedded in the creator's public LIVE page."""
        bump("room_lookup_page")
        response = None
        try:
            response = self._get_browser(
                f"{self.BASE_URL}/@{user}/live", KIND_NAV, retry=False
            )
            if response.status_code != StatusCode.OK:
                return None
            content = response.text
        except Exception:
            return None
        finally:
            _close_response(response)
        patterns = (
            r'"roomId"\s*:\s*"(\d+)"',
            r'"room_id"\s*:\s*"(\d+)"',
            r'"roomId"\s*:\s*(\d+)',
            r'"room_id"\s*:\s*(\d+)',
        )
        for pattern in patterns:
            match = re.search(pattern, content)
            if match:
                return match.group(1)
        return None

    def _tikrec_get_room_id_signed_url(self, user: str) -> str:
        bump("tikrec")
        response = None
        try:
            response = self._get_third_party(
                f"{self.TIKREC_API}/tiktok/room/api/sign",
                params={"unique_id": user},
                timeout=(5, 10),
            )
            response.raise_for_status()
            try:
                data = response.json()
            except ValueError as e:
                raise TikRecUnavailableError(
                    "tikrec signing service returned an invalid response "
                    "(expected JSON, got something else — the service may be down)."
                ) from e
        except TikRecUnavailableError:
            raise
        except Exception as e:
            raise TikRecUnavailableError(
                f"tikrec signing service is unreachable: {e}"
            ) from e
        finally:
            _close_response(response)

        signed_path = data.get("signed_path")
        if not signed_path:
            raise TikRecUnavailableError(
                "tikrec signing service did not return a signed_path "
                "(the service may be down or overloaded)."
            )

        return f"{self.BASE_URL}{signed_path}"

    def _legacy_room_id(self, user: str) -> str | None:
        """Live-page scrape, then the unsigned legacy room API."""
        room_id = self._get_room_id_from_live_page(user)
        if room_id:
            return room_id
        return self._old_get_room_id_from_user(user)

    def get_room_id_from_user(self, user: str) -> str | None:
        """Given a username, get the room_id.

        The third-party tikrec signer is optional: when disabled (or down) we
        fall back entirely to TikTok's own endpoints and the live page.
        """
        room_id = self._get_room_id_from_tiktok_api(user)
        if room_id:
            return room_id

        if self.use_tikrec:
            try:
                signed_url = self._tikrec_get_room_id_signed_url(user)
            except TikRecUnavailableError as e:
                logger.warning(
                    f"[!] tikrec is unavailable ({e}). "
                    "Falling back to unsigned API — recording continues but may be less reliable."
                )
                return self._legacy_room_id(user)

            response = None
            try:
                response = self._get_browser(signed_url, KIND_XHR)
                content = response.text
                if not content or "Please wait" in content:
                    logger.warning(
                        "[!] TikTok/TikRec room lookup was challenged; "
                        "falling back to the legacy room API."
                    )
                    return self._legacy_room_id(user)
                data = response.json()
            except ValueError:
                return self._legacy_room_id(user)
            except Exception as e:
                logger.warning(f"[!] Signed room lookup failed ({e}); using legacy API.")
                return self._legacy_room_id(user)
            finally:
                _close_response(response)

            # The signer can report a missing/private user as `null` (or even
            # return a non-object body). Fall through to the legacy resolvers
            # instead of raising AttributeError out of the lookup chain.
            signed_data = data.get("data") if isinstance(data, dict) else None
            signed_user = signed_data.get("user") if isinstance(signed_data, dict) else None
            room_id = (
                signed_user.get("roomId") if isinstance(signed_user, dict) else None
            )
            if room_id:
                return str(room_id)

        return self._legacy_room_id(user)

    def get_followers_list(self, sec_uid) -> list:
        """
        Returns all followers for the authenticated user by paginating
        """
        followers = []
        cursor = 0
        has_more = True

        identity = self.browser_identity()
        # Seed: one minimal request to land the msToken cookie/header the crawl
        # pages need. The token is then refreshed from every page response,
        # because TikTok rotates it on each exchange.
        seed_url = self._followers_url(identity, ms_token="", max_cursor=0)
        ms_resp = self._get_browser(seed_url, KIND_XHR)
        try:
            ms_token = self._read_ms_token(ms_resp)
        finally:
            _close_response(ms_resp)
        if not ms_token:
            logger.warning(
                "[!] No msToken on the followers seed request; the crawl may "
                "keep failing until a valid token is issued."
            )

        while has_more:
            url = self._followers_url(
                identity,
                ms_token=ms_token,
                max_cursor=cursor,
                sec_uid=sec_uid,
            )
            response = self._get_browser(url, KIND_XHR)
            try:
                if response.status_code != StatusCode.OK:
                    raise TikTokRecorderError("Failed to retrieve followers list.")

                if not response.content:
                    raise TikTokRecorderError("Empty response from TikTok followers API.")

                data = response.json()
            finally:
                _close_response(response)

            refreshed = self._read_ms_token(response)
            if refreshed and refreshed != ms_token:
                ms_token = refreshed

            if not isinstance(data, dict):
                raise TikTokRecorderError("Invalid response from TikTok followers API.")

            user_list = data.get("userList") or []
            if not isinstance(user_list, list):
                # TikTok may send null here when the list is unavailable.
                user_list = []

            for user in user_list:
                if not isinstance(user, dict):
                    continue
                details = user.get("user") or {}
                if not isinstance(details, dict):
                    continue
                username = details.get("uniqueId")
                if username:
                    followers.append(username)

            has_more = data.get("hasMore", False)
            new_cursor = data.get("maxCursor", 0)

            if not new_cursor or new_cursor == cursor:
                break

            cursor = new_cursor

        if not followers:
            raise TikTokRecorderError("Followers list is empty.")

        return followers

    def _get_stream_url_from_page(self, user: str) -> str | None:
        """
        Fallback: fetch the live page HTML and extract the stream URL directly.
        Used when the webcast API returns status code 4003110 (WAF/access restriction).
        """
        response = None
        try:
            live_page_url = f"{self.BASE_URL}/@{user}/live"
            response = self._get_browser(live_page_url, KIND_NAV, retry=False)
            if response.status_code != StatusCode.OK:
                return None
            content = response.text
        except Exception as e:
            logger.warning(f"Failed to extract stream URL from page: {e}")
            return None
        finally:
            _close_response(response)

        try:
            flv_matches = re.findall(r'https?://[^\s"\'<>]+\.flv[^\s"\'<>]*', content)
            if flv_matches:
                # Prefer original (_or4) or SD quality
                for url in flv_matches:
                    url = html.unescape(url.rstrip("\\"))
                    if "_or4" in url or "_sd" in url:
                        logger.info(f"Found stream URL from page: {url[:80]}...")
                        return url
                return html.unescape(flv_matches[0].rstrip("\\"))

            hls_matches = re.findall(r'https?://[^\s"\'<>]+\.m3u8[^\s"\'<>]*', content)
            if hls_matches:
                return html.unescape(hls_matches[0].rstrip("\\"))

            return None
        except Exception as e:
            logger.warning(f"Failed to extract stream URL from page: {e}")
            return None

    def get_live_urls(self, room_id: str, user: str = None) -> list[str]:
        """Return candidate CDN URLs (flv or m3u8) from a single room/info call.

        If the API returns status code 4003110 and a username is provided,
        falls back to scraping the live page directly.
        """
        try:
            data = self._room_info_payload(
                room_id,
                referer=f"{self.BASE_URL}/@{user}/live" if user else None,
            )
        except Exception:
            data = {}
        if not isinstance(data, dict):
            data = {}

        if "This account is private" in json.dumps(data):
            raise UserLiveError(TikTokError.ACCOUNT_PRIVATE)

        status_code = data.get("status_code", 0)
        if status_code == 4003110:
            if user:
                logger.info(
                    "API blocked by WAF (4003110). Trying fallback: extract stream URL from live page..."
                )
                fallback_url = self._get_stream_url_from_page(user)
                if fallback_url:
                    return [fallback_url]
            raise UserLiveError(TikTokError.LIVE_RESTRICTION)

        room_data = data.get("data") or {}
        room_status = room_data.get("status")
        if room_status is not None and str(room_status) != "2":
            raise UserLiveError(TikTokError.USER_NOT_CURRENTLY_LIVE)

        streams = self.parse_room_streams(data)
        if not streams:
            logger.warning("No stream URLs found in room info.")
            return []
        return [s["url"] for s in streams]

    def get_live_url(self, room_id: str, user: str = None) -> str | None:
        """Return the first candidate CDN URL for the streaming."""
        live_urls = self.get_live_urls(room_id, user=user)
        if live_urls:
            return live_urls[0]
        return None

    def get_live_url_candidates(self, room_id: str, user: str = None) -> list[str]:
        """Return candidate CDN URLs for the streaming."""
        return self.get_live_urls(room_id, user=user)

    def download_live_stream(self, live_url: str):
        """Yield CDN chunks, recovering from a bounded number of TLS failures.

        Only failures that happen *before the first byte is emitted* are
        retried: a live CDN restarted mid-stream would duplicate bytes the
        recorder already wrote. Once streaming has started, a transport error
        propagates to the caller, whose outer loop rotates to the next CDN.
        Disk/write errors, cancellation and non-transport failures are never
        swallowed.
        """
        timeout = getattr(self, "stream_timeout", (10.0, 30.0))
        for attempt in range(_DOWNLOAD_TLS_RETRIES + 1):
            stream = None
            yielded = False
            try:
                stream = self._http_client_stream.get(
                    live_url,
                    headers=self._headers_for(KIND_MEDIA, url=live_url),
                    stream=True,
                    timeout=timeout,
                )
                stream.raise_for_status()
                for chunk in stream.iter_content(chunk_size=_DOWNLOAD_CHUNK_SIZE):
                    if chunk:
                        yielded = True
                        yield chunk
                return
            except BaseException as exc:
                if (
                    yielded
                    or attempt >= _DOWNLOAD_TLS_RETRIES
                    or isinstance(exc, (GeneratorExit, KeyboardInterrupt))
                    or not is_transient_transport_error(exc)
                ):
                    raise
                # A TLS record failure poisons pooled connections. Replace
                # them before retrying, then back off (never faster than the
                # current behaviour, which did not retry at all).
                self._refresh_http_sessions()
                delay = min(
                    _DOWNLOAD_RETRY_BASE_S * (2 ** attempt),
                    _DOWNLOAD_RETRY_MAX_S,
                )
                delay += random.uniform(0.0, _DOWNLOAD_RETRY_BASE_S)
                self._sleep(delay)
            finally:
                if stream is not None:
                    try:
                        stream.close()
                    except Exception:
                        pass
