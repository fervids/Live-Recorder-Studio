"""Contract tests for the human-like, polite HTTP client.

Everything here is offline and deterministic: clocks, sleeps, RNGs and HTTP
sessions are injected/faked. Modules being added in parallel are imported
defensively so a partially integrated tree skips (with an explicit reason)
instead of breaking collection of the whole suite.

Standard library ``unittest`` only: no third-party test dependency and no new
requirements. Parametrized cases are loops with ``subTest``; fixtures are
``setUp``/helpers; monkeypatching uses ``unittest.mock.patch`` with
``addCleanup``; approx comparisons use explicit tolerances.
"""
from __future__ import annotations

import email.utils
import inspect
import random
import re
import statistics
import unittest
from datetime import datetime, timezone
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from tests._path import *  # noqa: F401,F403  (adds src/ to sys.path)
import gui  # noqa: F401  (pin the package so root gui.py cannot shadow it)
from http_utils import http_client as hc
from utils import request_metrics

try:  # being implemented in parallel
    from http_utils import fingerprint as fp
except Exception:  # pragma: no cover - only while integration is pending
    fp = None
try:  # already landed, but keep the import defensive for a partial tree
    from http_utils import pacing as pc
except Exception:  # pragma: no cover
    pc = None


TIKTOK_URL = "https://www.tiktok.com/@creator/live"
TIKTOK_REFERER = "https://www.tiktok.com/"
DEVICE_ID = "12345678901234567890"
FAKE_COOKIES = {
    "sessionid": "SECRET_SESSION",
    "sessionid_ss": "SECRET_SESSION_SS",
    "msToken": "SECRET_MS_TOKEN",
}

_BRAND_RE = re.compile(r'["\']?([A-Za-z0-9_ .\-/]+?)["\']?\s*;\s*v=["\']?(\d+)')
_GREASE_BRANDS = {"notabrand"}


class ContractTestCase(unittest.TestCase):
    """Base class replacing the autouse request-metrics reset fixture."""

    def setUp(self):
        super().setUp()
        request_metrics.reset()
        self.addCleanup(request_metrics.reset)


def _require(test, module, name):
    """Replacement for the optional-module fixture: skip instead of error."""
    if module is None:
        test.skipTest(f"{name} is not implemented yet (pending integration)")
    return module


def _fake_client(test):
    """HttpClient with no curl session, no proxy check and fake cookies.

    Replaces the ``fake_client`` fixture; ``monkeypatch`` is emulated with
    patchers registered on the test case via ``addCleanup``.
    """
    patchers = (
        patch.object(hc, "is_termux", lambda: True, create=True),
        patch.object(hc.requests, "Session", FakeSession),
        patch.object(
            hc.requests,
            "get",
            lambda *a, **k: (_ for _ in ()).throw(
                AssertionError("proxy check hit the network")
            ),
        ),
    )
    for patcher in patchers:
        patcher.start()
        test.addCleanup(patcher.stop)
    return hc.HttpClient(cookies=FAKE_COOKIES, device_id=DEVICE_ID)


def _lower(headers):
    return {str(k).lower(): str(v) for k, v in dict(headers).items()}


def _blob(headers):
    """Lower-cased flat view, handy for 'must not leak X' assertions."""
    return " ".join(f"{k}={v}" for k, v in _lower(headers).items()).lower()


def _brand_versions(headers):
    """Brand versions in Sec-Ch-Ua*, ignoring the rotating GREASE brand."""
    versions = []
    for key, value in _lower(headers).items():
        if not key.startswith("sec-ch-ua"):
            continue
        for brand, version in _BRAND_RE.findall(value):
            normalised = re.sub(r"[^a-z0-9]", "", brand.lower())
            if normalised not in _GREASE_BRANDS:
                versions.append(version)
    return versions


class FakeClock:
    """Callable monotonic clock that also exposes .time()/.now()."""

    def __init__(self, start: float = 1_000.0):
        self.t = start

    def __call__(self) -> float:
        return self.t

    def time(self) -> float:
        return self.t

    def now(self) -> float:
        return self.t

    def advance(self, seconds: float) -> None:
        self.t += seconds


