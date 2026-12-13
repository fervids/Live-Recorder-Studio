"""Phase-2 regressions for server hardening and correctness findings.

Only this test module is added; production changes are confined to
``gui.webapp.server``.
"""
from __future__ import annotations

import http.client
import json
import math
import os
import socket
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

from tests._path import *  # noqa: F401,F403
from gui.webapp import server as server_mod
from gui.webapp import stream as stream_mod
from gui.webapp.state import STATE


def _request(port, method, target, body=None, headers=None, timeout=5):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    conn.request(method, target, body=body, headers=headers or {})
    res = conn.getresponse()
    payload = res.read()
    result = (res.status, dict((k.lower(), v) for k, v in res.getheaders()), payload)
    conn.close()
    return result


def _json_headers():
    return {"Content-Type": "application/json"}


def _raw_response(port, payload: bytes, timeout=3) -> bytes:
    chunks = []
    with socket.create_connection(("127.0.0.1", port), timeout=timeout) as sock:
        sock.sendall(payload)
        try:
            sock.shutdown(socket.SHUT_WR)
        except OSError:
            pass
        sock.settimeout(timeout)
        while True:
            try:
                chunk = sock.recv(65536)
            except (TimeoutError, socket.timeout):
                break
            if not chunk:
                break
            chunks.append(chunk)
            if b"\r\n\r\n" in b"".join(chunks) and len(chunks) > 1:
                # Enough to inspect status in these Connection: close tests.
                break
    return b"".join(chunks)


def _status(response: bytes) -> int:
    first = response.split(b"\r\n", 1)[0]
    try:
        return int(first.split(b" ", 2)[1])
    except (IndexError, ValueError):
        raise AssertionError(f"No HTTP status in response: {response[:300]!r}")


def _symlink(link: Path, target: Path):
    try:
        os.symlink(target, link)
    except (OSError, NotImplementedError) as exc:
        raise unittest.SkipTest(f"symlinks unavailable: {exc}")


