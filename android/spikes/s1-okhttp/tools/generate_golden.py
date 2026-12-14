"""Generate golden header fixtures from THIS repo's Python implementation.

Run with the system python from anywhere (read-only w.r.t. the repo):

    python android/spikes/s1-okhttp/tools/generate_golden.py

Imports src/http_utils/fingerprint.py (+ http_client.py for the X-Device-Id
wrapper cases) from the repo checkout four levels up, executes fixed-input
cases, and writes src/test/resources/golden-headers.json next to this spike.
No network, no cookies, no repo writes. curl_cffi version is recorded in the
fixture because BrowserProfile.supported_versions() is filtered by the
installed curl_cffi build (fingerprint.py:97-113); the Kotlin port pins the
native-major set {136,142,145,146,150,151,152} instead (see README).
"""
from __future__ import annotations

import json
import sys
from pathlib import Path

SPIKE_DIR = Path(__file__).resolve().parents[1]
REPO_ROOT = SPIKE_DIR.parents[2]  # s1-okhttp -> spikes -> android -> repo root... adjusted below
# parents: [0]=s1-okhttp/tools' parent chain: spike dir is parents[1] handled above;
# recompute robustly from this file: tools -> s1-okhttp -> spikes -> android -> repo
REPO_ROOT = Path(__file__).resolve().parents[4]
sys.path.insert(0, str(REPO_ROOT / "src"))

from http_utils.fingerprint import (  # noqa: E402
    KIND_API,
    KIND_MEDIA,
    KIND_NAV,
    KIND_XHR,
    BrowserProfile,
)
from http_utils.http_client import HttpClient  # noqa: E402

try:
    import curl_cffi

    CURL_CFFI_VERSION = getattr(curl_cffi, "__version__", None)
except Exception:
    CURL_CFFI_VERSION = None

DEVICE_ID = "1111111111111111111"  # fixed, synthetic; never a real device id