class SleepRecorder:
    def __init__(self):
        self.calls = []

    def __call__(self, seconds):
        self.calls.append(seconds)


class FakeCookieJar:
    def __init__(self):
        self.values = {}

    def update(self, other):
        self.values.update(dict(other))

    def get(self, key, default=None):
        return self.values.get(key, default)


class FakeSession:
    """Minimal requests-like session: records state, refuses real I/O."""

    def __init__(self):
        self.headers = {}
        self.cookies = FakeCookieJar()
        self.proxies = {}

    def get(self, *args, **kwargs):
        raise AssertionError("no network allowed in this test suite")

    def post(self, *args, **kwargs):
        raise AssertionError("no network allowed in this test suite")


# ---------------------------------------------------------------------------
# 1. Fingerprint invariants
# ---------------------------------------------------------------------------


class FingerprintTests(ContractTestCase):
    def setUp(self):
        super().setUp()
        self.fingerprint = _require(self, fp, "http_utils.fingerprint")

    def test_kind_constants_match_contract(self):
        self.assertEqual(self.fingerprint.KIND_NAV, "web_navigation")
        self.assertEqual(self.fingerprint.KIND_XHR, "web_xhr")
        self.assertEqual(self.fingerprint.KIND_MEDIA, "web_media")
        self.assertEqual(self.fingerprint.KIND_API, "third_party_api")

    def test_ua_major_matches_client_hints_and_impersonate_target(self):
        profile = self.fingerprint.BrowserProfile()
        match = re.search(r"Chrome/(\d+)\.", profile.user_agent())
        self.assertTrue(match, profile.user_agent())
        major = match.group(1)

        self.assertEqual(major, "136")
        self.assertEqual(profile.impersonate_target(), f"chrome{major}")

        for kind in (self.fingerprint.KIND_NAV, self.fingerprint.KIND_XHR):
            with self.subTest(kind=kind):
                headers = profile.full_headers(kind, url=TIKTOK_URL)
                versions = _brand_versions(headers)
                self.assertTrue(versions, f"no Sec-Ch-Ua versions for {kind}")
                self.assertEqual(set(versions), {major}, (kind, versions))

    def test_unsupported_chrome_majors_coerce_to_a_native_target(self):
        for requested, expected in (
            ("chrome136", "136"),
            ("chrome152", "152"),
            ("chrome126", "136"),  # known build, but not natively impersonated
            ("chrome133", "136"),
            ("chrome118", "136"),
            ("129", "136"),
            ("chrome135", "136"),
        ):
            with self.subTest(requested=requested):
                version = str(requested)[6:] if str(requested).startswith("chrome") else str(requested)
                profile = self.fingerprint.BrowserProfile(version=version)
                self.assertEqual(profile.version, expected)
                match = re.search(r"Chrome/(\d+)\.", profile.user_agent())
                self.assertEqual(match.group(1), expected)
                self.assertEqual(profile.impersonate_target(), f"chrome{expected}")

    def test_pinned_impersonate_with_a_different_major_is_ignored(self):
        profile = self.fingerprint.BrowserProfile(version="136", impersonate="chrome118")
        self.assertEqual(profile.version, "136")
        self.assertEqual(profile.impersonate_target(), "chrome136")
        headers = profile.full_headers(self.fingerprint.KIND_XHR, url=TIKTOK_URL)
        match = re.search(r"Chrome/(\d+)\.", profile.user_agent())
        self.assertEqual(match.group(1), "136")
        versions = _brand_versions(headers)
        self.assertEqual(set(versions), {"136"}, versions)

    def test_ua_matches_its_target_os_and_client_hints(self):
        for major in self.fingerprint.BrowserProfile.supported_versions():
            with self.subTest(major=major):
                profile = self.fingerprint.BrowserProfile(version=major)
                ua = profile.user_agent()
                if profile.os_name == "macOS":
                    self.assertIn("Macintosh; Intel Mac OS X", ua, ua)
                    self.assertEqual(profile.platform_hint, '"macOS"')
                else:
                    self.assertIn("Windows NT 10.0; Win64; x64", ua, ua)
                    self.assertEqual(profile.platform_hint, '"Windows"')
                # The profile's UA and its hair-identity query fields agree.
                full = profile.full_headers(
                    self.fingerprint.KIND_NAV, url=TIKTOK_URL
                )
                self.assertEqual(
                    full["Sec-Ch-Ua-Platform"], profile.platform_hint
                )

    def test_locale_and_no_obsolete_grease_brand(self):
        profile = self.fingerprint.BrowserProfile()
        self.assertEqual(
            profile.full_headers(self.fingerprint.KIND_NAV)["Accept-Language"],
            "en-US,en;q=0.9",
        )
        self.assertEqual(
            profile.full_headers(self.fingerprint.KIND_XHR)["Accept-Language"],
            "en-US,en;q=0.9",
        )
        for kind in (
            self.fingerprint.KIND_NAV,
            self.fingerprint.KIND_XHR,
            self.fingerprint.KIND_MEDIA,
            self.fingerprint.KIND_API,
        ):
            for headers in (
                profile.headers_for(kind, url=TIKTOK_URL),
                profile.full_headers(kind, url=TIKTOK_URL),
            ):
                with self.subTest(kind=kind):
                    self.assertNotIn("not/a)brand", _blob(headers))

    def test_none_fetch_site_never_travels_with_a_referer(self):
        profile = self.fingerprint.BrowserProfile()
        for kind_attr in ("KIND_NAV", "KIND_XHR", "KIND_MEDIA", "KIND_API"):
            with self.subTest(kind_attr=kind_attr):
                kind = getattr(self.fingerprint, kind_attr)
                for headers in (
                    profile.headers_for(kind, url=TIKTOK_URL, referer=TIKTOK_REFERER),
                    profile.full_headers(kind, url=TIKTOK_URL, referer=TIKTOK_REFERER),
                ):
                    low = _lower(headers)
                    self.assertFalse(
                        low.get("sec-fetch-site") == "none" and "referer" in low, low
                    )

    def test_xhr_headers_request_cors_without_navigation_fields(self):
        profile = self.fingerprint.BrowserProfile()
        nav = profile.full_headers(self.fingerprint.KIND_NAV, url=TIKTOK_URL)
        effective = {
            **nav,
            **profile.headers_for(self.fingerprint.KIND_XHR, url=TIKTOK_URL),
        }
        for headers in (
            profile.full_headers(self.fingerprint.KIND_XHR, url=TIKTOK_URL),
            effective,
        ):
            low = _lower(headers)
            self.assertEqual(low.get("sec-fetch-mode"), "cors", low)
            self.assertEqual(low.get("sec-fetch-dest"), "empty", low)
            self.assertNotIn("upgrade-insecure-requests", low, low)
            self.assertNotIn("sec-fetch-user", low, low)

    def test_third_party_headers_still_have_no_browser_metadata(self):
        profile = self.fingerprint.BrowserProfile(device_id=DEVICE_ID)
        kind = self.fingerprint.KIND_API
        for headers in (
            profile.headers_for(kind, url="https://cdn.example/flv"),
            profile.full_headers(kind, url="https://cdn.example/flv"),
        ):
            low = _lower(headers)
            self.assertFalse(
                any(k.startswith("sec-fetch-") for k in low), low
            )
            self.assertFalse(any(k.startswith("sec-ch-ua") for k in low), low)
            self.assertFalse("origin" in low, low)
            self.assertNotIn("x-device-id", low)

    def test_media_headers_look_like_a_browser_subresource_fetch(self):
        profile = self.fingerprint.BrowserProfile(device_id=DEVICE_ID)
        for url in (
            "https://v16-default.tiktokcdn.com/video.flv",
            "https://www.tiktok.com/webcast/room/info/",
        ):
            with self.subTest(url=url):
                headers = profile.full_headers(
                    self.fingerprint.KIND_MEDIA, url=url
                )
                low = _lower(headers)
                # Real Chrome fetch metadata for a video subresource…
                self.assertEqual(low.get("sec-fetch-dest"), "video", low)
                self.assertEqual(low.get("sec-fetch-mode"), "no-cors", low)
                # …but still no client hints, no device id and an origin-only
                # referer (no Origin ever on a no-cors GET). The identity UA
                # must never come from the bare requests stack.
                self.assertNotIn("sec-ch-ua", low, low)
                self.assertNotIn("x-device-id", low, low)
                self.assertNotIn("origin", low, low)
                ref = low.get("referer", "")
                self.assertTrue(
                    ref.startswith(("https://", "http://")) and "/" == ref[-1], ref
                )
                self.assertEqual(ref.split("/")[2], "www.tiktok.com", ref)
                self.assertEqual(low["user-agent"], profile.user_agent(), low)

    def test_full_headers_are_a_coherent_complete_set(self):
        profile = self.fingerprint.BrowserProfile()
        nav = profile.full_headers(
            self.fingerprint.KIND_NAV, url=TIKTOK_URL, referer=TIKTOK_REFERER
        )
        low = _lower(nav)
        for key in (
            "user-agent",
            "accept",
            "accept-language",
            "sec-fetch-site",
            "sec-fetch-mode",
            "sec-fetch-dest",
            "upgrade-insecure-requests",
        ):
            self.assertIn(key, low, (key, low))
        self.assertEqual(low["user-agent"], profile.user_agent())
        self.assertEqual(low["accept-language"], "en-US,en;q=0.9")
        self.assertEqual(low["sec-fetch-mode"], "navigate")
        self.assertEqual(low["sec-fetch-dest"], "document")
        self.assertNotEqual(low["sec-fetch-site"], "none")
        self.assertEqual(low["referer"], TIKTOK_REFERER)

        for kind in (
            self.fingerprint.KIND_NAV,
            self.fingerprint.KIND_XHR,
            self.fingerprint.KIND_MEDIA,
            self.fingerprint.KIND_API,
        ):
            low = _lower(profile.full_headers(kind))
            self.assertEqual(low.get("user-agent"), profile.user_agent())
            self.assertTrue("accept" in low and "accept-language" in low)
            self.assertNotIn("not/a)brand", _blob(low))

    def test_is_tiktok_host(self):
        cases = (
            ("https://www.tiktok.com/@creator/live", True),
            ("https://tiktok.com/", True),
            ("https://tikrec.com/api/room", False),
            ("https://tiktok.eulerstream.com/api/room", False),
            ("https://v16-default.tiktokcdn.com/video.flv", False),
        )
        for url, expected in cases:
            with self.subTest(url=url, expected=expected):
                self.assertIs(bool(self.fingerprint.is_tiktok_host(url)), expected)


