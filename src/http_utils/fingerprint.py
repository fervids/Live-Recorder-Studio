"""One coherent browser identity for every outbound request.

All header sets are derived from a single Chrome version so the User-Agent,
the Sec-Ch-Ua brands and the curl_cffi impersonation target can never drift
apart. ``headers_for`` returns only the per-request overrides that differ from
curl_cffi's impersonation template; ``full_headers`` materialises a complete
set for plain ``requests`` sessions (Termux fallback, media proxying).
"""
from __future__ import annotations

import re
import secrets
from urllib.parse import urlparse

from utils.logger_manager import logger

KIND_NAV = "web_navigation"
KIND_XHR = "web_xhr"
KIND_MEDIA = "web_media"
KIND_API = "third_party_api"

# Coercion target when a requested Chrome major cannot be impersonated
# natively. Also the default version for every BrowserProfile.
DEFAULT_VERSION = "136"

# Known stable builds; an unknown major falls back to a coherent x.0.0.0 build.
_CHROME_BUILDS = {
    "152": "152.0.0.0",
    "151": "151.0.0.0",
    "150": "150.0.0.0",
    "146": "146.0.7680.80",
    "145": "145.0.7632.117",
    "142": "142.0.7444.175",
    "136": "136.0.7103.92",
    "135": "135.0.7049.115",
    "126": "126.0.6478.127",
}

# Majors whose ``chromeNN`` impersonation target is compiled into the curl_cffi
# builds this app supports (checked against the 0.17.0 native target list).
# Anything else — including a ``x.0.0.0`` fallback for an unlisted major — would
# force a lazy fingerprint download from a third-party API at session build
# time, failing closed on offline installs. ``BrowserProfile`` coerces to the
# default below instead of ever entering that path.
_NATIVE_IMPERSONATE_MAJORS = frozenset(
    {"136", "142", "145", "146", "150", "151", "152"}
)

# Minimum curl_cffi version shipping each native target (official targets
# page: 136 in 0.11.0, 142 in 0.14.0, 145/146 in 0.15.0, 150 in 0.16.1,
# 151/152 in 0.17.0b1). The pyproject pin admits older builds, so the offered
# majors are filtered by the *installed* version at runtime instead of
# offering targets the TLS layer will refuse with ImpersonateError.
_MAJOR_MIN_CURL_CFFI = {
    "136": (0, 11, 0),
    "142": (0, 14, 0),
    "145": (0, 15, 0),
    "146": (0, 15, 0),
    "150": (0, 16, 1),
    "151": (0, 17, 0),
    "152": (0, 17, 0),
}


def _installed_curl_cffi_version() -> tuple[int, ...] | None:
    """Installed curl_cffi version, read at call time.

    Reading ``curl_cffi.__version__`` on every call (rather than freezing it
    at import) keeps the filter patchable and correct if the environment's
    curl_cffi changes underneath a long-lived process.
    """
    module = globals().get("curl_cffi")
    if module is None:
        try:
            import curl_cffi as module
        except Exception:
            return None
    raw = getattr(module, "__version__", None) or getattr(module, "version", None)
    if not isinstance(raw, str):
        return None
    match = re.match(r"\s*(\d+(?:\.\d+)*)", raw)
    if not match:
        return None
    try:
        return tuple(int(part) for part in match.group(1).split("."))
    except ValueError:
        return None


def _version_at_least(version: tuple[int, ...], minimum: tuple[int, ...]) -> bool:
    width = max(len(version), len(minimum))
    padded = version + (0,) * (width - len(version))
    floor = minimum + (0,) * (width - len(minimum))
    return padded >= floor


def _supported_impersonate_majors() -> frozenset[str]:
    """Native majors the installed curl_cffi can actually serve.

    Unparsable/absent versions (and versions older than every mapped
    minimum) fall back to only the default major, which every supported
    curl_cffi build ships.
    """
    version = _installed_curl_cffi_version()
    if version is None:
        return frozenset({DEFAULT_VERSION})
    supported = frozenset(
        major
        for major in _NATIVE_IMPERSONATE_MAJORS
        if major in _MAJOR_MIN_CURL_CFFI
        and _version_at_least(version, _MAJOR_MIN_CURL_CFFI[major])
    )
    return supported or frozenset({DEFAULT_VERSION})

# Operating system reported by the *native* curl_cffi fingerprint for each
# supported major. The target decides the OS of the TLS/ALPN behavior, so the
# User-Agent and the client hints must tell the same story: a Windows UA on a
# macOS handshake is exactly the kind of drift this module exists to prevent.
# (Verified against the compiled-in specs: 136..150 are macOS builds, 151/152
# are Windows builds.)
_CHROME_OS = {
    "136": "macOS",
    "142": "macOS",
    "145": "macOS",
    "146": "macOS",
    "150": "macOS",
    "151": "Windows",
    "152": "Windows",
}