# (case_id, profile kwargs, kind, url, referer) -- headers_for cases
CASES = [
    # --- profile derivation traps (kind=API isolates UA/language) ---
    ("p136-default", {}, KIND_API, "https://example.com/x", None),
    ("p151-windows", {"version": "151"}, KIND_API, "https://example.com/x", None),
    ("p152-de", {"version": "152", "locale": "de-DE"}, KIND_API, "https://example.com/x", None),
    ("p150-fr-underscore", {"version": "150", "locale": "fr_FR"}, KIND_API, "https://example.com/x", None),
    ("p999-coerced", {"version": "999"}, KIND_API, "https://example.com/x", None),
    ("p135-not-native", {"version": "135"}, KIND_API, "https://example.com/x", None),
    ("p999-build-coerced", {"version": "999.1.2.3"}, KIND_API, "https://example.com/x", None),
    ("p-chrome142-spelling", {"version": "chrome142"}, KIND_API, "https://example.com/x", None),
    ("p-chrome-slash-145", {"version": "chrome/145.0.7632.117"}, KIND_API, "https://example.com/x", None),
    ("p146-known-build", {"version": "146"}, KIND_API, "https://example.com/x", None),
    ("p136-locale-en", {"version": "136", "locale": "en"}, KIND_API, "https://example.com/x", None),
    ("p142-impersonate-pin-match", {"version": "142", "impersonate": "chrome142"}, KIND_API, "https://example.com/x", None),
    ("p136-impersonate-pin-mismatch", {"version": "136", "impersonate": "chrome151"}, KIND_API, "https://example.com/x", None),
    ("p136-impersonate-pin-underscore", {"version": "136", "impersonate": "chrome136_foo"}, KIND_API, "https://example.com/x", None),
    # --- NAV ---
    ("nav-no-referer", {"version": "136"}, KIND_NAV, "https://www.tiktok.com/@someone", None),
    ("nav-same-origin", {"version": "136"}, KIND_NAV, "https://www.tiktok.com/@someone/live", "https://www.tiktok.com/"),
    ("nav-same-site-webcast", {"version": "151"}, KIND_NAV, "https://webcast.tiktok.com/webcast/room/info/", "https://www.tiktok.com/@someone/live"),
    ("nav-cross-site", {"version": "136"}, KIND_NAV, "https://example.com/page", "https://other.org/x"),
    ("nav-two-label-same-site", {"version": "136"}, KIND_NAV, "https://api.example.co.uk/x", "https://www.example.co.uk/"),
    ("nav-tiktok-no-scheme-referer", {"version": "136"}, KIND_NAV, "https://www.tiktok.com/@x", "www.tiktok.com/@x/live"),
    # --- XHR (the room/info + check_alive shape) ---
    ("xhr-webcast-default-referer", {"version": "136"}, KIND_XHR, "https://webcast.tiktok.com/webcast/room/info/?aid=1988&room_id=123", None),
    ("xhr-same-origin", {"version": "151"}, KIND_XHR, "https://www.tiktok.com/api/other", "https://www.tiktok.com/@someone/live"),
    ("xhr-cross-site-referer-reset", {"version": "136"}, KIND_XHR, "https://example.com/api", "https://evil.example/phish"),
    ("xhr-explicit-port-8443", {"version": "136"}, KIND_XHR, "https://www.tiktok.com/api", "https://www.tiktok.com:8443/@someone"),
    ("xhr-default-port-443", {"version": "136"}, KIND_XHR, "https://www.tiktok.com/api", "https://www.tiktok.com:443/@someone"),
    ("xhr-http-port-8080", {"version": "136"}, KIND_XHR, "https://www.tiktok.com/api", "http://www.tiktok.com:8080/@someone"),
    ("xhr-malformed-port-referer", {"version": "136"}, KIND_XHR, "https://www.tiktok.com/api", "https://www.tiktok.com:bad/@someone"),
    ("xhr-empty-url", {"version": "136"}, KIND_XHR, "", "https://www.tiktok.com/@x"),
    ("xhr-null-url-default-webcast", {"version": "136"}, KIND_XHR, None, None),
    # --- MEDIA ---
    ("media-cdn-default-referer", {"version": "136"}, KIND_MEDIA, "https://v16-webapp-prime.tiktokcdn.com/video/tos/1.mp4", None),
    ("media-tiktok-origin-only-referer", {"version": "152"}, KIND_MEDIA, "https://www.tiktok.com/video.mp4", "https://www.tiktok.com/@someone?x=1"),
    ("media-malformed-port-referer", {"version": "136"}, KIND_MEDIA, "https://cdn.example.net/v.mp4", "https://www.tiktok.com:bad/@someone"),
    ("media-explicit-port-referer", {"version": "136"}, KIND_MEDIA, "https://cdn.example.net/v.mp4", "https://www.tiktok.com:8443/@someone"),
    # --- API / unknown kind (falls through to NAV branch in Python) ---
    ("api-tiktok-url", {"version": "136"}, KIND_API, "https://webcast.tiktok.com/webcast/room/info/", "https://www.tiktok.com/"),
    ("unknown-kind-nav-branch", {"version": "136"}, "weird_kind", "https://www.tiktok.com/@x", None),
]

# full_headers cases: (case_id, profile kwargs, kind, url, referer)
FULL_CASES = [
    ("full-nav-no-referer", {"version": "136"}, KIND_NAV, "https://www.tiktok.com/@x", None),
    ("full-nav-same-origin", {"version": "151"}, KIND_NAV, "https://www.tiktok.com/@x/live", "https://www.tiktok.com/"),
    ("full-xhr-webcast", {"version": "136"}, KIND_XHR, "https://webcast.tiktok.com/webcast/room/info/?aid=1988&room_id=123", None),
    ("full-media-cdn", {"version": "136"}, KIND_MEDIA, "https://v16-webapp-prime.tiktokcdn.com/video/tos/1.mp4", None),
    ("full-api", {"version": "136"}, KIND_API, "https://signer.example.net/sign", None),
]