# ---------------------------------------------------------------------------
# 2. Cookie / client-hint containment on third-party hosts
# ---------------------------------------------------------------------------


class ClientHeaderTests(ContractTestCase):
    def setUp(self):
        super().setUp()
        self.fingerprint = _require(self, fp, "http_utils.fingerprint")
        self.fake_client = _fake_client(self)

    def test_third_party_headers_never_leak_cookies_hints_or_device(self):
        cases = (
            ("KIND_API", "https://tikrec.com/api/room?id=1"),
            ("KIND_API", "https://tiktok.eulerstream.com/api/room?id=1"),
            ("KIND_MEDIA", "https://v16-default.tiktokcdn.com/video.flv"),
        )
        for kind_attr, url in cases:
            with self.subTest(kind_attr=kind_attr, url=url):
                headers = self.fake_client.headers_for(
                    getattr(self.fingerprint, kind_attr), url
                )
                blob = _blob(headers)
                for secret in FAKE_COOKIES.values():
                    self.assertNotIn(secret.lower(), blob, (url, blob))
                self.assertNotIn("sec-ch-ua", blob, (url, blob))
                self.assertNotIn("x-device-id", blob, (url, blob))
                self.assertNotIn(DEVICE_ID.lower(), blob, (url, blob))

    def test_tiktok_headers_keep_cookies_hints_and_device(self):
        overrides = self.fake_client.headers_for(
            self.fingerprint.KIND_NAV, TIKTOK_URL
        )
        effective = {**dict(self.fake_client.headers), **dict(overrides)}
        blob = _blob(effective)
        self.assertIn("sec-ch-ua", blob, blob)
        self.assertIn("x-device-id", blob, blob)
        self.assertIn(DEVICE_ID.lower(), blob, blob)
        # Cookies may be materialised in the Cookie header or in the session jar.
        session_cookies = str(
            getattr(self.fake_client.req.cookies, "values", {})
        ).lower()
        self.assertTrue(
            "secret_session" in blob or "secret_session" in session_cookies, blob
        )

    def test_client_exposes_profile_and_injected_pacer(self):
        self.assertIsNotNone(self.fake_client.profile)
        self.assertTrue(hasattr(self.fake_client, "pacer"))
        self.assertTrue(callable(self.fake_client.headers_for))
        self.assertTrue(callable(self.fake_client.pause))
        self.assertIsNotNone(self.fake_client.req)
        self.assertIsNotNone(self.fake_client.req_stream)
        self.assertIsNotNone(self.fake_client.req_third_party)

        class SpyPacer:
            def next_gap(self, context="api"):
                return 0.25

        spy = SpyPacer()
        # Replaces monkeypatch.setattr(hc, "is_termux", ..., raising=False).
        patcher = patch.object(hc, "is_termux", lambda: True, create=True)
        patcher.start()
        self.addCleanup(patcher.stop)
        client = hc.HttpClient(
            cookies=FAKE_COOKIES, device_id=DEVICE_ID, pacing=spy
        )
        self.assertIs(client.pacer, spy)
        self.assertEqual(client.pause("api"), 0.25)