# The UA platform token for each OS, as real Chrome emits it.
_UA_OS_TOKENS = {
    "Windows": "Windows NT 10.0; Win64; x64",
    "macOS": "Macintosh; Intel Mac OS X 10_15_7",
    "Linux": "X11; Linux x86_64",
}

# The Sec-Ch-Ua-Platform value for each OS, as real Chrome emits it.
_HINT_PLATFORM_VALUES = {
    "Windows": '"Windows"',
    "macOS": '"macOS"',
    "Linux": '"Linux"',
}

_NAV_ACCEPT = (
    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,"
    "image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"
)
_JSON_ACCEPT = "application/json, text/plain, */*"

# Two-label suffixes need a third label to form the registrable domain.
_TWO_LABEL_SUFFIXES = {"co.uk", "com.au", "co.jp", "com.br", "co.nz", "co.in"}


def _new_device_id() -> str:
    """A stable-looking web device id, in the same range TikTok issues."""
    return str(secrets.randbelow(9_000_000_000_000_000_000) + 1_000_000_000_000_000_000)


def _version_parts(version: str) -> tuple[str, str]:
    raw = str(version or "136").strip()
    lowered = raw.lower()
    # Accept the same "chrome136" spelling used by settings and callers as
    # well as the "chrome/136" form, otherwise the major becomes "chrome136"
    # and both the UA build and the derived impersonation target are mangled.
    if lowered.startswith("chrome/"):
        raw = raw[7:]
    elif lowered.startswith("chrome"):
        raw = raw[6:]
    # "chrome 136" (and "chrome/ 136") leave leading whitespace behind after
    # the prefix is removed; without another strip the major becomes " 136"
    # and both the UA build and the impersonation target are mangled.
    raw = raw.strip()
    parts = raw.split(".")
    major = parts[0] or "136"
    build = raw if len(parts) > 1 else _CHROME_BUILDS.get(major, f"{major}.0.0.0")
    return major, build


def _host(url: str | None) -> str:
    if not url:
        return ""
    text = str(url).strip()
    if "://" not in text:
        text = "https://" + text
    try:
        return (urlparse(text).hostname or "").lower().rstrip(".")
    except Exception:
        return ""


def _origin(url: str | None) -> str:
    if not url:
        return ""
    text = str(url)
    if "://" not in text:
        text = "https://" + text
    try:
        parsed = urlparse(text)
    except Exception:
        return ""
    if not parsed.scheme:
        return ""
    try:
        # .port raises ValueError for malformed ports (e.g. "https://h:bad/").
        # A garbage port must not break request-header construction.
        hostname = parsed.hostname
        port = parsed.port
    except ValueError:
        return ""
    if not hostname:
        return ""
    host = hostname.lower().rstrip(".")
    if port and not ((parsed.scheme == "https" and port == 443) or (parsed.scheme == "http" and port == 80)):
        host = f"{host}:{port}"
    return f"{parsed.scheme.lower()}://{host}"


def _registrable(host: str) -> str:
    parts = [p for p in host.split(".") if p]
    if len(parts) <= 2:
        return host
    if ".".join(parts[-2:]) in _TWO_LABEL_SUFFIXES and len(parts) >= 3:
        return ".".join(parts[-3:])
    return ".".join(parts[-2:])


def _site_relation(url: str | None, referer: str | None) -> str:
    """Return the Sec-Fetch-Site value implied by a URL and its referrer."""
    if not referer:
        return "none"
    if _origin(url) == _origin(referer):
        return "same-origin"
    target, source = _host(url), _host(referer)
    if target and source and _registrable(target) == _registrable(source):
        return "same-site"
    return "cross-site"


def _default_referer(url: str | None) -> str:
    """A real in-site referrer for XHRs when the caller did not supply one."""
    origin = _origin(url)
    if is_tiktok_host(url):
        # Browser XHRs to webcast.tiktok.com come from the main TikTok site.
        return "https://www.tiktok.com/"
    return f"{origin}/" if origin else ""


def is_tiktok_host(url: str) -> bool:
    """True only for TikTok's own site (never third parties or CDN assets)."""
    host = _host(url)
    return host == "tiktok.com" or host.endswith(".tiktok.com")