class _ServerTestCase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.folder = Path(self.tmp.name)
        self._old_output = STATE.settings["output_dir"]
        STATE.settings["output_dir"] = str(self.folder)
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)

    def tearDown(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        STATE.settings["output_dir"] = self._old_output
        self.tmp.cleanup()


class CookieImportProjectionTests(_ServerTestCase):
    SECRETS = {
        "sessionid": "SESSION-SECRET",
        "sessionid_ss": "SESSION-SS-SECRET",
        "tt_csrf_token": "CSRF-SECRET",
    }

    def _helper(self, *, active=True, read=None, start=None):
        helper = MagicMock()
        helper.active = active
        helper.read.return_value = read or {}
        if read is not None and isinstance(read, Exception):
            helper.read.side_effect = read
            helper.read.return_value = None
        if start is not None:
            if isinstance(start, Exception):
                helper.start.side_effect = start
            else:
                helper.start.return_value = start
        return helper

    def _assert_safe_cookie_response(self, payload: bytes, *, allow_start=False):
        text = payload.decode("utf-8")
        data = json.loads(text)
        allowed = {"active", "logged_in", "count", "error"}
        if allow_start:
            allowed.update({"port", "url"})
        self.assertTrue(set(data).issubset(allowed), data)
        self.assertNotIn("cookies", data)
        for secret in self.SECRETS.values():
            self.assertNotIn(secret, text)
        return data

    def test_status_inactive_and_active_never_spread_raw_cookies(self):
        inactive = self._helper(active=False, read={"cookies": self.SECRETS})
        with patch.object(server_mod, "_COOKIE_IMPORT", inactive):
            status, _, body = _request(self.port, "GET", "/api/cookie-import/status")
        self.assertEqual(status, 200)
        data = self._assert_safe_cookie_response(body)
        self.assertEqual(data, {"active": False, "logged_in": False, "count": 0})

        active = self._helper(
            active=True,
            read={
                "cookies": self.SECRETS,
                "count": len(self.SECRETS),
                "logged_in": True,
                "unrelated": "drop me",
            },
        )
        with patch.object(server_mod, "_COOKIE_IMPORT", active):
            status, _, body = _request(self.port, "GET", "/api/cookie-import/status")
        self.assertEqual(status, 200)
        data = self._assert_safe_cookie_response(body)
        self.assertEqual(
            data, {"active": True, "logged_in": True, "count": len(self.SECRETS)}
        )

    def test_status_read_error_is_safe_optional_error(self):
        helper = self._helper(active=True, read=RuntimeError("reader failed"))
        with patch.object(server_mod, "_COOKIE_IMPORT", helper):
            status, _, body = _request(self.port, "GET", "/api/cookie-import/status")
        self.assertEqual(status, 200)
        data = self._assert_safe_cookie_response(body)
        self.assertEqual(data["active"], True)
        self.assertEqual(data["logged_in"], False)
        self.assertEqual(data["count"], 0)
        self.assertIn("error", data)

    def test_start_active_and_inactive_return_only_safe_projection(self):
        active = self._helper(
            active=True,
            read={"cookies": self.SECRETS, "count": 3, "logged_in": True},
        )
        with patch.object(server_mod, "_COOKIE_IMPORT", active):
            status, _, body = _request(
                self.port, "POST", "/api/cookie-import/start", body="{}",
                headers=_json_headers(),
            )
        self.assertEqual(status, 200)
        data = self._assert_safe_cookie_response(body, allow_start=True)
        self.assertEqual(data["count"], 3)
        self.assertTrue(data["logged_in"])

        inactive = self._helper(
            active=False,
            start={
                "port": 9222,
                "url": "https://www.tiktok.com/login",
                "cookies": self.SECRETS,
                "unrelated": "drop",
            },
        )
        with patch.object(server_mod, "_COOKIE_IMPORT", inactive):
            status, _, body = _request(
                self.port, "POST", "/api/cookie-import/start", body="{}",
                headers=_json_headers(),
            )
        self.assertEqual(status, 200)
        data = self._assert_safe_cookie_response(body, allow_start=True)
        self.assertEqual(data["port"], 9222)
        self.assertEqual(data["url"], "https://www.tiktok.com/login")
        self.assertFalse(data["logged_in"])
        self.assertEqual(data["count"], 0)

    def test_finish_still_uses_internal_raw_cookies(self):
        helper = self._helper(
            active=True,
            read={
                "cookies": self.SECRETS,
                "count": len(self.SECRETS),
                "logged_in": True,
            },
        )
        profiles = [{"index": 0, "name": "Imported"}]
        add_profile = MagicMock(return_value=profiles)
        assign = MagicMock(return_value=3)
        with patch.object(server_mod, "_COOKIE_IMPORT", helper), \
                patch.object(server_mod, "add_cookie_profile", add_profile), \
                patch.object(STATE, "assign_cookie_profile_to_all", assign, create=True):
            status, _, body = _request(
                self.port, "POST", "/api/cookie-import/finish",
                body=json.dumps({"name": "Imported"}), headers=_json_headers(),
            )
        self.assertEqual(status, 200, body)
        add_profile.assert_called_once_with("Imported", self.SECRETS)
        assign.assert_called_once_with(0)
        helper.stop.assert_called_once_with()


class KeepAliveBodyTests(_ServerTestCase):
    def test_two_different_posts_on_one_persistent_connection(self):
        add_account = MagicMock(return_value=None)
        with patch.object(STATE, "add_account", add_account):
            conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
            for username in ("firstUser", "secondUser"):
                conn.request(
                    "POST", "/api/accounts", body=json.dumps({"username": username}),
                    headers=_json_headers(),
                )
                res = conn.getresponse()
                res.read()
                self.assertEqual(res.status, 400)
            conn.close()
        self.assertEqual(
            [call.args[0] for call in add_account.call_args_list],
            ["firstUser", "secondUser"],
        )

    def test_empty_post_then_body_post_on_one_persistent_connection(self):
        add_account = MagicMock(return_value=None)
        with patch.object(STATE, "add_account", add_account):
            conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
            conn.request("POST", "/api/accounts", body=b"", headers=_json_headers())
            res = conn.getresponse()
            first_body = res.read()
            self.assertEqual(res.status, 400, first_body)
            conn.request(
                "POST", "/api/accounts", body=json.dumps({"username": "afterEmpty"}),
                headers=_json_headers(),
            )
            res = conn.getresponse()
            res.read()
            conn.close()
        self.assertEqual(
            [call.args[0] for call in add_account.call_args_list],
            ["", "afterEmpty"],
        )

    def test_guard_and_body_share_one_cached_body_within_request(self):
        handler = server_mod.Handler.__new__(server_mod.Handler)
        handler._cached_body = b'{"x": 1}'
        handler.headers = {}
        self.assertEqual(handler._read_body_bytes(), b'{"x": 1}')
        self.assertEqual(handler._body(), {"x": 1})


class HostValidationTests(_ServerTestCase):
    def _host_header(self):
        return f"127.0.0.1:{self.port}".encode()

    def test_http11_requires_valid_host_and_rejects_at_sign(self):
        host = self._host_header()
        missing = b"GET /api/health HTTP/1.1\r\nConnection: close\r\n\r\n"
        self.assertEqual(_status(_raw_response(self.port, missing)), 400)

        for bad_host in (
            b"evil@127.0.0.1:" + str(self.port).encode(),
            b"127.0.0.1:" + str(self.port).encode() + b"@evil",
            b"evil@127.0.0.1",
            b"127.0.0.1:1",
            b"evil.example",
            b"",
        ):
            with self.subTest(host=bad_host):
                payload = (
                    b"GET /api/health HTTP/1.1\r\nHost: " + bad_host +
                    b"\r\nConnection: close\r\n\r\n"
                )
                self.assertIn(_status(_raw_response(self.port, payload)), (400, 403))

        good = (
            b"GET /api/health HTTP/1.1\r\nHost: " + host +
            b"\r\nConnection: close\r\n\r\n"
        )
        self.assertEqual(_status(_raw_response(self.port, good)), 200)

    def test_http10_missing_host_allowed_but_present_host_is_validated(self):
        missing = b"GET /api/health HTTP/1.0\r\nConnection: close\r\n\r\n"
        self.assertEqual(_status(_raw_response(self.port, missing)), 200)

        valid = (
            b"GET /api/health HTTP/1.0\r\nHost: " + self._host_header() +
            b"\r\nConnection: close\r\n\r\n"
        )
        self.assertEqual(_status(_raw_response(self.port, valid)), 200)

        for bad_host in (b"evil@127.0.0.1", b"evil.example", b"127.0.0.1:1", b""):
            with self.subTest(host=bad_host):
                payload = (
                    b"GET /api/health HTTP/1.0\r\nHost: " + bad_host +
                    b"\r\nConnection: close\r\n\r\n"
                )
                self.assertIn(_status(_raw_response(self.port, payload)), (400, 403))


class ContentLengthAndJsonTests(_ServerTestCase):
    def _post_length_header(self, length_value=None, extra_headers=b"", body=b""):
        length = b"" if length_value is None else b"Content-Length: " + length_value + b"\r\n"
        payload = (
            b"POST /api/stop-all HTTP/1.1\r\n" +
            b"Host: 127.0.0.1:" + str(self.port).encode() + b"\r\n" +
            b"Content-Type: application/json\r\n" +
            length + extra_headers + b"Connection: close\r\n\r\n" + body
        )
        return _raw_response(self.port, payload)

    def test_rejects_non_digit_duplicate_empty_overflow_and_oversized(self):
        invalid = (
            b"1_0", b"+1", b"-1", b"junk", b"1.0", b"1x", b"x1",
            b"", b" ", b"999999999999999999999999999999999999999999",
        )
        for value in invalid:
            with self.subTest(value=value):
                self.assertIn(_status(self._post_length_header(value)), (400, 413))
        for value in (b"0x1", b"1e1", b"\xef\xbc\x91"):
            self.assertEqual(_status(self._post_length_header(value)), 400)

        # A truly duplicated pair, including duplicated equal values.
        payload = (
            b"POST /api/stop-all HTTP/1.1\r\n" +
            b"Host: 127.0.0.1:" + str(self.port).encode() + b"\r\n" +
            b"Content-Length: 0\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
        )
        self.assertEqual(_status(_raw_response(self.port, payload)), 400)

        oversized = str(server_mod.MAX_BODY_BYTES + 1).encode()
        self.assertEqual(_status(self._post_length_header(oversized)), 413)
        huge_oversized = b"9" * 5000
        self.assertEqual(_status(self._post_length_header(huge_oversized)), 413)

    def test_missing_content_length_is_empty_body_and_zero_is_valid(self):
        payload = (
            b"POST /api/stop-all HTTP/1.1\r\n" +
            b"Host: 127.0.0.1:" + str(self.port).encode() + b"\r\n" +
            b"Connection: close\r\n\r\n"
        )
        self.assertEqual(_status(_raw_response(self.port, payload)), 200)
        self.assertEqual(_status(self._post_length_header(b"0", body=b"")), 200)

    def test_chunked_is_411(self):
        payload = (
            b"POST /api/stop-all HTTP/1.1\r\n" +
            b"Host: 127.0.0.1:" + str(self.port).encode() + b"\r\n" +
            b"Transfer-Encoding: chunked\r\nConnection: close\r\n\r\n0\r\n\r\n"
        )
        self.assertEqual(_status(_raw_response(self.port, payload)), 411)

    def test_incomplete_read_is_400_and_timeout_is_408_and_closes(self):
        incomplete = (
            b"POST /api/stop-all HTTP/1.1\r\n" +
            b"Host: 127.0.0.1:" + str(self.port).encode() + b"\r\n" +
            b"Content-Length: 5\r\nConnection: close\r\n\r\nbye"
        )
        self.assertEqual(_status(_raw_response(self.port, incomplete)), 400)

        def handler_with_read(exc=None, result=b""):
            handler = server_mod.Handler.__new__(server_mod.Handler)
            handler.headers = {"Content-Length": "1"}
            handler.rfile = MagicMock()
            if exc is not None:
                handler.rfile.read.side_effect = exc
            else:
                handler.rfile.read.return_value = result
            handler.close_connection = False
            return handler

        with self.assertRaises(server_mod._RequestError) as caught:
            handler_with_read(result=b"")._read_body_bytes()
        self.assertEqual(caught.exception.code, 400)

        timed_out = handler_with_read(exc=TimeoutError("slow"))
        with self.assertRaises(server_mod._RequestError) as caught:
            timed_out._read_body_bytes()
        self.assertEqual(caught.exception.code, 408)
        self.assertTrue(timed_out.close_connection)

    def test_short_read_is_rejected_and_close_connection_set(self):
        handler = server_mod.Handler.__new__(server_mod.Handler)
        handler.headers = {"Content-Length": "3"}
        handler.rfile = MagicMock()
        handler.rfile.read.return_value = b"x"
        handler.close_connection = False
        with self.assertRaises(server_mod._RequestError) as caught:
            handler._read_body_bytes()
        self.assertEqual(caught.exception.code, 400)
        self.assertTrue(handler.close_connection)

    def test_body_rejects_non_standard_and_recursive_non_finite_json(self):
        def body_for(raw):
            handler = server_mod.Handler.__new__(server_mod.Handler)
            handler._cached_body = raw.encode("utf-8")
            return handler._body()

        rejected = (
            "NaN", "Infinity", "-Infinity",
            '{"x": NaN}', '{"x": Infinity}', '{"x": -Infinity}',
            '{"x": [1, {"y": NaN}]}',
            '{"x": [1, {"y": Infinity}]}',
            '{"x": [1, {"y": -Infinity}]}',
            '{"x": 1e999}', '{"x": [1e999]}', '{"x": {"y": 1e999}}',
            '{oops',
        )
        for raw in rejected:
            with self.subTest(raw=raw):
                with self.assertRaises(server_mod._RequestError) as caught:
                    body_for(raw)
                self.assertEqual(caught.exception.code, 400)
        self.assertEqual(body_for('{"x": [1, {"y": 1.25}]}'), {"x": [1, {"y": 1.25}]})

    def test_body_requires_object_and_json_decode_error_is_400(self):
        handler = server_mod.Handler.__new__(server_mod.Handler)
        handler._cached_body = b"[1]"
        with self.assertRaises(server_mod._RequestError) as caught:
            handler._body()
        self.assertEqual(caught.exception.code, 400)
        self.assertIn("object", caught.exception.message)


class ActiveRecordingSafetyTests(_ServerTestCase):
    def test_active_recording_paths_fails_closed_but_keeps_good_entries(self):
        with patch.object(STATE, "active_recording_paths", None, create=True):
            with self.assertRaises(server_mod._RequestError) as caught:
                server_mod._active_recording_paths()
        self.assertEqual(caught.exception.code, 503)

        with patch.object(
            STATE, "active_recording_paths", side_effect=RuntimeError("broken"),
            create=True,
        ):
            with self.assertRaises(server_mod._RequestError) as caught:
                server_mod._active_recording_paths()
        self.assertEqual(caught.exception.code, 503)

        good = self.folder / "good.mp4"
        with patch.object(
            STATE, "active_recording_paths",
            return_value=["\x00", good, "\x00bad"], create=True,
        ):
            active = server_mod._active_recording_paths()
        self.assertIn(good.resolve(), active)

    def test_delete_rechecks_immediately_before_unlink(self):
        video = self.folder / "TK_active_recheck.mp4"
        video.write_bytes(b"video")
        checks = MagicMock(side_effect=[False, True])
        with patch.object(server_mod, "_is_active", checks):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/delete",
                body=json.dumps({"path": str(video)}), headers=_json_headers(),
            )
        self.assertEqual(status, 409, body)
        self.assertTrue(video.exists())
        self.assertEqual(checks.call_count, 2)

    def test_delete_unlink_oserror_queues_pending_delete(self):
        # A permanently failing unlink no longer surfaces as an opaque 503:
        # the delete is queued, the recording is hidden via its marker, and
        # the background reaper finishes it once the lock clears.
        from gui.webapp import state as state_mod

        video = self.folder / "TK_unlink_error.mp4"
        video.write_bytes(b"video")
        with patch.object(server_mod, "_is_active", return_value=False), \
                patch.object(server_mod, "_DELETE_SYNC_TIMEOUT_S", 0.3), \
                patch.object(Path, "unlink", side_effect=OSError("locked")):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/delete",
                body=json.dumps({"path": str(video)}), headers=_json_headers(),
            )
            self.assertEqual(status, 200, body)
            payload = json.loads(body)
            self.assertTrue(payload.get("pending"), payload)
            self.assertTrue(video.exists())
            self.assertTrue(state_mod.pending_delete_marker(video).exists())

    def test_delete_retries_transient_unlink_lock(self):
        # Regression: a still-draining range stream (paused thumbnail load)
        # holds the file open and unlink() fails with WinError 32; the
        # delete used to 503 until the user retried manually a few times.
        video = self.folder / "TK_transient_lock.mp4"
        video.write_bytes(b"video")
        real_unlink = Path.unlink
        calls = {"n": 0}

        def flaky_lock(self_path, *args, **kwargs):
            calls["n"] += 1
            if calls["n"] <= 2:
                raise PermissionError(32, "file in use by another process")
            return real_unlink(self_path, *args, **kwargs)

        with patch.object(server_mod, "_is_active", return_value=False), \
                patch.object(Path, "unlink", flaky_lock):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/delete",
                body=json.dumps({"path": str(video)}), headers=_json_headers(),
            )
        self.assertEqual(status, 200, body)
        self.assertFalse(video.exists())
        self.assertGreaterEqual(calls["n"], 3)

    def test_delete_unlink_lock_queues_pending_instead_of_503(self):
        # After the sync budget the delete queues as pending (200) instead
        # of failing: the file stays until the lock clears, and the marker
        # hides it from listings meanwhile.
        from gui.webapp import state as state_mod

        video = self.folder / "TK_permanent_lock.mp4"
        video.write_bytes(b"video")
        with patch.object(server_mod, "_is_active", return_value=False), \
                patch.object(server_mod, "_DELETE_SYNC_TIMEOUT_S", 0.3), \
                patch.object(Path, "unlink",
                             side_effect=PermissionError(32, "still in use")):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/delete",
                body=json.dumps({"path": str(video)}), headers=_json_headers(),
            )
            self.assertEqual(status, 200, body)
            payload = json.loads(body)
            self.assertTrue(payload.get("pending"), payload)
            self.assertTrue(video.exists())
            self.assertTrue(state_mod.pending_delete_marker(video).exists())

    def test_delete_removes_only_owned_sidecars(self):
        def make_video(name, sidecar_text=None, *, thumb=True):
            video = self.folder / name
            video.write_bytes(b"video")
            sidecar = video.with_suffix(".json")
            if sidecar_text is not None:
                if isinstance(sidecar_text, bytes):
                    sidecar.write_bytes(sidecar_text)
                else:
                    sidecar.write_text(sidecar_text, encoding="utf-8")
            if thumb:
                video.with_suffix(".jpg").write_bytes(b"jpg")
            return video, sidecar, video.with_suffix(".jpg")

        def delete(video):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/delete",
                body=json.dumps({"path": str(video)}), headers=_json_headers(),
            )
            self.assertEqual(status, 200, body)

        owned, owned_json, owned_jpg = make_video(
            "owned.mp4", json.dumps({"file": "owned.mp4"})
        )
        delete(owned)
        self.assertFalse(owned_json.exists())
        self.assertFalse(owned_jpg.exists())

        for index, content in enumerate(
            (None, "", "not json", "[]", "{}", json.dumps({"file": "other.mp4"}))
        ):
            video, sidecar, thumb = make_video(f"unrelated{index}.mp4", content)
            delete(video)
            if content is None:
                self.assertFalse(sidecar.exists())  # no sidecar was created
            else:
                self.assertTrue(sidecar.exists(), repr(content))
                self.assertTrue(thumb.exists(), repr(content))

    def _capture_heavy(self):
        captured = {}

        def submit(key, work):
            captured["key"] = key
            captured["work"] = work
            return ({"status": "queued"}, "token", False)

        return captured, submit

    def test_work_optimize_rechecks_active(self):
        video = self.folder / "TK_opt.mp4"
        video.write_bytes(b"video")
        captured, submit = self._capture_heavy()
        active = {"value": False}
        optimize = MagicMock(return_value=True)
        with patch.object(server_mod, "_heavy_submit", side_effect=submit), \
                patch.object(server_mod, "_is_active", side_effect=lambda p: active["value"]), \
                patch.object(STATE, "optimize_recording", optimize):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/optimize",
                body=json.dumps({"path": str(video)}), headers=_json_headers(),
            )
            self.assertEqual(status, 202, body)
            active["value"] = True
            result = captured["work"]()
        self.assertEqual(result["status"], "error")
        self.assertFalse(result["ok"])
        optimize.assert_not_called()

    def test_work_repair_rechecks_active(self):
        video = self.folder / "TK_repair.mp4"
        video.write_bytes(b"video")
        captured, submit = self._capture_heavy()
        active = {"value": False}
        repair = MagicMock(return_value=True)
        with patch.object(server_mod, "_heavy_submit", side_effect=submit), \
                patch.object(server_mod, "_is_active", side_effect=lambda p: active["value"]), \
                patch.object(STATE, "repair_timestamps", repair):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/repair",
                body=json.dumps({"path": str(video)}), headers=_json_headers(),
            )
            self.assertEqual(status, 202, body)
            active["value"] = True
            result = captured["work"]()
        self.assertEqual(result["status"], "error")
        repair.assert_not_called()

    def test_work_all_checks_active_and_scans_other_recordings(self):
        active_video = self.folder / "active.mp4"
        inactive_video = self.folder / "inactive.mp4"
        bad_video = self.folder / "bad.mp4"
        for video in (active_video, inactive_video, bad_video):
            video.write_bytes(b"video")
        captured, submit = self._capture_heavy()
        optimize = MagicMock(return_value=True)
        recordings = [
            {"path": "not a path"},
            {"path": str(active_video), "faststart": False},
            {"path": str(inactive_video), "faststart": False},
            {"path": str(bad_video), "faststart": False},
        ]

        def safe_path(value, must_exist=False):
            if value == "not a path":
                raise ValueError("bad")
            return Path(value)

        def is_active(p):
            return p.name == active_video.name

        with patch.object(server_mod, "_heavy_submit", side_effect=submit), \
                patch.object(server_mod, "_is_active", side_effect=is_active), \
                patch.object(STATE, "recordings", return_value=recordings), \
                patch.object(STATE, "safe_recording_path", side_effect=safe_path), \
                patch.object(STATE, "optimize_recording", optimize):
            status, _, body = _request(
                self.port, "POST", "/api/recordings/optimize-all", body="{}",
                headers=_json_headers(),
            )
            self.assertEqual(status, 202, body)
            result = captured["work"]()
        self.assertEqual(result["status"], "error")
        self.assertIn(str(active_video), result["skipped_active"])
        called_paths = [call.args[0] for call in optimize.call_args_list]
        self.assertIn(str(inactive_video), called_paths)
        self.assertIn(str(bad_video), called_paths)
        self.assertNotIn(str(active_video), called_paths)

    def test_run_trim_rechecks_active(self):
        source = self.folder / "TK_trim.mp4"
        source.write_bytes(b"video")
        captured, submit = self._capture_heavy()
        active = {"value": False}
        jobs = MagicMock()
        with patch.object(server_mod, "JOBS", jobs), \
                patch.object(server_mod, "_heavy_submit", side_effect=submit), \
                patch.object(server_mod, "_heavy_snapshot", return_value={}), \
                patch.object(server_mod, "_is_active", side_effect=lambda p: active["value"]), \
                patch.object(server_mod, "probe_video", return_value=None):
            status, _, body = _request(
                self.port, "POST", "/api/video/trim",
                body=json.dumps({
                    "path": str(source), "start": 0, "end": 1, "name": "clip",
                }),
                headers=_json_headers(),
            )
            self.assertEqual(status, 202, body)
            active["value"] = True
            result = captured["work"]()
        self.assertEqual(result["status"], "error")
        self.assertIn("progress", result["error"])
        jobs.start.assert_not_called()


class VideoOutputPathSafetyTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.folder = Path(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def test_lexists_and_symlink_rejection_not_collision_numbering(self):
        first = self.folder / "clip.mp4"
        first.write_bytes(b"one")
        (self.folder / "clip-2.mp4").write_bytes(b"two")
        self.assertEqual(
            server_mod._video_output_path(self.folder, "clip.mp4"),
            (self.folder / "clip-3.mp4", "clip-3.mp4"),
        )

        broken_folder = self.folder / "broken"
        broken_folder.mkdir()
        _symlink(broken_folder / "clip.mp4", broken_folder / "does-not-exist")
        self.assertFalse((broken_folder / "clip.mp4").exists())  # lexists differs
        with self.assertRaises(server_mod._RequestError):
            server_mod._video_output_path(broken_folder, "clip.mp4")

    def test_sibling_json_and_jpg_symlinks_are_rejected(self):
        for suffix in (".json", ".jpg"):
            with self.subTest(suffix=suffix):
                folder = self.folder / ("case" + suffix.replace(".", ""))
                folder.mkdir()
                _symlink(folder / f"clip{suffix}", folder / "unrelated-target")
                with self.assertRaises(server_mod._RequestError):
                    server_mod._video_output_path(folder, "clip.mp4")

    def test_containment_and_no_separators(self):
        for name in ("../clip.mp4", "..\\clip.mp4", "a/b.mp4", "a\\b.mp4", "/x.mp4"):
            with self.subTest(name=name):
                with self.assertRaises(server_mod._RequestError):
                    server_mod._video_output_path(self.folder, name)
        self.assertTrue(
            (self.folder / "clip.mp4")
            .resolve(strict=False)
            .is_relative_to(self.folder.resolve())
        )

    def test_os_path_lexists_is_used(self):
        with patch.object(server_mod.os.path, "lexists", return_value=False) as lexists:
            path, _ = server_mod._video_output_path(self.folder, "clip.mp4")
            self.assertEqual(path, self.folder / "clip.mp4")
        self.assertTrue(lexists.called)


class LogScrubbingTests(unittest.TestCase):
    def test_scrub_urls_userinfo_query_fragment_and_known_secrets(self):
        secrets = {
            "sessionid": "COOKIE-SECRET-VALUE",
            "sessionid_ss": "COOKIE-SS-SECRET-VALUE",
        }
        profiles = [{
            "cookies": secrets,
            "device_id": "DEVICE-SECRET-VALUE",
        }]
        settings = {
            "proxy": "http://proxy-user:proxy-pass@proxy.local:8080/p?x=1",
            "webhook_url": "https://hooks.local/path?secret=WEBHOOK-SECRET#frag",
        }
        state = SimpleState(settings)
        value = (
            "failed https://user:password@example.com/path?token=QUERY-SECRET#frag "
            f"proxy={settings['proxy']} webhook={settings['webhook_url']} "
            f"cookie={secrets['sessionid']} ss={secrets['sessionid_ss']} "
            "device=DEVICE-SECRET-VALUE"
        )
        with patch.object(server_mod, "STATE", state), \
                patch.object(server_mod, "read_cookie_profiles", return_value=profiles):
            scrubbed = server_mod._scrub_log_text(value)
        self.assertIn("<url>", scrubbed)
        for leaked in (
            "user:password", "password", "token=QUERY-SECRET", "QUERY-SECRET",
            "#frag", "proxy-user", "proxy-pass", "secret=WEBHOOK-SECRET",
            "WEBHOOK-SECRET", "COOKIE-SECRET-VALUE", "COOKIE-SS-SECRET-VALUE",
            "DEVICE-SECRET-VALUE", settings["proxy"], settings["webhook_url"],
        ):
            self.assertNotIn(leaked, scrubbed, scrubbed)

    def test_hls_playlist_logs_type_and_scrubbed_message(self):
        handler = server_mod.Handler.__new__(server_mod.Handler)
        raw_url = "https://user:pass@example.com/list.m3u8?token=SECRET#frag"
        acc = {"username": "creator", "streams": [{"url": raw_url}]}
        log = MagicMock()
        state = SimpleState({"proxy": None})
        state.accounts = {"creator": acc}
        state.log = log
        with patch.object(server_mod, "STATE", state), \
                patch.object(server_mod, "_cookie_profile", return_value={"cookies": {}, "device_id": None}), \
                patch.object(server_mod, "read_cookie_profiles", return_value=[]), \
                patch.object(stream_mod, "fetch_playlist", side_effect=RuntimeError(f"boom {raw_url}")):
            handler._error = MagicMock()
            handler._send = MagicMock()
            handler._hls("/hls/creator/playlist.m3u8", {})
        rendered = repr(log.call_args_list)
        self.assertIn("RuntimeError", rendered)
        self.assertNotIn(raw_url, rendered)
        self.assertNotIn("user:pass", rendered)
        self.assertNotIn("token=SECRET", rendered)


class SimpleState:
    def __init__(self, settings):
        self.settings = settings
        self.accounts = {}

    def log(self, *args):
        pass


class StreamingContainmentTests(unittest.TestCase):
    def _handler(self):
        handler = server_mod.Handler.__new__(server_mod.Handler)
        handler._chunk_start = MagicMock()
        handler._chunk = MagicMock()
        handler._chunk_end = MagicMock()
        handler._error = MagicMock()
        handler.close_connection = False
        handler.command = "GET"
        return handler

    def test_stream_unexpected_exception_ends_chunks_without_error_and_scrubs(self):
        handler = self._handler()
        raw_url = "https://user:pass@example.com/live.flv?token=SECRET#frag"
        acc = {"streams": [{"url": raw_url}], "cookie_profile": None}
        log = MagicMock()
        state = SimpleState({"proxy": None})
        state.accounts = {"creator": acc}
        state.log = log
        with patch.object(server_mod, "STATE", state), \
                patch.object(server_mod, "_cookie_profile", return_value={"cookies": {}, "device_id": None}), \
                patch.object(server_mod, "read_cookie_profiles", return_value=[]), \
                patch.object(stream_mod, "pipe_flv", side_effect=RuntimeError(f"failed {raw_url}")):
            handler._stream("creator", {})  # must not rethrow
        handler._chunk_end.assert_called_once_with()
        handler._error.assert_not_called()
        handler._chunk_start.assert_called_once_with("video/x-flv")
        self.assertTrue(handler.close_connection)
        rendered = repr(log.call_args_list)
        self.assertNotIn(raw_url, rendered)
        self.assertNotIn("token=SECRET", rendered)
        self.assertNotIn("user:pass", rendered)

    def test_hls_unexpected_exception_ends_chunks_without_error(self):
        handler = self._handler()
        raw_url = "https://user:pass@example.com/a.ts?token=SECRET"
        acc = {"username": "creator", "streams": [{"url": "https://x"}]}
        log = MagicMock()
        state = SimpleState({"proxy": None})
        state.accounts = {"creator": acc}
        state.log = log
        with patch.object(server_mod, "STATE", state), \
                patch.object(server_mod, "_cookie_profile", return_value={"cookies": {}, "device_id": None}), \
                patch.object(server_mod, "read_cookie_profiles", return_value=[]), \
                patch.object(stream_mod, "pipe_asset", side_effect=RuntimeError(f"failed {raw_url}")):
            handler._hls("/hls/creator/asset", {"u": [raw_url]})
        handler._chunk_end.assert_called_once_with()
        handler._error.assert_not_called()
        self.assertTrue(handler.close_connection)
        rendered = repr(log.call_args_list)
        self.assertNotIn(raw_url, rendered)
        self.assertNotIn("token=SECRET", rendered)

    def test_events_unexpected_exception_ends_chunks_without_error(self):
        handler = self._handler()
        log = MagicMock()
        state = SimpleState({})
        state.log = log
        q = MagicMock()
        state.subscribe = MagicMock(return_value=q)
        state.unsubscribe = MagicMock()
        secret_url = "https://user:pass@example.com/events?token=SECRET#x"
        with patch.object(server_mod, "STATE", state), \
                patch.object(server_mod, "read_cookie_profiles", return_value=[]):
            handler._chunk_start.side_effect = None
            handler._chunk.side_effect = RuntimeError(f"failed {secret_url}")
            handler._events()  # must not rethrow
        handler._chunk_end.assert_called_once_with()
        handler._error.assert_not_called()
        self.assertTrue(handler.close_connection)
        state.unsubscribe.assert_called_once_with(q)
        rendered = repr(log.call_args_list)
        self.assertNotIn(secret_url, rendered)
        self.assertNotIn("token=SECRET", rendered)

    def test_events_chunk_start_failure_rethrows_before_response(self):
        handler = self._handler()
        secret_url = "https://user:pass@example.com/events?token=SECRET#x"
        state = SimpleState({})
        state.subscribe = MagicMock(return_value=MagicMock())
        state.unsubscribe = MagicMock()
        log = MagicMock()
        state.log = log
        handler._chunk_start.side_effect = RuntimeError(f"failed {secret_url}")
        with patch.object(server_mod, "STATE", state), \
                patch.object(server_mod, "read_cookie_profiles", return_value=[]):
            with self.assertRaises(RuntimeError):
                handler._events()  # nothing was written; caller may send 500
        handler._chunk_end.assert_not_called()
        handler._error.assert_not_called()
        self.assertTrue(handler.close_connection)
        state.unsubscribe.assert_called_once()
        rendered = repr(log.call_args_list)
        self.assertNotIn(secret_url, rendered)
        self.assertNotIn("token=SECRET", rendered)

    def test_chunk_end_is_guarded(self):
        handler = self._handler()
        handler._chunk_end.side_effect = RuntimeError("close failed")
        acc = {"streams": [{"url": "https://x"}]}
        state = SimpleState({"proxy": None})
        state.accounts = {"creator": acc}
        with patch.object(server_mod, "STATE", state), \
                patch.object(server_mod, "_cookie_profile", return_value={"cookies": {}, "device_id": None}), \
                patch.object(server_mod, "read_cookie_profiles", return_value=[]), \
                patch.object(stream_mod, "pipe_flv"):
            handler._stream("creator", {})
        handler._chunk_end.assert_called_once_with()
        handler._error.assert_not_called()
        self.assertTrue(handler.close_connection)


class RangeParsingTests(_ServerTestCase):
    def setUp(self):
        super().setUp()
        self.data = bytes(range(256)) * 16  # 4096 bytes
        self.video = self.folder / "range.mp4"
        self.video.write_bytes(self.data)
        from urllib.parse import quote
        self.url = "/api/recordings/file?path=" + quote(str(self.video))

    def range(self, value):
        return _request(self.port, "GET", self.url, headers={"Range": value})

    def test_bytes_unit_is_case_insensitive(self):
        for unit in ("bytes", "BYTES", "Bytes", "bYtEs"):
            status, headers, body = self.range(f"{unit}=0-3")
            self.assertEqual(status, 206)
            self.assertEqual(body, self.data[:4])
            self.assertEqual(headers["content-range"], f"bytes 0-3/{len(self.data)}")

    def test_malformed_ranges_are_ignored_not_416_on_empty_or_nonempty(self):
        malformed = (
            "", "bytes=", "bytes=-", "bytes=a-b", "bytes=1", "bytes=1-2-3",
            "bytes=+1-", "bytes=1-+2", "bytes=1_0-", "bytes=1-1_0",
            "bytes=1 -2", "bytes=1- 2", "bytes=1--2", "bytes=--1",
            "bytes=- 1", "bytes= -1", "bytes=1-2x", "bytes=x1-2",
        )
        for header in malformed:
            if not header:
                continue
            with self.subTest(header=header, size="nonempty"):
                status, _, body = self.range(header)
                self.assertEqual(status, 200)
                self.assertEqual(body, self.data)
        # Unknown units and multi-range are ignored, not errors.
        for header in ("items=0-1", "bytes=0-1,2-3", "BYTES=0-1,4-5"):
            status, _, body = self.range(header)
            self.assertEqual(status, 200)
            self.assertEqual(body, self.data)

    def test_empty_file_malformed_is_200_valid_unsatisfiable_is_416(self):
        empty = self.folder / "empty.mp4"
        empty.write_bytes(b"")
        from urllib.parse import quote
        url = "/api/recordings/file?path=" + quote(str(empty))

        def request_range(header):
            return _request(self.port, "GET", url, headers={"Range": header})[0]

        for header in ("bytes=a-b", "bytes=", "bytes=-", "items=0-1", "bytes=0-1,2-3"):
            self.assertEqual(request_range(header), 200, header)
        for header in (
            "bytes=0-", "bytes=0-0", "bytes=1-", "bytes=1-2", "bytes=2-1",
            "bytes=-1", "bytes=-0", "bytes=-99999999999999999999999999",
            "bytes=99999999999999999999999999-",
            "bytes=99999999999999999999999999-99999999999999999999999999",
            "BYTES=0-99999999999999999999999999",
        ):
            self.assertEqual(request_range(header), 416, header)

    def test_huge_values_clamp_without_overflow_or_int_on_huge_digits(self):
        huge = "9" * 5000
        size = len(self.data)
        status, headers, body = self.range(f"bytes=0-{huge}")
        self.assertEqual(status, 206)
        self.assertEqual(body, self.data)
        self.assertEqual(headers["content-range"], f"bytes 0-{size - 1}/{size}")

        status, headers, body = self.range(f"bytes=-{huge}")
        self.assertEqual(status, 206)
        self.assertEqual(body, self.data)
        self.assertEqual(headers["content-range"], f"bytes 0-{size - 1}/{size}")

        status, _, _ = self.range(f"bytes={huge}-")
        self.assertEqual(status, 416)
        status, _, _ = self.range(f"bytes={huge}-{huge}")
        self.assertEqual(status, 416)

    def test_valid_unsatisfiable_and_clamped_ranges(self):
        size = len(self.data)
        for header in (
            f"bytes={size}-", f"bytes={size}-1", f"bytes={size + 10}-",
            "bytes=5-4", "bytes=5-3", "bytes=1-0", "bytes=-0",
            "bytes=-000",
        ):
            with self.subTest(header=header):
                self.assertEqual(self.range(header)[0], 416, header)

        status, headers, body = self.range(f"bytes=0-{size + 999}")
        self.assertEqual(status, 206)
        self.assertEqual(body, self.data)
        self.assertEqual(headers["content-range"], f"bytes 0-{size - 1}/{size}")
        status, headers, body = self.range(f"bytes=-{size + 999}")
        self.assertEqual(status, 206)
        self.assertEqual(body, self.data)


class StrictNumericValidationTests(unittest.TestCase):
    INTEGER_KEY = "min_request_gap_ms"

    def validate_integer(self, value):
        data = {self.INTEGER_KEY: value}
        error = server_mod._validate_human_settings(data, {})
        return error, data

    def test_validate_human_integer_accepts_only_ints_and_exact_integer_strings(self):
        for value in (0, 1, 100, +1, -1, "0", "1", "+1", "-1", "+001", "-001"):
            error, data = self.validate_integer(value)
            # Range validation applies after integer syntax; +/-1 are syntactically
            # valid integers, although -1 is out of range for this key.
            self.assertIn(error, (None, f"{self.INTEGER_KEY} must be between 0 and 5000"))
            if error is None:
                self.assertIsInstance(data[self.INTEGER_KEY], int)

        for value in (
            True, False, 1.0, 1.9, -1.9, float("nan"), float("inf"), float("-inf"),
            "1.0", "1.9", "-1.9", "1_0", "+", "-", "", " ", "junk", "1e0",
            "NaN", "Infinity", "-Infinity", None, [], {},
        ):
            error, _ = self.validate_integer(value)
            self.assertIsInstance(error, str, value)
            self.assertTrue(error, value)

    def test_validate_human_integer_rejects_overflow_and_fraction_without_raising(self):
        for value in ("9" * 5000, 1.9, float("nan"), float("inf"), -float("inf")):
            error, _ = self.validate_integer(value)
            self.assertIsInstance(error, str)
        with self.assertRaises(server_mod._RequestError):
            # PATCH uses _strict_integer, which converts OverflowError.
            server_mod._strict_integer(1.9)

    def test_validate_human_non_integer_requires_finite_number(self):
        key = "jitter_cv"
        for value in (0, 1, -1, 1.9, -1.9, "0.1", "1", "1e0", "+1", "-1"):
            data = {key: value}
            error = server_mod._validate_human_settings(data, {})
            # jitter range is 0..2; -1 syntactically valid but out of range.
            if error is not None:
                self.assertIn("between", error)
            else:
                self.assertTrue(math.isfinite(data[key]))

        for value in (
            True, False, float("nan"), float("inf"), float("-inf"), "NaN",
            "Infinity", "-Infinity", "1e999", "junk", "", None, [], {},
        ):
            error = server_mod._validate_human_settings({key: value}, {})
            self.assertIsInstance(error, str, value)
            self.assertTrue(error, value)

    def test_coerce_setting_number_integer_no_truncation_and_strict_type(self):
        def coerce(value, integer=True):
            key = "n"
            return server_mod._coerce_setting_number(
                {key: value}, {}, key, 0, 0, None, integer
            )

        for value in (1, "1", "+1", "01", "+001"):
            self.assertEqual(coerce(value), 1)
        self.assertEqual(coerce("-1"), 0)  # clamped only after validation
        for value in (True, False, 1.0, 1.9, -1.9, float("nan"), float("inf"), float("-inf"), "1.0", "1.9", "1_0", "", "x"):
            with self.assertRaises(server_mod._RequestError, msg=value):
                coerce(value)
        with self.assertRaises(server_mod._RequestError):
            coerce("9" * 5000)

    def test_coerce_setting_number_float_finite_and_clamp_after_validation(self):
        def coerce(value, minimum=0, maximum=10):
            return server_mod._coerce_setting_number(
                {"n": value}, {}, "n", 0, minimum, maximum, False
            )

        self.assertEqual(coerce(1), 1.0)
        self.assertEqual(coerce("1.5"), 1.5)
        self.assertEqual(coerce(1.9), 1.9)
        self.assertEqual(coerce(12), 10)
        self.assertEqual(coerce(-12), 0)
        for value in (True, False, float("nan"), float("inf"), float("-inf"), "NaN", "Infinity", "-Infinity", "1e999", "junk", "", None):
            with self.assertRaises(server_mod._RequestError, msg=value):
                coerce(value)

    def test_patch_accounts_priority_strict_integer(self):
        # Conversion shape when _body is not involved.
        for value in (1, "1", "7", "+7", "07", -1, "+1", "+001"):
            converted = server_mod._strict_integer(value, message="priority must be an integer")
            self.assertIsInstance(converted, int)
        for value in (True, False, 1.9, float("inf"), float("nan"), "Infinity", "NaN", "1e999", "1.9", "1_0", "junk", "", None, [], {}, OverflowError()):
            with self.assertRaises(server_mod._RequestError) as caught:
                server_mod._strict_integer(value, message="priority must be an integer")
            self.assertEqual(caught.exception.message, "priority must be an integer")
            self.assertEqual(caught.exception.code, 400)


class PatchPriorityServerTests(_ServerTestCase):
    def _patch_priority(self, value):
        captured = {}

        def update(name, data):
            captured.update(data)
            return {"username": name, **data}

        with patch.object(STATE, "update_account", side_effect=update), \
                patch.object(STATE, "save"), patch.object(STATE, "broadcast"):
            status, _, body = _request(
                self.port, "PATCH", "/api/accounts/creator",
                body=json.dumps({"priority": value}), headers=_json_headers(),
            )
        return status, body, captured

    def test_accept_int_and_integer_string_7_and_reject_everything_else(self):
        status, body, captured = self._patch_priority(7)
        self.assertEqual(status, 200, body)
        self.assertEqual(captured["priority"], 7)
        self.assertIsInstance(captured["priority"], int)

        status, body, captured2 = self._patch_priority("7")
        self.assertEqual(status, 200, body)
        self.assertEqual(captured2["priority"], 7)

        # This is the verified legacy contract retained explicitly.
        self.assertEqual(server_mod._strict_integer("7"), 7)

    def test_reject_bool_fractional_nonfinite_malformed_and_overflow(self):
        invalid = (
            True, False, 1.9, float("inf"), float("nan"), "Infinity", "NaN",
            "1e999", "1.9", "1_0", "+1.0", "malformed", "", None, [], {},
        )
        for value in invalid:
            with self.subTest(value=value):
                status, body, _ = self._patch_priority(value)
                self.assertEqual(status, 400, body)
                # Non-finite and malformed JSON numbers are rejected by _body;
                # finite wrong types reach _strict_integer. Both are clean 400s.
                self.assertIn("error", json.loads(body))

        # ``1e999`` sent as a JSON number produces a non-finite recursive scan;
        # it is rejected before route conversion, still with a clean 400.
        raw = b'{"priority": 1e999}'
        conn_headers = _json_headers()
        # Build a raw request to prove _body rejection happens safely.
        payload = (
            b"PATCH /api/accounts/creator HTTP/1.1\r\n" +
            b"Host: 127.0.0.1:" + str(self.port).encode() + b"\r\n" +
            b"Content-Type: application/json\r\n" +
            b"Content-Length: " + str(len(raw)).encode() + b"\r\nConnection: close\r\n\r\n" + raw
        )
        self.assertEqual(_status(_raw_response(self.port, payload)), 400)


if __name__ == "__main__":
    unittest.main()