# ---------------------------------------------------------------------------
# 3. Retry-After parsing
# ---------------------------------------------------------------------------


def _retry_after(pacing, value, now):
    """Call retry_after_seconds with a fixed reference time.

    The contract only requires ``value``; implementations may expose the
    reference as a ``now=`` keyword (as the current one does) or read a
    module-level clock. Support both so the test targets the behaviour.
    """
    fn = pacing.retry_after_seconds
    try:
        params = inspect.signature(fn).parameters
    except (TypeError, ValueError):
        params = {}
    if "now" in params or any(
        p.kind is inspect.Parameter.VAR_KEYWORD for p in params.values()
    ):
        return fn(value, now=now)
    with patch.object(pacing.time, "time", lambda: now):
        return fn(value)


class RetryAfterTests(ContractTestCase):
    def setUp(self):
        super().setUp()
        self.pacing = _require(self, pc, "http_utils.pacing")

    def test_retry_after_seconds_parses_numbers_strings_and_http_dates(self):
        now = datetime(2026, 1, 2, 3, 4, 5, tzinfo=timezone.utc).timestamp()
        for value, expected in ((7, 7.0), ("7", 7.0), (7.5, 7.5), ("7.5", 7.5)):
            with self.subTest(value=value, expected=expected):
                self.assertAlmostEqual(
                    _retry_after(self.pacing, value, now), expected, delta=1e-6
                )

        later = datetime.fromtimestamp(now + 65, tz=timezone.utc)
        http_date = email.utils.format_datetime(later, usegmt=True)
        self.assertAlmostEqual(
            _retry_after(self.pacing, http_date, now), 65.0, delta=1e-6
        )

    def test_retry_after_seconds_rejects_garbage(self):
        now = datetime(2026, 1, 2, 3, 4, 5, tzinfo=timezone.utc).timestamp()
        for value in (None, "", "   ", "garbage", "not-a-date", "Sun, 99 Jan 2026 03:04:05 GMT"):
            with self.subTest(value=value):
                self.assertIsNone(_retry_after(self.pacing, value, now))


