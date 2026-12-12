"""Regression tests for verified webapp bugs (no real network calls)."""
import http.client
import json
import os
import socket
import tempfile
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest.mock import MagicMock, patch
from urllib.parse import quote

from tests._path import *  # noqa: F401,F403
from gui.webapp import server as server_mod
from gui.webapp import state as state_mod
from gui.webapp import stream as stream_mod


def _request(port, method, target, body=None, headers=None, timeout=5):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    conn.request(method, target, body=body, headers=headers or {})
    res = conn.getresponse()
    payload = res.read()
    response_headers = dict((k.lower(), v) for k, v in res.getheaders())
    conn.close()
    return res.status, response_headers, payload


def _raw_request(port, head, timeout=3):
    """Send a raw request and return the beginning of the response."""
    with socket.create_connection(("127.0.0.1", port), timeout=timeout) as sock:
        sock.sendall(head)
        sock.settimeout(timeout)
        data = b""
        while b"\r\n\r\n" not in data:
            chunk = sock.recv(4096)
            if not chunk:
                break
            data += chunk
    return data


class _ServerTestCase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.folder = Path(self.tmp.name)
        self._old_output = server_mod.STATE.settings["output_dir"]
        server_mod.STATE.settings["output_dir"] = str(self.folder)
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)

    def tearDown(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        server_mod.STATE.settings["output_dir"] = self._old_output
        self.tmp.cleanup()


class OriginAndBodyTests(_ServerTestCase):
    def test_cross_origin_mutation_is_rejected(self):
        server_mod.STATE.log("info", "keep-me")
        status, _headers, body = _request(
            self.port, "POST", "/api/logs/clear", body="{}",
            headers={
                "Content-Type": "application/json",
                "Origin": "https://evil.example",
            },
        )
        self.assertEqual(status, 403)
        self.assertNotIn(b"keep-me", body)
        self.assertTrue(any(e["message"] == "keep-me" for e in server_mod.STATE.logs))

    def test_wrong_loopback_port_is_rejected(self):
        status, _, _ = _request(
            self.port, "POST", "/api/stop-all", body="{}",
            headers={
                "Content-Type": "application/json",
                "Origin": f"http://127.0.0.1:{self.port + 1}",
            },
        )
        self.assertEqual(status, 403)

    def test_same_origin_and_localhost_are_accepted(self):
        for origin in (f"http://127.0.0.1:{self.port}", f"http://localhost:{self.port}"):
            status, _, _ = _request(
                self.port, "POST", "/api/stop-all", body="{}",
                headers={"Content-Type": "application/json", "Origin": origin},
            )
            self.assertEqual(status, 200, origin)

    def test_non_json_content_type_is_415(self):
        status, _, body = _request(
            self.port, "POST", "/api/stop-all", body="{}",
            headers={"Content-Type": "text/plain"},
        )
        self.assertEqual(status, 415)
        self.assertIn(b"Unsupported Media Type", body)

    def test_missing_content_type_still_accepts_legacy_body(self):
        status, _, _ = _request(self.port, "POST", "/api/stop-all", body="{}")
        self.assertEqual(status, 200)

    def test_options_returns_405(self):
        status, headers, _ = _request(self.port, "OPTIONS", "/api/settings")
        self.assertEqual(status, 405)
        self.assertIn("get", headers.get("allow", "").lower())

    def test_negative_content_length_returns_400(self):
        host = f"Host: 127.0.0.1:{self.port}\r\n".encode()
        response = _raw_request(
            self.port,
            b"POST /api/stop-all HTTP/1.1\r\n" + host +
            b"Content-Length: -1\r\nConnection: close\r\n\r\n",
        )
        self.assertIn(b" 400 ", response.split(b"\r\n", 1)[0])

    def test_oversized_content_length_returns_413(self):
        host = f"Host: 127.0.0.1:{self.port}\r\n".encode()
        response = _raw_request(
            self.port,
            b"POST /api/stop-all HTTP/1.1\r\n" + host +
            b"Content-Length: 2097152\r\nConnection: close\r\n\r\n",
        )
        self.assertIn(b" 413 ", response.split(b"\r\n", 1)[0])

    def test_chunked_body_returns_411(self):
        host = f"Host: 127.0.0.1:{self.port}\r\n".encode()
        response = _raw_request(
            self.port,
            b"POST /api/stop-all HTTP/1.1\r\n" + host +
            b"Transfer-Encoding: chunked\r\nConnection: close\r\n\r\n",
        )
        self.assertIn(b" 411 ", response.split(b"\r\n", 1)[0])

    def test_stats_export_cannot_inject_headers(self):
        status, headers, _ = _request(
            self.port,
            "GET",
            "/api/stats/export?kind=%0D%0ASet-Cookie:%20evil%3D1",
        )
        self.assertEqual(status, 200)
        self.assertEqual(
            headers.get("content-disposition"),
            'attachment; filename="stats-summary.csv"',
        )
        self.assertNotIn("set-cookie", headers)
        status, headers, _ = _request(self.port, "GET", "/api/stats/export?kind=sessions")
        self.assertEqual(status, 200)
        self.assertEqual(
            headers.get("content-disposition"),
            'attachment; filename="stats-sessions.csv"',
        )

    def test_stats_export_samples_still_works(self):
        status, headers, _ = _request(self.port, "GET", "/api/stats/export?kind=samples")
        self.assertEqual(status, 200)
        self.assertEqual(
            headers.get("content-disposition"),
            'attachment; filename="stats-samples.csv"',
        )


class SettingsPutTests(_ServerTestCase):
    def setUp(self):
        super().setUp()
        self._old_settings = dict(server_mod.STATE.settings)
        self.save_patcher = patch.object(server_mod.STATE, "save")
        self.save = self.save_patcher.start()

    def tearDown(self):
        self.save_patcher.stop()
        server_mod.STATE.settings.clear()
        server_mod.STATE.settings.update(self._old_settings)
        super().tearDown()

    def _put(self, payload):
        return _request(
            self.port, "PUT", "/api/settings", body=json.dumps(payload),
            headers={"Content-Type": "application/json"},
        )

    def test_bad_number_returns_400_without_poisoning_settings(self):
        before = dict(server_mod.STATE.settings)
        status, _, body = self._put({"poll_interval": "abc"})
        self.assertEqual(status, 400)
        self.assertIn(b"poll_interval", body)
        self.assertEqual(server_mod.STATE.settings, before)
        self.save.assert_not_called()

    def test_bad_value_aborts_every_other_update(self):
        before = dict(server_mod.STATE.settings)
        status, _, _ = self._put(
            {"theme": "light", "max_concurrent": "abc", "poll_interval": 120}
        )
        self.assertEqual(status, 400)
        self.assertEqual(server_mod.STATE.settings, before)

    def test_max_concurrent_is_clamped_to_at_least_one(self):
        status, _, body = self._put({"max_concurrent": 0, "poll_interval": 120})
        self.assertEqual(status, 200)
        response = json.loads(body)
        self.assertEqual(response["settings"]["max_concurrent"], 1)
        self.assertEqual(server_mod.STATE.settings["poll_interval"], 120)
        self.save.assert_called_once()

    def test_valid_numbers_are_coerced(self):
        status, _, body = self._put(
            {"check_concurrency": "5", "min_free_gb": "1.5", "poll_interval": 70}
        )
        self.assertEqual(status, 200)
        settings = json.loads(body)["settings"]
        self.assertEqual(settings["check_concurrency"], 5)
        self.assertEqual(settings["min_free_gb"], 1.5)
        self.assertEqual(settings["poll_interval"], 70)

    def test_put_honours_origin_check(self):
        status, _, _ = _request(
            self.port, "PUT", "/api/settings", body='{"poll_interval": 70}',
            headers={
                "Content-Type": "application/json",
                "Origin": "https://evil.example",
            },
        )
        self.assertEqual(status, 403)


class SidecarCleanupTests(_ServerTestCase):
    def test_delete_removes_metadata_thumbnail_and_scrub_proxy(self):
        video = self.folder / "TK_creator_delete.mp4"
        video.write_bytes(b"mp4")
        sidecar = video.with_suffix(".json")
        # Sidecar ownership must name this video; unrelated same-stem files
        # must not be removed with it.
        sidecar.write_text(json.dumps({"file": video.name}), encoding="utf-8")
        thumb = video.with_suffix(".jpg")
        thumb.write_bytes(b"jpg")
        proxy = state_mod.scrub_proxy_path(video)
        proxy.write_bytes(b"proxy")
        tmp_proxy = video.with_name(video.stem + ".scrub.tmp.mp4")
        tmp_proxy.write_bytes(b"tmp")
        legacy_proxy = video.with_name(video.stem + ".scrub.mp4")
        legacy_proxy.write_bytes(b"old-proxy")

        status, _, _ = _request(
            self.port, "POST", "/api/recordings/delete",
            body=json.dumps({"path": str(video)}),
            headers={"Content-Type": "application/json"},
        )
        self.assertEqual(status, 200)
        self.assertFalse(video.exists())
        self.assertFalse(sidecar.exists())
        self.assertFalse(thumb.exists())
        self.assertFalse(proxy.exists())
        self.assertFalse(legacy_proxy.exists())
        self.assertFalse(tmp_proxy.exists())

    def test_retention_removes_metadata_thumbnail_and_scrub_proxy(self):
        old_settings = dict(server_mod.STATE.settings)
        with patch.object(server_mod.STATE, "save"):
            try:
                video = self.folder / "TK_creator_old.mp4"
                video.write_bytes(b"mp4")
                sidecar = video.with_suffix(".json")
                sidecar.write_text(
                    json.dumps({"file": video.name, "recorded_at": time.time() - 10 * 86400}),
                    encoding="utf-8",
                )
                thumb = video.with_suffix(".jpg")
                thumb.write_bytes(b"jpg")
                proxy = state_mod.scrub_proxy_path(video)
                proxy.write_bytes(b"proxy")
                old = time.time() - 10 * 86400
                for item in (video, sidecar, thumb, proxy):
                    os.utime(item, (old, old))
                server_mod.STATE.settings["retention_days"] = 1
                self.assertEqual(server_mod.STATE.cleanup_retention(), 1)
                self.assertFalse(video.exists())
                self.assertFalse(sidecar.exists())
                self.assertFalse(thumb.exists())
                self.assertFalse(proxy.exists())
            finally:
                server_mod.STATE.settings.clear()
                server_mod.STATE.settings.update(old_settings)

    def test_retention_removes_proxy_when_metadata_is_missing(self):
        old_settings = dict(server_mod.STATE.settings)
        with patch.object(server_mod.STATE, "save"):
            try:
                video = self.folder / "TK_creator_nosidecar.mp4"
                video.write_bytes(b"mp4")
                proxy = video.with_name(video.stem + ".scrub.mp4")
                proxy.write_bytes(b"proxy")
                old = time.time() - 10 * 86400
                for item in (video, proxy):
                    os.utime(item, (old, old))
                server_mod.STATE.settings["retention_days"] = 1
                self.assertEqual(server_mod.STATE.cleanup_retention(), 1)
                self.assertFalse(video.exists())
                self.assertFalse(proxy.exists())
            finally:
                server_mod.STATE.settings.clear()
                server_mod.STATE.settings.update(old_settings)

    def test_prune_scrub_proxies_bounds_the_cache(self):
        scratch_root = self.folder / "root"
        scratch_root.mkdir()
        now = time.time()
        proxies = []
        for index in range(3):
            video = self.folder / f"TK_prune_{index}.mp4"
            video.write_bytes(b"mp4")
            proxy = state_mod.scrub_proxy_path(video)
            proxy.write_bytes(b"x" * 600)
            # Oldest first; prune must delete in that order.
            os.utime(proxy, (now - 300 + index * 60, now - 300 + index * 60))
            proxies.append(proxy)
        # A superseded legacy proxy: prune reclaims it along with evictions.
        orphan = self.folder / "TK_gone.scrub.mp4"
        orphan.write_bytes(b"x" * 600)

        with patch.object(state_mod, "ROOT", scratch_root), \
                patch.object(state_mod, "SCRUB_PROXY_CACHE_MAX_BYTES", 1000):
            self.assertEqual(server_mod.STATE.prune_scrub_proxies(), 3)
            self.assertFalse(proxies[0].exists())
            self.assertFalse(proxies[1].exists())
            self.assertTrue(proxies[2].exists())
            self.assertFalse(orphan.exists())
            # The proxy being generated is never evicted by its own build.
            with patch.object(state_mod, "SCRUB_PROXY_CACHE_MAX_BYTES", 1):
                self.assertEqual(
                    server_mod.STATE.prune_scrub_proxies(keep=proxies[2]), 0
                )
            self.assertTrue(proxies[2].exists())

    def test_prune_reaches_per_creator_subfolders(self):
        scratch_root = self.folder / "root2"
        scratch_root.mkdir()
        sub = self.folder / "nested_creator"
        sub.mkdir()
        orphan = sub / "TK_gone.scrub-v2.mp4"
        orphan.write_bytes(b"x" * 100)
        legacy = sub / "TK_gone.scrub.mp4"
        legacy.write_bytes(b"x" * 100)
        with patch.object(state_mod, "ROOT", scratch_root):
            removed = server_mod.STATE.prune_scrub_proxies()
        self.assertGreaterEqual(removed, 2)
        self.assertFalse(orphan.exists())
        self.assertFalse(legacy.exists())


class ErrorLeakTests(_ServerTestCase):
    def test_patch_failure_is_generic(self):
        with patch.object(
            server_mod, "update_cookie_profile",
            side_effect=RuntimeError("secret /home/alice/cookies.json"),
        ):
            status, _, body = _request(
                self.port, "PATCH", "/api/cookie-profiles/0", body='{"name": "x"}',
                headers={"Content-Type": "application/json"},
            )
        self.assertEqual(status, 500)
        self.assertNotIn(b"secret", body)
        self.assertNotIn(b"alice", body)
        self.assertIn(b"Internal server error", body)

    def test_delete_failure_is_generic(self):
        with patch.object(
            server_mod, "delete_cookie_profile",
            side_effect=RuntimeError("secret /home/alice/cookies.json"),
        ):
            status, _, body = _request(self.port, "DELETE", "/api/cookie-profiles/0")
        self.assertEqual(status, 500)
        self.assertNotIn(b"secret", body)
        self.assertIn(b"Internal server error", body)


class EventSubscriberTests(unittest.TestCase):
    def test_failed_chunk_start_still_unsubscribes(self):
        q = object()
        handler = server_mod.Handler.__new__(server_mod.Handler)
        with patch.object(state_mod.STATE, "subscribe", return_value=q), \
                patch.object(state_mod.STATE, "unsubscribe") as unsubscribe, \
                patch.object(server_mod.Handler, "_chunk_start", side_effect=RuntimeError("boom")), \
                patch.object(server_mod.Handler, "_chunk_end"):
            with self.assertRaises(RuntimeError):
                handler._events()
            unsubscribe.assert_called_once_with(q)


class CookieProfileTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name) / "cookies.json"
        self.base.write_text(
            json.dumps({"name": "base", "cookies": {"sessionid": "base"}}),
            encoding="utf-8",
        )
        self.patcher = patch.object(state_mod, "COOKIES_PATH", self.base)
        self.patcher.start()
        state_mod.invalidate_cookie_cache()

    def tearDown(self):
        state_mod.invalidate_cookie_cache()
        self.patcher.stop()
        self.tmp.cleanup()

    def test_three_adds_in_one_second_do_not_overwrite_each_other(self):
        for index in range(3):
            profiles = state_mod.add_cookie_profile(
                "same-name", {"sessionid": f"session-{index}"}
            )
            self.assertIsNotNone(profiles)
        self.assertEqual(len(profiles), 4)
        profiles = state_mod.read_cookie_profiles()
        cookies = {p["cookies"]["sessionid"] for p in profiles}
        self.assertEqual(cookies, {"base", "session-0", "session-1", "session-2"})
        sources = [p["source"] for p in profiles]
        self.assertEqual(len(set(sources)), 4)

    def test_concurrent_adds_create_unique_files(self):
        errors = []

        def worker(index):
            try:
                state_mod.add_cookie_profile("parallel", {"sessionid": f"p-{index}"})
            except Exception as exc:  # pragma: no cover - failure path
                errors.append(exc)

        threads = [threading.Thread(target=worker, args=(i,)) for i in range(8)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        self.assertEqual(errors, [])
        profiles = state_mod.read_cookie_profiles()
        self.assertEqual(len(profiles), 9)
        self.assertEqual(len({p["source"] for p in profiles}), 9)

    def test_cache_signature_and_data_are_swapped_together(self):
        self.assertIsInstance(state_mod._COOKIE_CACHE_LOCK, type(threading.Lock()))
        errors = []

        def worker():
            try:
                for _ in range(60):
                    state_mod.invalidate_cookie_cache()
                    sources = state_mod._read_cookie_sources()
                    self.assertTrue(all(isinstance(item[0], Path) for item in sources))
            except Exception as exc:  # pragma: no cover - failure path
                errors.append(exc)

        threads = [threading.Thread(target=worker) for _ in range(6)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        self.assertEqual(errors, [])
        state_mod.invalidate_cookie_cache()
        sources = state_mod._read_cookie_sources()
        self.assertEqual(sources[0][1]["cookies"]["sessionid"], "base")


class _RecordingExecutor:
    """Wraps a real pool so the test can inspect shutdown() arguments."""

    instances = []

    def __init__(self, **kwargs):
        self.kwargs = kwargs
        self.shutdown_kwargs = None
        self._real = ThreadPoolExecutor(**kwargs)
        _RecordingExecutor.instances.append(self)

    def submit(self, *args, **kwargs):
        return self._real.submit(*args, **kwargs)

    def shutdown(self, **kwargs):
        self.shutdown_kwargs = kwargs
        return self._real.shutdown(**kwargs)


class CheckAllTests(unittest.TestCase):
    def test_gate_waits_for_started_checks(self):
        tmp = tempfile.TemporaryDirectory()
        folder = Path(tmp.name)
        with patch.object(state_mod, "STATE_DB_PATH", folder / "state.sqlite3"), \
                patch.object(state_mod, "STATE_PATH", folder / "state.json"):
            app = state_mod.AppState()
            _RecordingExecutor.instances = []
            try:
                app.add_account("creator")
                with patch.object(app, "check_account", return_value=None), \
                        patch.object(state_mod, "ThreadPoolExecutor", _RecordingExecutor):
                    app._check_all_cycle(automatic=False)
                self.assertEqual(len(_RecordingExecutor.instances), 1)
                kwargs = _RecordingExecutor.instances[0].shutdown_kwargs
                self.assertIs(kwargs.get("wait"), True)
                self.assertIs(kwargs.get("cancel_futures"), True)
                self.assertFalse(app._check_all_running)
            finally:
                app.jobs.clear()
                app.shutdown()
                tmp.cleanup()


class _FakeResponse:
    def __init__(self, chunks):
        self.chunks = chunks

    def __enter__(self):
        return self

    def __exit__(self, *_args):
        return False

    def raise_for_status(self):
        return None

    def iter_content(self, chunk_size):
        return iter(self.chunks)


class MediaSessionTests(unittest.TestCase):
    def setUp(self):
        stream_mod.close_sessions()

    def tearDown(self):
        stream_mod.close_sessions()

    def test_checked_out_sessions_are_distinct_and_reused_after_release(self):
        first = stream_mod._session({"sessionid": "abc"}, device_id="device")
        held = {}

        def worker():
            held["session"] = stream_mod._session(
                {"sessionid": "abc"}, device_id="device"
            )

        thread = threading.Thread(target=worker)
        thread.start()
        thread.join()
        # A second concurrent checkout must never share the first session.
        self.assertIsNot(held["session"], first)
        stream_mod._release_session(first)
        reused = stream_mod._session({"sessionid": "abc"}, device_id="device")
        self.assertIs(reused, first)
        stream_mod._release_session(reused)
        stream_mod._release_session(held["session"])

    def test_session_pool_is_bounded_and_temp_sessions_close_on_release(self):
        with patch.object(stream_mod.requests.Session, "close", autospec=True) as close:
            held = []
            for index in range(stream_mod._MAX_MEDIA_SESSIONS + 6):
                held.append(
                    stream_mod._session(
                        {"sessionid": f"s-{index}"}, device_id=str(index)
                    )
                )
            pooled = sum(len(v) for v in stream_mod._MEDIA_SESSIONS.values())
            self.assertLessEqual(pooled, stream_mod._MAX_MEDIA_SESSIONS)
            for session in held:
                stream_mod._release_session(session)
            # Demand beyond the pool cap used temporary sessions, which are
            # closed on release instead of being pooled.
            self.assertGreaterEqual(close.call_count, 6)

    def test_close_sessions_clears_cache(self):
        stream_mod._session({"sessionid": "one"})
        stream_mod._session({"sessionid": "two"}, device_id="other")
        self.assertGreater(len(stream_mod._MEDIA_SESSIONS), 0)
        with patch.object(stream_mod.requests.Session, "close", autospec=True) as close:
            stream_mod.close_sessions()
        self.assertEqual(len(stream_mod._MEDIA_SESSIONS), 0)
        self.assertEqual(close.call_count, 2)

    def test_cookie_jar_that_cannot_scope_is_not_given_domainless_cookies(self):
        class MinimalJar:
            def __init__(self):
                self.updated = []

            def set(self, name, value, **kwargs):
                raise TypeError("no domain support")

            def update(self, mapping):
                self.updated.append(dict(mapping))

        jar = MinimalJar()
        session = MagicMock()
        session.cookies = jar
        with patch.object(stream_mod.requests, "Session", return_value=session), \
                patch.object(stream_mod.logger, "debug") as debug:
            stream_mod._session({"sessionid": "SECRET"})
        self.assertEqual(jar.updated, [], "domain-less cookie fallback returned")
        debug.assert_called_once()
        self.assertIn("sessionid", str(debug.call_args))

    def test_cookies_are_scoped_to_tiktok_domain(self):
        session = stream_mod._session({"sessionid": "SECRET"})
        cookies = list(session.cookies)
        self.assertEqual(len(cookies), 1)
        self.assertEqual(cookies[0].domain, ".tiktok.com")
        self.assertEqual(cookies[0].path, "/")

    def test_streaming_body_is_still_forwarded(self):
        session = MagicMock()
        session.get.return_value = _FakeResponse([b"ab", b"cd"])
        chunks = []
        with patch.object(stream_mod, "_session", return_value=session), \
                patch.object(stream_mod, "_allowed", return_value=True):
            stream_mod.pipe_asset(
                "https://cdn.tiktok.com/asset.ts", chunks.append
            )
        self.assertEqual(b"".join(chunks), b"abcd")
        self.assertIs(session.get.call_args.kwargs.get("stream"), True)


class HostAndCorsTests(_ServerTestCase):
    """SEC-2 / SEC-3: loopback Host validation and no wildcard CORS."""

    def test_foreign_host_is_rejected_on_every_method(self):
        bad = {"Host": f"evil.example:{self.port}"}
        for method, target, body, headers in (
            ("GET", "/api/health", None, bad),
            ("HEAD", "/api/recordings/file", None, bad),
            ("OPTIONS", "/api/settings", None, bad),
            ("POST", "/api/stop-all", "{}", {**bad, "Content-Type": "application/json"}),
            ("PUT", "/api/settings", "{}", {**bad, "Content-Type": "application/json"}),
            ("PATCH", "/api/cookie-profiles/0", "{}", {**bad, "Content-Type": "application/json"}),
            ("DELETE", "/api/cookie-profiles/0", None, bad),
        ):
            with self.subTest(method=method):
                status, _, payload = _request(
                    self.port, method, target, body=body, headers=headers
                )
                self.assertEqual(status, 403)
                if method == "HEAD":
                    self.assertEqual(payload, b"")

    def test_wrong_port_in_host_is_rejected(self):
        status, _, _ = _request(
            self.port, "GET", "/api/health",
            headers={"Host": f"127.0.0.1:{self.port + 1}"},
        )
        self.assertEqual(status, 403)

    def test_http10_without_host_is_accepted(self):
        raw = b"GET /api/health HTTP/1.0\r\n\r\n"
        response = _raw_request(self.port, raw)
        self.assertIn(b" 200 ", response.split(b"\r\n", 1)[0])

    def test_only_exact_loopback_origins_get_cors_header(self):
        status, headers, _ = _request(
            self.port, "GET", "/api/health",
            headers={"Origin": f"http://127.0.0.1:{self.port}"},
        )
        self.assertEqual(status, 200)
        self.assertEqual(
            headers.get("access-control-allow-origin"),
            f"http://127.0.0.1:{self.port}",
        )
        status, headers, _ = _request(
            self.port, "GET", "/api/health",
            headers={"Origin": "https://evil.example"},
        )
        self.assertEqual(status, 200)
        self.assertNotIn("access-control-allow-origin", headers)

    def test_sse_has_no_wildcard_cors(self):
        with socket.create_connection(("127.0.0.1", self.port), timeout=3) as sock:
            origin = f"http://127.0.0.1:{self.port}"
            sock.sendall(
                (
                    f"GET /api/events HTTP/1.1\r\nHost: 127.0.0.1:{self.port}\r\n"
                    f"Origin: {origin}\r\nConnection: close\r\n\r\n"
                ).encode()
            )
            sock.settimeout(3)
            data = b""
            while b"\r\n\r\n" not in data:
                chunk = sock.recv(4096)
                if not chunk:
                    break
                data += chunk
        head = data.lower()
        self.assertNotIn(b"access-control-allow-origin: *", head)
        self.assertIn(f"access-control-allow-origin: {origin}".encode(), head)

    def test_create_server_refuses_non_loopback(self):
        for host in ("0.0.0.0", "192.168.1.10", "evil.example"):
            with self.subTest(host=host), self.assertRaises(ValueError):
                server_mod.create_server(host, 0)


class HealthEndpointTests(_ServerTestCase):
    """SEC-3 / build-gate: the health page must answer on any machine."""

    def test_health_skips_encoder_probe_without_runnable_ffmpeg(self):
        # No CI runner or fresh install has a runnable ffmpeg: probing with real
        # subprocess encodes raises RuntimeError ("no working H.264 encoder")
        # and used to take the whole endpoint down with a 500.
        with patch.object(
            state_mod, "is_ffmpeg_available", return_value=False
        ), patch.object(
            state_mod, "resolve_encoder",
            side_effect=AssertionError("must not probe without a runnable ffmpeg"),
        ) as detect:
            status, _, body = _request(self.port, "GET", "/api/health")
        self.assertEqual(status, 200, body)
        payload = json.loads(body or b"{}")
        self.assertFalse(payload.get("ffmpeg_available"))
        self.assertEqual(payload["encoder"], "auto")
        detect.assert_not_called()

    def test_health_reports_configured_encoder_when_detection_fails(self):
        with patch.object(state_mod, "is_ffmpeg_available", return_value=True), \
                patch.object(
                    state_mod, "resolve_encoder",
                    side_effect=RuntimeError("no working H.264 encoder"),
                ):
            status, _, body = _request(self.port, "GET", "/api/health")
        self.assertEqual(status, 200, body)
        self.assertEqual(json.loads(body or b"{}")["encoder"], "auto")


class CookieSecretExposureTests(_ServerTestCase):
    """SEC-1: detail GET is metadata-only; secrets need the guarded POST."""

    _PUBLIC = [{
        "index": 0, "name": "profile", "device_id": "DEVICE-SECRET",
        "source": "cookies.json", "keys": ["sessionid"],
        "has_session": True, "accounts": ["creator"],
    }]

    def test_detail_get_never_returns_cookies_or_device_id(self):
        with patch.object(server_mod, "cookie_profiles_public", return_value=self._PUBLIC):
            status, _, body = _request(self.port, "GET", "/api/cookie-profiles/0")
        self.assertEqual(status, 200)
        for secret in (b"DEVICE-SECRET", b"device_id", b"sessionid", b'"cookies"'):
            self.assertNotIn(secret, body)
        profile = json.loads(body)["profile"]
        self.assertEqual(set(profile), {
            "index", "name", "source", "has_session", "accounts"
        })

    def test_guarded_reveal_returns_secrets(self):
        secrets = {"cookies": {"sessionid": "SESSION-SECRET"}, "device_id": "DEV"}
        with patch.object(
            server_mod.STATE, "cookie_profile_secrets", return_value=secrets,
            create=True,
        ) as reveal:
            status, _, body = _request(
                self.port, "POST", "/api/cookie-profiles/0/reveal", body="{}",
                headers={"Content-Type": "application/json"},
            )
        self.assertEqual(status, 200)
        reveal.assert_called_once_with(0)
        payload = json.loads(body)["profile"]
        self.assertEqual(payload["cookies"]["sessionid"], "SESSION-SECRET")
        self.assertEqual(payload["device_id"], "DEV")

    def test_reveal_rejects_cross_origin(self):
        status, _, body = _request(
            self.port, "POST", "/api/cookie-profiles/0/reveal", body="{}",
            headers={
                "Content-Type": "application/json",
                "Origin": "https://evil.example",
            },
        )
        self.assertEqual(status, 403)
        self.assertNotIn(b"SESSION", body)


class SettingsValidationTests(_ServerTestCase):
    """SEC-5: strict JSON, validated URLs and paths, typed settings."""

    def setUp(self):
        super().setUp()
        self._old = dict(server_mod.STATE.settings)

    def tearDown(self):
        server_mod.STATE.settings.clear()
        server_mod.STATE.settings.update(self._old)
        super().tearDown()

    def _put(self, raw):
        return _request(
            self.port, "PUT", "/api/settings", body=raw,
            headers={"Content-Type": "application/json"},
        )

    def test_malformed_json_is_400(self):
        status, _, body = self._put("{not json")
        self.assertEqual(status, 400)
        self.assertIn(b"Malformed JSON", body)

    def test_json_array_is_400(self):
        status, _, _ = self._put("[]")
        self.assertEqual(status, 400)

    def test_invalid_webhook_is_rejected(self):
        with patch.object(server_mod, "validate_webhook_url", return_value=False):
            status, _, body = self._put(json.dumps({"webhook_url": "http://127.0.0.1/x"}))
        self.assertEqual(status, 400)
        self.assertIn(b"webhook", body)

    def test_valid_webhook_is_accepted(self):
        with patch.object(server_mod, "validate_webhook_url", return_value=True), \
                patch.object(server_mod.STATE, "save"):
            status, _, _ = self._put(json.dumps({"webhook_url": "https://hooks.test/x"}))
        self.assertEqual(status, 200)

    def test_absolute_ffmpeg_path_is_rejected(self):
        status, _, body = self._put(
            json.dumps({"ffmpeg_path": "C:\\Windows\\System32\\calc.exe"})
        )
        self.assertEqual(status, 400)
        self.assertIn(b"ffmpeg_path", body)

    def test_bare_ffmpeg_name_is_accepted(self):
        with patch.object(server_mod.STATE, "save"):
            status, _, _ = self._put(json.dumps({"ffmpeg_path": "ffmpeg"}))
        self.assertEqual(status, 200)

    def test_encoder_and_output_dir_are_validated(self):
        status, _, _ = self._put(json.dumps({"encoder": "--evil"}))
        self.assertEqual(status, 400)
        status, _, _ = self._put(json.dumps({"output_dir": "C:\\Windows\\System32"}))
        self.assertEqual(status, 400)

    def test_string_setting_wrong_type_is_400(self):
        status, _, body = self._put(json.dumps({"proxy": {"a": 1}}))
        self.assertEqual(status, 400)
        self.assertIn(b"proxy", body)

    def test_priority_is_coerced_on_patch(self):
        captured = {}

        def _update(name, data):
            captured.update(data)
            return {"username": name, **data}

        with patch.object(server_mod.STATE, "update_account", side_effect=_update):
            status, _, _ = _request(
                self.port, "PATCH", "/api/accounts/creator",
                body=json.dumps({"priority": "7", "notes": "x"}),
                headers={"Content-Type": "application/json"},
            )
        self.assertEqual(status, 200)
        self.assertEqual(captured["priority"], 7)
        self.assertIsInstance(captured["priority"], int)


class HeavyJobAndBackupTests(_ServerTestCase):
    """SEC-10 / H2 / M9: bounded pooled jobs, single-flight, atomic backup."""

    def test_optimize_is_pooled_and_single_flight(self):
        video = self.folder / "TK_pool.mp4"
        video.write_bytes(b"mp4")
        gate = threading.Event()

        def _work(path):
            gate.wait(5)
            return True

        try:
            with patch.object(server_mod.STATE, "optimize_recording", side_effect=_work):
                body = json.dumps({"path": str(video)})
                headers = {"Content-Type": "application/json"}
                status, _, payload = _request(
                    self.port, "POST", "/api/recordings/optimize",
                    body=body, headers=headers,
                )
                self.assertEqual(status, 202)
                token = json.loads(payload)["job"]
                status, _, again = _request(
                    self.port, "POST", "/api/recordings/optimize",
                    body=body, headers=headers,
                )
                self.assertEqual(status, 202)
                self.assertEqual(json.loads(again)["job"], token)
                status, _, polled = _request(
                    self.port, "GET", f"/api/heavy-job?id={token}"
                )
                self.assertEqual(status, 200)
                self.assertIn(json.loads(polled)["job"]["status"], ("queued", "running"))
            gate.set()
            deadline = time.monotonic() + 8
            done = False
            while time.monotonic() < deadline:
                _, _, polled = _request(self.port, "GET", f"/api/heavy-job?id={token}")
                if json.loads(polled)["job"]["status"] == "done":
                    done = True
                    break
                time.sleep(0.05)
            self.assertTrue(done)
        finally:
            gate.set()

    def test_active_recording_blocks_delete_and_optimize(self):
        video = self.folder / "TK_active.mp4"
        video.write_bytes(b"mp4")
        with patch.object(
            server_mod.STATE, "active_recording_paths", return_value={video},
            create=True,
        ):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/delete",
                body=json.dumps({"path": str(video)}),
                headers={"Content-Type": "application/json"},
            )
            self.assertEqual(status, 409)
            status, _, _ = _request(
                self.port, "POST", "/api/recordings/optimize",
                body=json.dumps({"path": str(video)}),
                headers={"Content-Type": "application/json"},
            )
            self.assertEqual(status, 409)
        self.assertTrue(video.exists())

    def test_backup_failure_does_not_leak_or_truncate(self):
        with patch.object(
            server_mod.STATE, "atomic_backup",
            side_effect=RuntimeError("secret path /home/alice"), create=True,
        ):
            status, _, body = _request(
                self.port, "POST", "/api/backup", body="{}",
                headers={"Content-Type": "application/json"},
            )
        self.assertEqual(status, 500)
        self.assertNotIn(b"secret", body)
        self.assertNotIn(b"alice", body)

    def test_backup_success_returns_path_and_metadata(self):
        with patch.object(
            server_mod.STATE, "atomic_backup", return_value={"bytes": 12},
            create=True,
        ) as atomic:
            status, _, body = _request(
                self.port, "POST", "/api/backup", body="{}",
                headers={"Content-Type": "application/json"},
            )
        self.assertEqual(status, 200)
        data = json.loads(body)
        self.assertTrue(data["path"].endswith("tiktok-recorder-backup.json"))
        self.assertEqual(data["bytes"], 12)
        self.assertEqual(atomic.call_count, 1)

    def test_trim_job_response_is_a_snapshot(self):
        original = {"id": "job-1", "status": "done"}
        job = MagicMock()
        job.public.return_value = original
        with patch.object(server_mod.JOBS, "get", return_value=job):
            status, _, body = _request(self.port, "GET", "/api/video/job?id=job-1")
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(body)["job"], original)
        job.public.assert_called_once_with()


