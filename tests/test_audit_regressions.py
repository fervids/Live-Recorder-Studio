"""Cross-stream audit regressions (all synthetic, network-free and isolated).

The environment is redirected *before* any application module is imported so
no live app-data DB, cookie file, recording or log file can be touched.
"""
import atexit
import http.client
from contextlib import closing
import json
import os
import re
import shutil
import socket
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from urllib.parse import quote

# Must precede every application import (module-level STATE / logger setup).
os.environ["TIKTOK_RECORDER_LOG_FILE"] = "0"
if not os.environ.get("TIKTOK_RECORDER_DATA_DIR"):
    _AUDIT_DATA_DIR = tempfile.mkdtemp(prefix="agent9-audit-")
    os.environ["TIKTOK_RECORDER_DATA_DIR"] = _AUDIT_DATA_DIR
    atexit.register(shutil.rmtree, _AUDIT_DATA_DIR, ignore_errors=True)

from tests._path import ROOT  # noqa: E402  (adds src/ to sys.path; pins gui)

from gui.recorder_service import FlvTimestampNormalizer, RecordingJob  # noqa: E402
from gui.webapp import server as server_mod  # noqa: E402
from gui.webapp import state as state_mod  # noqa: E402
from gui.webapp.storage import (  # noqa: E402
    CURRENT_SCHEMA_VERSION,
    StateStorage,
    StateStorageError,
    default_payload,
)


WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"


# ---------------------------------------------------------------------------
# Synthetic FLV helpers
# ---------------------------------------------------------------------------

def flv_header():
    return b"FLV\x01\x05\x00\x00\x00\x09" + b"\x00\x00\x00\x00"


def flv_tag(ts, data=b"abc", tag_type=18):
    size = len(data)
    return bytes([
        tag_type,
        (size >> 16) & 0xFF, (size >> 8) & 0xFF, size & 0xFF,
        (ts >> 16) & 0xFF, (ts >> 8) & 0xFF, ts & 0xFF, (ts >> 24) & 0xFF,
        0, 0, 0,
    ]) + data + (11 + size).to_bytes(4, "big")


def tag_timestamps(raw):
    out = []
    pos = 13
    while pos + 11 <= len(raw):
        size = (raw[pos + 1] << 16) | (raw[pos + 2] << 8) | raw[pos + 3]
        out.append(
            (raw[pos + 4] << 16) | (raw[pos + 5] << 8)
            | raw[pos + 6] | (raw[pos + 7] << 24)
        )
        pos += 11 + size + 4
    return out


def sample_payload(tag="audit"):
    """A complete, small AppState-shaped payload for storage tests."""
    return {
        "schema_version": CURRENT_SCHEMA_VERSION,
        "settings": {"theme": tag, "request_timeout_s": 12},
        "order": ["creator"],
        "stats": {"creator": {"samples": [[1, 100]]}},
        "sessions_log": [],
        "accounts": [{"username": "creator", "room_id": "1", "tags": []}],
    }


# ---------------------------------------------------------------------------
# 1. Timeout plumbing (AppState -> LiveInfoFetcher -> TikTokAPI)
# ---------------------------------------------------------------------------

class TimeoutPlumbingTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        folder = Path(self.tmp.name)
        patchers = [
            patch.object(state_mod, "STATE_DB_PATH", folder / "gui_state.sqlite3"),
            patch.object(state_mod, "STATE_PATH", folder / "gui_state.json"),
            patch.object(state_mod, "COOKIES_PATH", folder / "cookies.json"),
        ]
        for patcher in patchers:
            patcher.start()
            self.addCleanup(patcher.stop)
        self.app = state_mod.AppState()
        self.addCleanup(self.app.shutdown)

    def test_api_extras_and_fetcher_forward_request_timeout(self):
        self.app.settings["request_timeout_s"] = 7.5
        extras = self.app._api_extras()
        self.assertEqual(extras["default_timeout"], 7.5)
        self.assertIn("profile", extras)
        self.assertIn("pacing", extras)

        seen = {}

        class FakeTikTokAPI:
            def __init__(self, **kwargs):
                seen.update(kwargs)

        with patch("core.tiktok_api.TikTokAPI", FakeTikTokAPI):
            fetcher = self.app._live_fetcher()
            self.assertEqual(fetcher._default_timeout, 7.5)
            api = fetcher._api()

        self.assertIsInstance(api, FakeTikTokAPI)
        self.assertEqual(seen["default_timeout"], 7.5)
        self.assertIn("profile", seen)
        self.assertIn("pacing", seen)

    def test_recording_job_accepts_api_extras(self):
        # Regression: AppState passes _api_extras() to RecordingJob as well as
        # to the live-info fetcher; a kwarg accepted by one must be accepted by
        # the other or starting a recording raises TypeError (audit bug).
        self.app.settings["request_timeout_s"] = 7.5
        extras = self.app._api_extras()
        job = RecordingJob(username="tester", output_dir=self.tmp.name, **extras)
        self.assertEqual(job.default_timeout, 7.5)

        seen = {}

        class FakeTikTokAPI:
            def __init__(self, **kwargs):
                seen.update(kwargs)

        with patch("core.tiktok_api.TikTokAPI", FakeTikTokAPI):
            job._api()
        self.assertEqual(seen["default_timeout"], 7.5)
        self.assertIn("profile", seen)
        self.assertIn("pacing", seen)

    def test_invalid_or_zero_timeout_is_not_forwarded(self):
        self.app.settings["request_timeout_s"] = "not-a-number"
        self.assertNotIn("default_timeout", self.app._api_extras())
        self.app.settings["request_timeout_s"] = 0
        extras = self.app._api_extras()
        self.assertEqual(extras["default_timeout"], 15.0)


# ---------------------------------------------------------------------------
# Shared loopback server (one per class: avoids ~0.5 s shutdown per test)
# ---------------------------------------------------------------------------

class _HttpCase(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.httpd, cls.port = server_mod.serve_background("127.0.0.1", 0)

    @classmethod
    def tearDownClass(cls):
        cls.httpd.shutdown()
        cls.httpd.server_close()

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        patcher = patch.dict(server_mod.STATE.settings, {"output_dir": self.tmp.name})
        patcher.start()
        self.addCleanup(patcher.stop)

    def _request(self, method, target, body=None, headers=None, timeout=3):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=timeout)
        conn.request(method, target, body=body, headers=headers or {})
        res = conn.getresponse()
        payload = res.read()
        status = res.status
        response_headers = {k.lower(): v for k, v in res.getheaders()}
        conn.close()
        return status, response_headers, payload

    def _raw_headers(self, request_bytes, timeout=2):
        with socket.create_connection(("127.0.0.1", self.port), timeout=timeout) as sock:
            sock.sendall(request_bytes)
            sock.settimeout(timeout)
            data = b""
            while b"\r\n\r\n" not in data:
                chunk = sock.recv(4096)
                if not chunk:
                    break
                data += chunk
        return data.split(b"\r\n\r\n", 1)[0].lower()


# ---------------------------------------------------------------------------
# 2. Security endpoint contracts
# ---------------------------------------------------------------------------