# ---------------------------------------------------------------------------
# 4. RequestPacer (injected clock / sleep / rng)
# ---------------------------------------------------------------------------


def _pacer(pacing, policy=None, seed=123, clock=None, sleep=None):
    return pacing.RequestPacer(
        policy if policy is not None else pacing.PacingPolicy(),
        clock=clock if clock is not None else FakeClock(),
        sleep=sleep if sleep is not None else SleepRecorder(),
        rng=random.Random(seed),
    )


class RequestPacerTests(ContractTestCase):
    def setUp(self):
        super().setUp()
        self.pacing = _require(self, pc, "http_utils.pacing")

    def test_next_gap_is_lognormal_with_occasional_long_pause(self):
        clock, sleep = FakeClock(), SleepRecorder()
        pacer = _pacer(self.pacing, clock=clock, sleep=sleep)
        pacer.reserve("api")  # first call has no predecessor to space from
        pacer.commit("api")
        gaps = []
        for _ in range(120):
            clock.advance(3.0)  # cold: beyond the burst window
            gaps.append(pacer.reserve("api"))
            pacer.commit("api")

        self.assertEqual(sleep.calls, [], "reserve must be a pure calculation")
        self.assertTrue(all(0.35 <= g <= 8.01 for g in gaps), (min(gaps), max(gaps)))
        self.assertTrue(max(gaps) - min(gaps) > 0.5, "jitter is not being applied")
        mean = statistics.mean(gaps)
        self.assertTrue(0.6 <= mean <= 1.6, mean)
        self.assertTrue(any(g > 1.2 for g in gaps), "lognormal long tail missing")

    def test_burst_gap_is_shorter_than_cold_gap(self):
        clock, sleep = FakeClock(), SleepRecorder()
        pacer = _pacer(self.pacing, clock=clock, sleep=sleep)
        self.assertEqual(pacer.reserve("api"), 0.0)
        pacer.commit("api")
        clock.advance(0.05)  # follow-up inside the burst window
        burst = pacer.reserve("api")
        self.assertTrue(0 < burst <= 0.65, burst)
        pacer.commit("api")
        clock.advance(10.0)  # cold again after a lull
        cold = pacer.reserve("api")
        self.assertGreaterEqual(cold, 0.35)

    def test_disabled_pacing_yields_zero_gaps(self):
        sleep = SleepRecorder()
        pacer = _pacer(self.pacing, self.pacing.PacingPolicy(enabled=False), sleep=sleep)
        self.assertEqual(pacer.next_gap("api"), 0.0)
        self.assertEqual(pacer.next_gap("api"), 0.0)
        pacer.wait_turn("api", sleep=sleep)
        self.assertEqual(sleep.calls, [])

    def test_wait_turn_sleeps_exactly_the_computed_gap(self):
        sleep = SleepRecorder()
        pacer = _pacer(self.pacing, sleep=sleep)
        with patch.object(pacer, "next_gap", return_value=0.75) as gap:
            pacer.wait_turn("api")
        gap.assert_called_once_with("api")
        self.assertEqual(len(sleep.calls), 1, sleep.calls)
        self.assertAlmostEqual(sleep.calls[0], 0.75)

    def test_next_delay_is_bounded_and_centered_on_base(self):
        pacer = _pacer(self.pacing, seed=7)
        values = [pacer.next_delay(10.0, "api") for _ in range(600)]
        self.assertTrue(all(3.0 <= v <= 25.0 for v in values), (min(values), max(values)))
        mean = statistics.mean(values)
        self.assertLess(abs(mean - 10.0), 3.0, (mean, min(values), max(values)))

    def test_adaptive_factor_rises_after_429_and_decays_after_clean_calls(self):
        pacer = _pacer(self.pacing)
        before = pacer.adaptive_factor()
        pacer.record_outcome("api", 429, 500)
        throttled = pacer.adaptive_factor()
        self.assertGreater(throttled, before, (before, throttled))

        for _ in range(40):
            pacer.record_outcome("api", 200, 100)
        self.assertLess(pacer.adaptive_factor(), throttled)

    def test_retry_delay_honors_retry_after_and_clamps_to_cap(self):
        clock = FakeClock()
        policy = self.pacing.PacingPolicy(
            retry_after_cap_s=1800.0, respect_retry_after=True
        )
        pacer = _pacer(self.pacing, policy, clock=clock)

        delay = pacer.retry_delay(429, {"Retry-After": "5"}, attempt=1)
        self.assertAlmostEqual(delay, 5.0, delta=0.5)
        self.assertAlmostEqual(pacer.cooldown_remaining(), 5.0, delta=0.5)

        delay = pacer.retry_delay(503, {"retry-after": "99999"}, attempt=1)
        self.assertAlmostEqual(delay, 1800.0)
        self.assertLessEqual(delay, 1800.0)
        self.assertLessEqual(pacer.cooldown_remaining(), 1800.0)

    def test_phase_offset_is_bounded_and_stable_across_instances(self):
        first = _pacer(self.pacing, seed=1)
        second = _pacer(self.pacing, seed=999)
        for key in ("creator", "room-42", ""):
            with self.subTest(key=key):
                value = first.phase_offset(key)
                self.assertTrue(0.0 <= value < 1.0, value)
                self.assertEqual(second.phase_offset(key), value)