class MediaGuardTests(_ServerTestCase):
    """M3 / SEC-4 / SEC-9: no implicit refresh, generic errors, no symlinks."""

    def test_preview_get_never_runs_a_live_check(self):
        account = {"username": "creator", "streams": [], "live": False}
        with patch.object(server_mod.STATE, "accounts", {"creator": account}), \
                patch.object(server_mod.STATE, "check_account") as check:
            status, _, body = _request(self.port, "GET", "/api/preview/creator")
        self.assertEqual(status, 409)
        check.assert_not_called()
        self.assertNotIn(b"secret", body)

    def test_hls_variant_playlist_is_recursively_rewritten(self):
        variant = "https://pull.tiktokcdn.com/live/variant.m3u8"
        account = {
            "username": "creator",
            "streams": [{"url": "https://pull.tiktokcdn.com/live/index.m3u8", "format": "hls"}],
        }
        rewritten = "#EXTM3U\n#EXTINF:1,\n/proxied-segment.ts\n"
        with patch.object(server_mod.STATE, "accounts", {"creator": account}), \
                patch.object(server_mod.STATE, "settings", {**server_mod.STATE.settings, "proxy": ""}), \
                patch.object(server_mod, "_cookie_profile", return_value={
                    "cookies": {}, "device_id": "d"
                }), \
                patch.object(stream_mod, "_allowed", return_value=True), \
                patch.object(stream_mod, "fetch_playlist", return_value=rewritten) as fetch, \
                patch.object(stream_mod, "pipe_asset") as pipe:
            target = quote(variant, safe="")
            status, headers, body = _request(
                self.port, "GET", f"/hls/creator/asset?q=0&u={target}"
            )
        self.assertEqual(status, 200, body)
        self.assertEqual(body.decode("utf-8"), rewritten)
        self.assertIn("mpegurl", headers.get("content-type", ""))
        self.assertEqual(fetch.call_args.args[0], variant)
        pipe.assert_not_called()

    def test_hls_asset_passes_should_stop_callback(self):
        account = {
            "username": "creator",
            "streams": [{"url": "https://cdn.tiktok.com/a.ts", "format": "hls"}],
        }
        with patch.object(server_mod.STATE, "accounts", {"creator": account}), \
                patch.object(server_mod, "_cookie_profile", return_value={
                    "cookies": {}, "device_id": "d"
                }), \
                patch.object(stream_mod, "pipe_asset") as pipe:
            status, _, _ = _request(
                self.port, "GET",
                "/hls/creator/asset?u=" + quote("https://cdn.tiktok.com/a.ts", safe=""),
            )
        self.assertEqual(status, 200)
        self.assertTrue(callable(pipe.call_args.kwargs.get("should_stop")))

    def test_playlist_error_is_generic(self):
        account = {
            "username": "creator",
            "streams": [{"url": "https://cdn.tiktok.com/p.m3u8", "format": "hls"}],
        }
        with patch.object(server_mod.STATE, "accounts", {"creator": account}), \
                patch.object(server_mod, "_cookie_profile", return_value={
                    "cookies": {}, "device_id": "d"
                }), \
                patch.object(
                    stream_mod, "fetch_playlist",
                    side_effect=RuntimeError("secret-token-in-url"),
                ):
            status, _, body = _request(
                self.port, "GET", "/hls/creator/playlist.m3u8"
            )
        self.assertEqual(status, 502)
        self.assertNotIn(b"secret-token", body)
        self.assertIn(b"Playlist unavailable", body)

    def test_thumb_symlink_is_not_served(self):
        video = self.folder / "TK_symlink.mp4"
        video.write_bytes(b"mp4")
        secret = self.folder.parent / "secret-outside.txt"
        secret.write_text("secret", encoding="utf-8")
        thumb = video.with_suffix(".jpg")
        try:
            os.symlink(secret, thumb)
        except (OSError, NotImplementedError):
            self.skipTest("symlinks require elevated privileges on this platform")
            return
        try:
            status, _, body = _request(
                self.port, "GET", "/api/recordings/thumb?path=" + quote(str(video))
            )
            self.assertEqual(status, 404)
            self.assertNotIn(b"secret", body)
        finally:
            thumb.unlink(missing_ok=True)
            secret.unlink(missing_ok=True)


class SseSubscriberCapTests(unittest.TestCase):
    """L1: subscriber cap returns an explicit rejection."""

    def test_overflow_is_rejected(self):
        handler = server_mod.Handler.__new__(server_mod.Handler)
        with patch.object(server_mod, "_SSE_CONNECTIONS", 0), \
                patch.object(server_mod, "SSE_MAX_CONNECTIONS", 0), \
                patch.object(server_mod.Handler, "_error") as error:
            handler._events()
        error.assert_called_once_with("Too many event subscribers", 429)


if __name__ == "__main__":
    unittest.main()