class CookieSecretExposureTests(_HttpCase):
    def test_detail_get_with_real_profile_hides_values_and_key_names(self):
        cookie_file = Path(self.tmp.name) / "cookies.json"
        cookie_file.write_text(json.dumps({
            "name": "audit-profile",
            "device_id": "DEVICE-SECRET",
            "cookies": {"sessionid": "SESSION-SECRET", "msToken": "TOKEN-SECRET"},
        }), encoding="utf-8")
        with patch.object(state_mod, "COOKIES_PATH", cookie_file):
            state_mod.invalidate_cookie_cache()
            self.addCleanup(state_mod.invalidate_cookie_cache)
            status, headers, body = self._request(
                "GET", "/api/cookie-profiles/0",
                headers={"Origin": "https://evil.example"},
            )

        self.assertEqual(status, 200)
        for secret in (
            b"SESSION-SECRET", b"TOKEN-SECRET", b"DEVICE-SECRET",
            b"sessionid", b"msToken", b"device_id", b'"cookies"', b'"keys"',
        ):
            self.assertNotIn(secret, body, secret)
        self.assertNotIn("access-control-allow-origin", headers)
        profile = json.loads(body)["profile"]
        self.assertEqual(
            set(profile), {"index", "name", "source", "has_session", "accounts"}
        )
        self.assertTrue(profile["has_session"])
        self.assertEqual(profile["name"], "audit-profile")

    def test_list_reports_key_count_without_names_or_values(self):
        # Regression: the UI read p.keys.length from the public payload, but
        # SEC-1 removed "keys" — opening Cookies crashed with
        # "Cannot read properties of undefined (reading 'length')".
        # The list payload may carry the count, never the names.
        cookie_file = Path(self.tmp.name) / "cookies.json"
        cookie_file.write_text(json.dumps({
            "name": "audit-profile",
            "device_id": "DEVICE-SECRET",
            "cookies": {"sessionid": "SESSION-SECRET", "msToken": "TOKEN-SECRET"},
        }), encoding="utf-8")
        with patch.object(state_mod, "COOKIES_PATH", cookie_file):
            state_mod.invalidate_cookie_cache()
            self.addCleanup(state_mod.invalidate_cookie_cache)
            status, _, body = self._request("GET", "/api/cookie-profiles")

        self.assertEqual(status, 200)
        for secret in (
            b"SESSION-SECRET", b"TOKEN-SECRET", b"DEVICE-SECRET",
            b"sessionid", b"msToken", b'"keys"',
        ):
            self.assertNotIn(secret, body, secret)
        profiles = json.loads(body)["profiles"]
        self.assertEqual(len(profiles), 1)
        self.assertEqual(profiles[0]["key_count"], 2)
        self.assertNotIn("keys", profiles[0])

    def test_reveal_rejects_spoofed_host_before_reading_secrets(self):
        secrets = {"cookies": {"sessionid": "SESSION-SECRET"}, "device_id": "DEV"}
        with patch.object(
            server_mod.STATE, "cookie_profile_secrets",
            return_value=secrets, create=True,
        ) as reveal:
            status, _, body = self._request(
                "POST", "/api/cookie-profiles/0/reveal", body="{}",
                headers={
                    "Content-Type": "application/json",
                    "Host": f"evil@127.0.0.1:{self.port}",
                },
            )
        self.assertEqual(status, 400)
        reveal.assert_not_called()
        self.assertNotIn(b"SESSION-SECRET", body)

    def test_cross_origin_sse_and_stream_have_no_acao(self):
        origin = "https://evil.example"
        raw = (
            f"GET /api/events HTTP/1.1\r\n"
            f"Host: 127.0.0.1:{self.port}\r\n"
            f"Origin: {origin}\r\n"
            f"Connection: close\r\n\r\n"
        ).encode()
        sse_head = self._raw_headers(raw)
        self.assertIn(b"text/event-stream", sse_head)
        self.assertNotIn(b"access-control-allow-origin", sse_head)

        status, headers, _ = self._request(
            "GET", "/stream/does-not-exist", headers={"Origin": origin}
        )
        self.assertEqual(status, 404)
        self.assertNotIn("access-control-allow-origin", headers)

    def test_malformed_json_mutation_is_a_clean_400(self):
        status, _, body = self._request(
            "POST", "/api/accounts/quick-add", body="{oops",
            headers={"Content-Type": "application/json"},
        )
        self.assertEqual(status, 400)
        self.assertIn(b"Malformed JSON", body)
        self.assertNotIn(b"Traceback", body)


class WebhookGuardTests(_HttpCase):
    def test_private_webhook_urls_are_rejected_by_the_real_validator(self):
        # No patch of validate_webhook_url: private IP literals and credentials
        # are rejected without DNS or any outbound connection.
        with patch.object(server_mod.STATE, "save"):
            for url in (
                "https://192.168.1.10/hook",
                "http://127.0.0.1:9999/hook",
                "https://user:password@hooks.example/hook",
            ):
                with self.subTest(url=url):
                    status, _, body = self._request(
                        "PUT", "/api/settings",
                        body=json.dumps({"webhook_url": url}),
                        headers={"Content-Type": "application/json"},
                    )
                    self.assertEqual(status, 400)
                    self.assertIn(b"webhook", body.lower())