# ---------------------------------------------------------------------------
# 5. Metrics back-compatibility
# ---------------------------------------------------------------------------


class MetricsBackCompatTests(ContractTestCase):
    def test_metrics_legacy_api_still_works_and_outcome_keys_are_added(self):
        request_metrics.reset()
        request_metrics.bump("room_info", 3)
        self.assertEqual(request_metrics.snapshot()["room_info"], 3)

        request_metrics.reset()
        self.assertNotIn("room_info", request_metrics.snapshot())

        record_outcome = getattr(request_metrics, "record_outcome", None)
        if record_outcome is None:
            self.skipTest("utils.request_metrics.record_outcome is pending integration")

        record_outcome("api", 200, 100)
        record_outcome("api", 429, 250, retry_after=1)
        snap = request_metrics.snapshot()
        expected_types = {
            "rate_limit_hits": int,
            "p95_latency_ms": int,
            "adaptive_factor": float,
            "outcome_count": int,
        }
        for key, kind in expected_types.items():
            with self.subTest(key=key):
                self.assertIn(key, snap, (key, snap))
                self.assertIsInstance(snap[key], kind, (key, type(snap[key])))
        self.assertGreaterEqual(snap["outcome_count"], 2)
        self.assertGreaterEqual(snap["rate_limit_hits"], 1)
        self.assertGreaterEqual(snap["p95_latency_ms"], 0)
        self.assertLessEqual(snap["p95_latency_ms"], 1000)
        self.assertGreater(snap["adaptive_factor"], 0)