# HttpClient.headers_for cases (X-Device-Id wrapper, http_client.py:438-446)
CLIENT_CASES = [
    ("client-xhr-tiktok", {"version": "136"}, KIND_XHR, "https://webcast.tiktok.com/webcast/room/info/?aid=1988&room_id=1", None),
    ("client-nav-tiktok", {"version": "136"}, KIND_NAV, "https://www.tiktok.com/@x", "https://www.tiktok.com/"),
    ("client-media-tiktok-no-device", {"version": "136"}, KIND_MEDIA, "https://www.tiktok.com/v.mp4", None),
    ("client-xhr-non-tiktok-no-device", {"version": "136"}, KIND_XHR, "https://example.com/api", None),
    ("client-api-tiktok-no-device", {"version": "136"}, KIND_API, "https://webcast.tiktok.com/x", None),
]


def profile_kwargs(kwargs):
    out = dict(kwargs)
    out.setdefault("device_id", DEVICE_ID)
    return out


def main() -> int:
    fixtures = {
        "meta": {
            "source": "src/http_utils/fingerprint.py + src/http_utils/http_client.py (repo code, executed)",
            "curl_cffi_version": CURL_CFFI_VERSION,
            "supported_versions": list(BrowserProfile.supported_versions()),
            "device_id_fixed": DEVICE_ID,
            "note": "Generated by tools/generate_golden.py; do not hand-edit.",
        },
        "cases": [],
    }

    for case_id, kwargs, kind, url, referer in CASES:
        profile = BrowserProfile(**profile_kwargs(kwargs))
        fixtures["cases"].append(
            {
                "id": case_id,
                "mode": "headers_for",
                "profile": {k: v for k, v in profile_kwargs(kwargs).items()},
                "kind": kind,
                "url": url,
                "referer": referer,
                "expected_profile": {
                    "version": profile.version,
                    "build": profile.build,
                    "os_name": profile.os_name,
                    "platform_hint": profile.platform_hint,
                    "impersonate": profile.impersonate_target(),
                    "locale": profile.locale,
                    "user_agent": profile.user_agent(),
                },
                "expected_headers": profile.headers_for(kind, url=url, referer=referer),
            }
        )

    for case_id, kwargs, kind, url, referer in FULL_CASES:
        profile = BrowserProfile(**profile_kwargs(kwargs))
        fixtures["cases"].append(
            {
                "id": case_id,
                "mode": "full_headers",
                "profile": {k: v for k, v in profile_kwargs(kwargs).items()},
                "kind": kind,
                "url": url,
                "referer": referer,
                "expected_profile": {
                    "version": profile.version,
                    "build": profile.build,
                    "os_name": profile.os_name,
                    "platform_hint": profile.platform_hint,
                    "impersonate": profile.impersonate_target(),
                    "locale": profile.locale,
                    "user_agent": profile.user_agent(),
                },
                "expected_headers": profile.full_headers(kind, url=url, referer=referer),
            }
        )

    for case_id, kwargs, kind, url, referer in CLIENT_CASES:
        profile = BrowserProfile(**profile_kwargs(kwargs))
        client = HttpClient(profile=profile, cookies=None)
        try:
            headers = client.headers_for(kind, url=url, referer=referer)
        finally:
            client.close()
        fixtures["cases"].append(
            {
                "id": case_id,
                "mode": "client_headers_for",
                "profile": {k: v for k, v in profile_kwargs(kwargs).items()},
                "kind": kind,
                "url": url,
                "referer": referer,
                "expected_profile": {
                    "version": profile.version,
                    "build": profile.build,
                    "os_name": profile.os_name,
                    "platform_hint": profile.platform_hint,
                    "impersonate": profile.impersonate_target(),
                    "locale": profile.locale,
                    "user_agent": profile.user_agent(),
                },
                "expected_headers": headers,
            }
        )

    out = SPIKE_DIR / "src" / "test" / "resources" / "golden-headers.json"
    out.write_text(json.dumps(fixtures, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(f"wrote {out} ({len(fixtures['cases'])} cases, curl_cffi={CURL_CFFI_VERSION})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