# ---------------------------------------------------------------------------
# 3. Data safety
# ---------------------------------------------------------------------------

class DataSafetyTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.db_path = Path(self.tmp.name) / "gui_state.sqlite3"

    def test_locked_load_then_empty_save_does_not_wipe_rows(self):
        payload = sample_payload("locked")
        storage = StateStorage(self.db_path)
        self.addCleanup(storage.close)
        storage.save(payload)

        real_open = storage._open
        calls = []

        def flaky_open():
            calls.append(1)
            if len(calls) == 1:
                raise sqlite3.OperationalError("database is locked")
            return real_open()

        with patch.object(storage, "_open", side_effect=flaky_open):
            loaded = storage.load()
            self.assertEqual(loaded, default_payload())
            with self.assertRaises(StateStorageError):
                storage.save(loaded)  # empty payload must not replace real data

        fresh = StateStorage(self.db_path)
        self.assertEqual(fresh.load(), payload)
        fresh.close()

    def test_app_save_refuses_future_schema_without_losing_accounts(self):
        folder = Path(self.tmp.name)
        patchers = [
            patch.object(state_mod, "STATE_DB_PATH", self.db_path),
            patch.object(state_mod, "STATE_PATH", folder / "gui_state.json"),
            patch.object(state_mod, "COOKIES_PATH", folder / "cookies.json"),
        ]
        for patcher in patchers:
            patcher.start()
            self.addCleanup(patcher.stop)
        app = state_mod.AppState()
        self.addCleanup(app.shutdown)
        app.add_account("creator")
        app.save()

        with closing(sqlite3.connect(str(self.db_path))) as conn:
            conn.execute("UPDATE meta SET value = '99' WHERE key = 'schema_version'")
            conn.commit()
        app.save()  # must swallow StateSchemaTooNew, never crash a worker

        with closing(sqlite3.connect(str(self.db_path))) as conn:
            version = conn.execute(
                "SELECT value FROM meta WHERE key = 'schema_version'"
            ).fetchone()[0]
            accounts = conn.execute("SELECT count(*) FROM accounts").fetchone()[0]
        self.assertEqual(version, "99")
        self.assertEqual(accounts, 1)

    def test_unparseable_legacy_json_never_bricks_startup(self):
        folder = Path(self.tmp.name)
        json_path = folder / "gui_state.json"
        json_path.write_text('{"accounts": [', encoding="utf-8")
        patchers = [
            patch.object(state_mod, "STATE_DB_PATH", self.db_path),
            patch.object(state_mod, "STATE_PATH", json_path),
            patch.object(state_mod, "COOKIES_PATH", folder / "cookies.json"),
        ]
        for patcher in patchers:
            patcher.start()
            self.addCleanup(patcher.stop)

        first = state_mod.AppState()
        try:
            self.assertEqual(first.accounts, {})
            self.assertGreaterEqual(first.settings["poll_interval"], 65)
            self.assertEqual(
                first.storage.get_meta(state_mod._MIGRATION_MARKER), "1"
            )
        finally:
            first.shutdown()

        # A later valid file must not be imported over the permanently bad one.
        json_path.write_text(
            json.dumps({"accounts": [{"username": "late"}]}), encoding="utf-8"
        )
        second = state_mod.AppState()
        try:
            self.assertNotIn("late", second.accounts)
        finally:
            second.shutdown()

    def test_true_corruption_is_quarantined_instead_of_deleted(self):
        bad = b"this is not a sqlite database at all"
        self.db_path.write_bytes(bad)
        storage = StateStorage(self.db_path)
        self.addCleanup(storage.close)
        self.assertEqual(storage.load(), default_payload())

        quarantined = list(Path(self.tmp.name).glob("gui_state.sqlite3.corrupt-*"))
        self.assertEqual(len(quarantined), 1)
        self.assertEqual(quarantined[0].read_bytes(), bad)

        payload = sample_payload("after-quarantine")
        storage.save(payload)
        fresh = StateStorage(self.db_path)
        self.addCleanup(fresh.close)
        self.assertEqual(fresh.load(), payload)