# ---------------------------------------------------------------------------
# 6. Non-API paths must not add pacing delay
# ---------------------------------------------------------------------------


class NonApiPathTests(ContractTestCase):
    def test_media_and_webhook_paths_never_call_pause(self):
        from core.tiktok_api import TikTokAPI
        from utils.notifier import send_webhook

        media_source = inspect.getsource(TikTokAPI.download_live_stream)
        webhook_source = inspect.getsource(send_webhook)
        for source in (media_source, webhook_source):
            self.assertNotIn(".pause(", source, source)
            self.assertNotIn("wait_turn(", source, source)
            self.assertNotIn("pacer", source, source)

        class StubStream:
            def raise_for_status(self):
                pass

            def iter_content(self, chunk_size):
                return iter([b"chunk"])

            def close(self):
                pass

        stub = SimpleNamespace(
            _http_client_stream=SimpleNamespace(
                get=lambda *a, **k: StubStream()
            ),
            _headers_for=lambda kind, **kw: {
                "User-Agent": "Mozilla/5.0",
                "Sec-Fetch-Dest": "video",
            },
        )
        with patch.object(
            hc.HttpClient,
            "pause",
            side_effect=AssertionError("media request was paced"),
            create=True,
        ) as pause:
            chunks = list(TikTokAPI.download_live_stream(stub, "https://cdn.example/flv"))
        self.assertEqual(chunks, [b"chunk"])
        pause.assert_not_called()

    def test_static_sources_do_not_pace_media_or_webhook_sends(self):
        src_root = Path(__file__).resolve().parents[1] / "src"
        notifier_source = (src_root / "utils" / "notifier.py").read_text(encoding="utf-8")
        self.assertNotIn(".pause(", notifier_source)
        self.assertNotIn("wait_turn(", notifier_source)