class BrowserProfile:
    """A single, self-consistent Chrome identity and its header factories."""

    def __init__(
        self,
        version: str = "136",
        locale: str = "en-US",
        impersonate: str | None = None,
        http2_enabled: bool = True,
        tls_version: str = "auto",
        device_id: str | None = None,
    ) -> None:
        self.locale = str(locale or "en-US").replace("_", "-")
        # Impersonation targets that curl_cffi cannot serve natively would make
        # session construction perform a network fetch (and fail closed when
        # offline), so the requested major is coerced to a native one before
        # anything else is derived from it. The UA, the client hints and the
        # impersonation target always agree because they are derived from this
        # one coerced version.
        requested_major = _version_parts(version)[0]
        coerced = (
            version
            if requested_major in _supported_impersonate_majors()
            else DEFAULT_VERSION
        )
        if str(version).strip() != str(coerced).strip():
            logger.warning(
                "Chrome %s is not natively impersonated by the installed "
                "curl_cffi; using Chrome %s instead (no network fetch at "
                "session build).",
                version,
                coerced,
            )
        self.version, self.build = _version_parts(coerced)
        # One platform story from TLS to UA: the native target's OS sets the
        # User-Agent token and the client-hint platform value for the profile.
        os_name = _CHROME_OS.get(str(self.version), "Windows")
        self.os_name = os_name
        self.platform_hint = _HINT_PLATFORM_VALUES.get(os_name, '"Windows"')
        # Derive the impersonation target from the same version as the UA and
        # the client hints unless the caller explicitly pins a target with the
        # very same major. A pinned target naming a different (or an
        # unbuildable) version is ignored: the UA it would carry no longer
        # matches the handshake, which is exactly the drift this class exists
        # to prevent.
        if self._target_major(str(impersonate or "")) == str(self.version):
            self.impersonate = str(impersonate)
        else:
            self.impersonate = f"chrome{self.version}"
        self.http2_enabled = bool(http2_enabled)
        self.tls_version = str(tls_version or "auto").lower()
        self.device_id = str(device_id) if device_id else _new_device_id()

    # ------------------------------------------------------------------
    # Identity
    # ------------------------------------------------------------------
    def user_agent(self) -> str:
        platform = _UA_OS_TOKENS.get(self.os_name, _UA_OS_TOKENS["Windows"])
        return (
            f"Mozilla/5.0 ({platform}) AppleWebKit/537.36 "
            f"(KHTML, like Gecko) Chrome/{self.build} Safari/537.36"
        )

    def impersonate_target(self) -> str:
        return self.impersonate

    @staticmethod
    def _target_major(impersonate: str) -> str:
        """The Chrome major a target name claims, "" if it does not claim one."""
        text = str(impersonate or "").strip().lower()
        if not text.startswith("chrome"):
            return ""
        major = text[6:].split("_")[0]
        return major if major.isdigit() else ""

    @classmethod
    def supported_versions(cls) -> tuple[str, ...]:
        """Chrome majors the UI may offer (sorted, newest last).

        Filtered by the installed curl_cffi version at call time, so an
        older installed build is never offered targets it cannot serve.
        """
        return tuple(sorted(_supported_impersonate_majors(), key=int))

    def _language(self) -> str:
        loc = self.locale or "en-US"
        base = loc.split("-")[0]
        return loc if base == loc else f"{loc},{base};q=0.9"

    def _brands(self) -> str:
        v = self.version
        # Chrome's current GREASE brand is spelled with a dot/slash; the old
        # "Not/A)Brand" spelling is deliberately never emitted.
        return f'"Chromium";v="{v}", "Google Chrome";v="{v}", "Not.A/Brand";v="99"'

    def _full_versions(self) -> str:
        b = self.build
        return (
            f'"Chromium";v="{b}", "Google Chrome";v="{b}", '
            '"Not.A/Brand";v="99.0.0.0"'
        )

    def _base(self, with_hints: bool) -> dict:
        headers = {
            "User-Agent": self.user_agent(),
            "Accept-Language": self._language(),
        }
        if with_hints:
            # Only low-entropy client hints are sent by default in Chrome;
            # high-entropy hints like Sec-Ch-Ua-Full-Version-List are only
            # sent when explicitly requested by the server via Accept-CH.
            headers.update(
                {
                    "Sec-Ch-Ua": self._brands(),
                    "Sec-Ch-Ua-Mobile": "?0",
                    "Sec-Ch-Ua-Platform": self.platform_hint,
                }
            )
        return headers

    # ------------------------------------------------------------------
    # Per-request overrides
    # ------------------------------------------------------------------
    def headers_for(self, kind: str, url: str | None = None, referer: str | None = None) -> dict:
        """Minimal overrides for curl_cffi's impersonation template.

        The browser's template (header names, casing and order) is left intact;
        only the fields that must change for this request kind are returned.
        No cookies or device ids are ever placed here: those belong to scoped
        session cookie jars and, for TikTok only, an explicit per-request hint.
        """
        if kind == KIND_API:
            # Neutral third-party call: no browser hints, cookies or device id.
            return {
                "User-Agent": self.user_agent(),
                "Accept": _JSON_ACCEPT,
                "Accept-Language": self._language(),
            }

        if kind == KIND_MEDIA:
            # CDN media: browser identity plus the fetch metadata a browser
            # attaches to a no-cors subresource fetch — Sec-Fetch-Dest: video,
            # Sec-Fetch-Mode: no-cors, a Sec-Fetch-Site value matching the host
            # relationship, and an origin-only Referer. There is no Origin:
            # Chrome never sends one on a no-cors GET, so none is emitted here.
            headers = {
                "User-Agent": self.user_agent(),
                "Accept": "*/*",
                "Accept-Language": self._language(),
                "Sec-Fetch-Dest": "video",
                "Sec-Fetch-Mode": "no-cors",
                "Sec-Fetch-Site": "same-site" if is_tiktok_host(url or "") else "cross-site",
            }
            ref = referer or "https://www.tiktok.com/"
            origin = _origin(ref)
            if origin:
                # Cross-origin no-cors fetches get the strict-origin referrer:
                # the site root, never a path.
                headers["Referer"] = origin + "/"
            return headers

        if kind == KIND_XHR:
            headers = self._base(with_hints=True)
            headers["Accept"] = _JSON_ACCEPT
            headers["Sec-Fetch-Mode"] = "cors"
            headers["Sec-Fetch-Dest"] = "empty"
            # A real XHR always has a referrer; derive one when not supplied.
            ref = referer or _default_referer(url)
            site = _site_relation(url, ref)
            if site in ("none", "cross-site"):
                ref = _default_referer(url)
                site = _site_relation(url, ref)
            headers["Sec-Fetch-Site"] = "same-origin" if site == "same-origin" else "same-site"
            if ref:
                headers["Referer"] = ref
            origin = _origin(ref)
            if origin:
                headers["Origin"] = origin
            # No Upgrade-Insecure-Requests / Sec-Fetch-User here: the caller's
            # session suppresses those navigation-only template fields.
            return headers

        # Web navigation: no Origin; navigation-only fields only make sense
        # together with a same-site referrer (never "none" plus a Referer).
        headers = self._base(with_hints=True)
        headers["Accept"] = _NAV_ACCEPT
        headers["Priority"] = "u=0, i"
        headers["Sec-Fetch-Mode"] = "navigate"
        headers["Sec-Fetch-Dest"] = "document"
        site = _site_relation(url, referer)
        headers["Sec-Fetch-Site"] = site
        if site in ("same-origin", "same-site") and referer:
            headers["Referer"] = referer
            headers["Upgrade-Insecure-Requests"] = "1"
            headers["Sec-Fetch-User"] = "?1"
        return headers

    # ------------------------------------------------------------------
    # Complete set for plain requests sessions
    # ------------------------------------------------------------------
    def full_headers(self, kind: str, url=None, referer=None) -> dict:
        """A complete, coherent header set for plain ``requests`` sessions."""
        headers = {
            key: value
            for key, value in self.headers_for(kind, url=url, referer=referer).items()
            if value is not None
        }
        # Identity is always present, even for neutral/third-party calls.
        headers.setdefault("User-Agent", self.user_agent())
        headers.setdefault("Accept-Language", self._language())

        if kind == KIND_NAV:
            headers.setdefault("Sec-Fetch-Site", "none")
            if headers["Sec-Fetch-Site"] == "none":
                headers.pop("Referer", None)
            headers.setdefault("Accept", _NAV_ACCEPT)
        elif kind == KIND_XHR:
            headers.pop("Upgrade-Insecure-Requests", None)
            headers.pop("Sec-Fetch-User", None)
            headers.setdefault("Accept", _JSON_ACCEPT)
        elif kind == KIND_MEDIA:
            headers.setdefault("Accept", "*/*")
        elif kind == KIND_API:
            headers.setdefault("Accept", _JSON_ACCEPT)

        # Third-party calls must never carry browser hints, device ids or fetch
        # metadata; media calls may, which is why the media pair above already
        # carries Sec-Fetch-*/Referer by design.
        if kind == KIND_API:
            for prefix in ("sec-fetch-", "sec-ch-ua", "origin", "x-device-id", "cookie"):
                for key in list(headers):
                    if key.lower().startswith(prefix):
                        headers.pop(key)
        return headers