# ---------------------------------------------------------------------------
# 4. Recording correctness (distinct angles from the recording work stream)
# ---------------------------------------------------------------------------

class RecordingAuditTests(unittest.TestCase):
    def test_failed_conversion_is_an_error_and_never_uploaded(self):
        with tempfile.TemporaryDirectory() as folder:
            out = Path(folder) / "capture_flv.mp4"

            class Api:
                def download_live_stream(self, url):
                    yield b"x" * 5000

            job = RecordingJob(username="creator", use_telegram=True)
            events = []
            job.on_event = lambda kind, payload: events.append(kind)
            final = str(Path(folder) / "capture.flv")
            with patch.object(job, "_convert", return_value=(final, False)) as convert, \
                 patch.object(job, "_telegram_upload") as upload:
                job._record_stream(Api(), "creator", "123", ["https://cdn/a.flv"], str(out))

            convert.assert_called_once()
            upload.assert_not_called()
            self.assertEqual(job.stats.status, "error")
            self.assertIn("Conversion failed", job.stats.message)
            self.assertIn("error", events)

    def test_extended_timestamp_rollover_forward_stays_continuous(self):
        stream = flv_header() + flv_tag(0xFFFFF0) + flv_tag(0x1000010)
        normalizer = FlvTimestampNormalizer()
        out = normalizer.feed(stream) + normalizer.finish()
        self.assertEqual(normalizer.splices, 0)
        self.assertEqual(tag_timestamps(out), [0xFFFFF0, 0x1000010])

    def test_extended_timestamp_rollover_backward_is_spliced(self):
        stream = flv_header() + flv_tag(0x1000010) + flv_tag(0x10)
        normalizer = FlvTimestampNormalizer()
        out = normalizer.feed(stream) + normalizer.finish()
        self.assertEqual(normalizer.splices, 1)
        stamps = tag_timestamps(out)
        self.assertTrue(all(b > a for a, b in zip(stamps, stamps[1:])), stamps)

    def test_oversized_tag_before_first_good_tag_resyncs(self):
        bad = bytes([18, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0, 0, 0, 0]) + b"junk"
        stream = flv_header() + bad + flv_tag(1000) + flv_tag(1040)
        normalizer = FlvTimestampNormalizer()
        out = normalizer.feed(stream) + normalizer.finish()
        self.assertEqual(normalizer.tag_count, 2)
        self.assertEqual(tag_timestamps(out), [1000, 1040])
        self.assertEqual(out.count(b"FLV"), 1)


# ---------------------------------------------------------------------------
# 5. HTTP Range / HEAD edge cases not in the range work-stream file
# ---------------------------------------------------------------------------

class RangeAuditTests(_HttpCase):
    def _file_url(self, path):
        return "/api/recordings/file?path=" + quote(str(path))

    def test_empty_file_with_range_returns_416_and_zero_total(self):
        video = Path(self.tmp.name) / "TK_empty.mp4"
        video.write_bytes(b"")
        status, headers, body = self._request(
            "GET", self._file_url(video), headers={"Range": "bytes=0-9"}
        )
        self.assertEqual(status, 416)
        self.assertEqual(headers.get("content-range"), "bytes */0")
        self.assertTrue(body)

    def test_unusable_ranges_are_416_and_malformed_syntax_is_ignored(self):
        video = Path(self.tmp.name) / "TK_range.mp4"
        video.write_bytes(b"0123456789")
        for value in ("bytes=-0", "bytes=5-1"):
            with self.subTest(value=value):
                status, headers, _ = self._request(
                    "GET", self._file_url(video), headers={"Range": value}
                )
                self.assertEqual(status, 416)
                self.assertEqual(headers.get("content-range"), "bytes */10")
        # RFC 9110 allows a server to disregard a Range it cannot parse.
        status, _, body = self._request(
            "GET", self._file_url(video), headers={"Range": "bytes=abc-def"}
        )
        self.assertEqual(status, 200)
        self.assertEqual(body, b"0123456789")

    def test_head_404_has_no_body_and_no_chunked_encoding(self):
        status, headers, body = self._request(
            "HEAD", "/api/recordings/file?path=missing.mp4"
        )
        self.assertEqual(status, 404)
        self.assertEqual(body, b"")
        self.assertNotIn("transfer-encoding", headers)
        self.assertGreater(int(headers["content-length"]), 0)