class PacerMetricsAgreementTests(ContractTestCase):
    """H3: the displayed factor must be the pacer's factor, not a copy."""

    def test_displayed_factor_follows_the_pacer_after_simulated_429s(self):
        from core import tiktok_api as api_mod

        with patch.object(api_mod, "_DEFAULT_PACER", None):
            pacer = api_mod._default_pacer()
        if pacer is None or not callable(getattr(pacer, "adaptive_factor", None)):
            self.skipTest("pacing module unavailable")
        hook = getattr(pacer, "outcome_hook", None)
        self.assertTrue(callable(hook))
        self.assertIs(hook(), request_metrics.record_outcome)

        for _ in range(3):
            pacer.record_outcome("api", 429, 120)
        snap = request_metrics.snapshot()
        self.assertAlmostEqual(snap["adaptive_factor"], pacer.adaptive_factor())
        self.assertEqual(snap["rate_limit_hits"], 3)
        self.assertEqual(snap["outcome_count"], 3)

        for _ in range(20):
            pacer.record_outcome("api", 200, 20)
        self.assertAlmostEqual(
            request_metrics.snapshot()["adaptive_factor"], pacer.adaptive_factor()
        )

    def test_get_browser_honours_pacer_retry_delay_on_429(self):
        from core.tiktok_api import TikTokAPI

        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        api._wait_for_gap = lambda context="api": None
        sleeps = []
        api._sleep = sleeps.append
        seen = []

        def retry_delay(status, headers, attempt):
            seen.append((status, dict(headers or {}), attempt))
            return 42.0

        api.pacer = SimpleNamespace(
            retry_delay=retry_delay,
            record_outcome=lambda *args, **kwargs: None,
        )
        responses = iter(
            [
                SimpleNamespace(status_code=429, headers={"Retry-After": "5"}, text=""),
                SimpleNamespace(status_code=200, headers={}, text="ok"),
            ]
        )
        calls = []

        class Client:
            def get(self, url, **kwargs):
                calls.append(url)
                return next(responses)

        api.http_client = Client()
        result = api._get_browser("https://www.tiktok.com/api/test")
        self.assertEqual(result.status_code, 200)
        self.assertEqual(len(calls), 2)
        self.assertEqual(sleeps, [42.0])
        self.assertEqual(seen[0][0], 429)
        self.assertEqual(seen[0][1]["Retry-After"], "5")
        self.assertEqual(seen[0][2], 0)


class LazyP95Tests(ContractTestCase):
    """LOW-11: AIMD must not sort the bounded history on each response."""

    def test_record_outcome_never_calls_percentile(self):
        pacing = _require(self, pc, "http_utils.pacing")
        pacer = _pacer(pacing)
        with patch.object(
            pacing, "percentile", side_effect=AssertionError("p95 sorted eagerly")
        ):
            for _ in range(250):
                pacer.record_outcome("api", 200, 6000)
        self.assertGreaterEqual(pacer.adaptive_factor(), 1.0)


class SessionRecoveryTests(ContractTestCase):
    def test_invalidate_sessions_rebuilds_without_reprobing_or_losing_identity(self):
        client = _fake_client(self)
        old_req = client.req
        old_stream = client.req_stream
        pacer, profile = client.pacer, client.profile
        with patch.object(
            hc.HttpClient, "_probe_proxy", side_effect=AssertionError("proxy probed on recovery")
        ):
            client.invalidate_sessions()
        self.assertIsNot(client.req, old_req)
        self.assertIsNot(client.req_stream, old_stream)
        self.assertIs(client.pacer, pacer)
        self.assertIs(client.profile, profile)
        self.assertIs(client.cookies, FAKE_COOKIES)
        self.assertEqual(client.default_timeout, (10, 30))

    def test_invalidate_sessions_reuses_cached_proxy_decision(self):
        client = _fake_client(self)
        proxy = "http://user:secret@proxy.example:8080"
        client.proxy = proxy
        with patch.dict(hc._PROXY_RESULTS, {proxy: (True, 0.0)}, clear=True), patch.object(
            hc.HttpClient, "_probe_proxy", side_effect=AssertionError("proxy probed on recovery")
        ):
            client.invalidate_sessions()
        self.assertEqual(client.req.proxies.get("http"), proxy)
        self.assertEqual(client.req_stream.proxies.get("https"), proxy)
        self.assertEqual(client.req_third_party.proxies.get("https"), proxy)


if __name__ == "__main__":
    unittest.main()