# ---------------------------------------------------------------------------
# 6. Frontend static guards
# ---------------------------------------------------------------------------

def _asset(name):
    return (WEB / name).read_text(encoding="utf-8")


def _luminance(hex_colour):
    channels = [int(hex_colour[i:i + 2], 16) / 255 for i in (1, 3, 5)]
    linear = [
        value / 12.92 if value <= 0.04045 else ((value + 0.055) / 1.055) ** 2.4
        for value in channels
    ]
    return 0.2126 * linear[0] + 0.7152 * linear[1] + 0.0722 * linear[2]


def _contrast(foreground, background):
    high, low = sorted((_luminance(foreground), _luminance(background)), reverse=True)
    return (high + 0.05) / (low + 0.05)


class FrontendAuditTests(unittest.TestCase):
    def test_hls_preview_retry_cap_is_bounded_and_used(self):
        js = _asset("app.js")
        match = re.search(r"const\s+PREVIEW_RETRY_MAX\s*=\s*(\d+)\s*;", js)
        self.assertIsNotNone(match)
        self.assertLessEqual(int(match.group(1)), 10)
        self.assertIn("Math.min(8000", js)
        self.assertGreaterEqual(js.count("retries >= PREVIEW_RETRY_MAX"), 2)

        start = js.index("function startHls(")
        end = js.find("\nfunction ", start + 10)
        hls_fn = js[start:end if end > 0 else start + 4000]
        self.assertIn("retries >= PREVIEW_RETRY_MAX", hls_fn)
        self.assertIn("previewRetryDelay(retries)", hls_fn)

    def test_modal_shortcuts_ignore_focused_buttons(self):
        js = _asset("app.js")
        guard = "/^(INPUT|TEXTAREA|SELECT|BUTTON)$/"
        positions = [m.start() for m in re.finditer(re.escape(guard), js)]
        self.assertGreaterEqual(len(positions), 2)
        for index in positions:
            before = js[max(0, index - 800):index]
            after = js[index:index + 200]
            self.assertIn('classList.contains("open")', before)
            self.assertTrue(
                "editPlayToggle" in after or "playToggle" in after, after
            )
        self.assertIn('getAttribute?.("role") === "button"', js)

    def test_low_contrast_faint_tokens_were_replaced(self):
        css = _asset("styles.css")
        light_start = css.index('body[data-theme="light"]')
        dark, light = css[:light_start], css[light_start:]

        def token(block, name):
            match = re.search(rf"--{name}:\s*(#[0-9a-fA-F]{{6}})\s*;", block)
            self.assertIsNotNone(match, name)
            return match.group(1)

        dark_faint = token(dark, "faint")
        light_faint = token(light, "faint")
        self.assertGreaterEqual(_contrast(dark_faint, token(dark, "bg")), 4.5)
        self.assertGreaterEqual(_contrast(light_faint, token(light, "bg")), 4.5)
        self.assertNotEqual(dark_faint, "#5b6069")
        self.assertNotEqual(light_faint, "#8995a3")
        self.assertIn("color: var(--faint); padding: 2px 8px 4px;", css)

    def test_cookie_edit_uses_the_guarded_reveal_route(self):
        js = _asset("app.js")
        needle = "/api/cookie-profiles/${p.index}/reveal"
        self.assertIn(needle, js)
        snippet = js[js.index(needle):js.index(needle) + 200]
        self.assertIn('method: "POST"', snippet)
        self.assertIn("revealed.cookies", js)

    def test_cookie_profiles_never_read_length_off_missing_keys(self):
        # Regression: renderCookieProfiles crashed on p.keys.length because
        # the public payload has no "keys" (SEC-1). The count comes from
        # key_count (Array.isArray fallback for legacy payloads only).
        js = _asset("app.js")
        # The crash site interpolated ${p.keys.length} directly; any remaining
        # p.keys.length read must sit behind the Array.isArray guard.
        self.assertNotIn("${p.keys.length}", js)
        self.assertIn("Array.isArray(p.keys) ? p.keys.length", js)
        self.assertIn("p.key_count", js)
        self.assertIn("Array.isArray(p.accounts)", js)

    def test_recording_delete_releases_thumbnail_streams_first(self):
        # Regression: in-flight thumbnail <video> loads hold range streams
        # (and the file handle) open server-side, so unlink() failed with
        # WinError 32 — single deletes needed manual retries and bulk
        # delete failed outright, then cleared the selection and claimed
        # success anyway. Deletes must abort thumbnails first, stalled
        # thumbnail loads must time out, and bulk failures stay selected.
        js = _asset("app.js")
        self.assertIn("state.thumbnailVideos.set(rec.path, video)", js)
        self.assertIn("function abortRecordingThumbnail(path)", js)
        self.assertIn("function releaseRecordingMedia(path)", js)
        self.assertIn("releaseRecordingMedia(rec.path)", js)
        self.assertIn("abortRecordingThumbnail(path)", js)
        self.assertIn("closeRecordingPlayer()", js)
        self.assertIn("data?.pending", js)
        self.assertIn("setTimeout(cleanup, 15000)", js)
        start = js.index('$("#recBulkDelete").addEventListener')
        bulk = js[start:js.index('$("#playbackSpeed")', start)]
        self.assertIn("paths.map((path) => releaseRecordingMedia(path))", bulk)
        self.assertIn("data?.pending", bulk)
        self.assertIn("failed.push(path)", bulk)
        self.assertNotIn("state.selectedRecordings.clear()", bulk)
        self.assertNotIn("Selected recordings deleted", bulk)

    def test_engine_bars_are_live_rgb_not_static_fixtures(self):
        # The sidebar bars used to be fixed nth-child heights with a flat
        # accent color. They must be driven by renderEngine() samples and
        # only take the RGB hue-cycle treatment while the engine is active.
        js = _asset("app.js")
        css = _asset("styles.css")
        self.assertIn("engineHistory.push(level)", js)
        self.assertIn('bar.style.height', js)
        # Steady load must not flatline: each bar is shaped off its sample
        # (EQ silhouette + travelling wave), and the row keeps moving
        # between samples via the pulse/shine animations.
        self.assertIn("engineBarShapes", js)
        self.assertIn("engineTick", js)
        self.assertIn("@keyframes engine-hue-cycle", css)
        self.assertIn("@keyframes engine-bar-pulse", css)
        self.assertIn("@keyframes engine-shine", css)
        self.assertIn(".engine-card.on .engine-bars i:nth-child(1)", css)
        self.assertNotIn(".engine-bars i:nth-child(2) { height:", css)
        self.assertNotIn(".engine-bars i:nth-child(6) { height:", css)

    def test_main_ui_uses_one_flat_token_system(self):
        # Taste-system pass: flat opaque chrome (no topbar blur, no brand
        # gradient, no card shadow token) and one control radius token
        # instead of ad-hoc 9px corners scattered across components.
        css = _asset("styles.css")
        self.assertNotIn("backdrop-filter: blur(8px)", css)
        self.assertNotIn("linear-gradient(145deg", css)
        self.assertNotIn("--shadow:", css)
        self.assertNotIn("border-radius: 9px", css)
        self.assertIn("background: var(--bg-soft);", css)

    def test_queued_trim_token_is_polled_and_stale_token_rejected(self):
        js = _asset("app.js")
        for hook in (
            "function waitForHeavyJob(", "/api/heavy-job?id=",
            'res?.status === "queued"', "res?.token",
            "token !== state.editToken",
        ):
            self.assertIn(hook, js, hook)
        index = js.index('res?.status === "queued"')
        self.assertIn("waitForHeavyJob(res.token, token)", js[index:index + 400])


if __name__ == "__main__":
    unittest.main()
