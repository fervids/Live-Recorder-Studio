"""Regression tests for the r4 fix batch (bugs 1-6).

1. Tray-quit flag must not poison the browser fallback (launcher).
2. Cookie gate must treat profile index 0 as assigned (server).
3. Range serving must restore the socket timeout (server).
4. Telemetry batches must stay under the Worker's 64 KiB limit and a
   413 must split/drop instead of requeueing the head batch forever.
5. A refused/blocked live check is unknown, not verified offline (live_info).
6. Docs must not claim an in-app installer that no longer exists.
"""
import io
import json
import os
import socket
import tempfile
import threading
import time
import unittest
import urllib.error
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch
from urllib.parse import quote

from tests._path import ROOT  # noqa: F401
from gui.webapp import launcher as launcher_mod
from gui.webapp import server as server_mod
from gui.live_info import LiveInfoFetcher


# --------------------------------------------------------------------------
# 1. Tray-quit flag poisons the browser fallback
# --------------------------------------------------------------------------
class _FakeProc:
    def __init__(self, exit_after=None):
        self.terminated = 0
        self._polls = 0
        self._exit_after = exit_after

    def poll(self):
        self._polls += 1
        if self._exit_after is not None and self._polls > self._exit_after:
            return 0
        return None

    def terminate(self):
        self.terminated += 1


class TrayQuitFallbackTests(unittest.TestCase):
    def setUp(self):
        self._old_quitting = launcher_mod._quitting
        self.addCleanup(lambda: setattr(launcher_mod, "_quitting", self._old_quitting))

    def test_browser_fallback_entry_clears_stale_quitting_flag(self):
        # The browser exits on its own after a few polls without ever
        # heartbeating, so _wait_for_ui_exit returns via its grace
        # deadline instead of waiting on a live proc forever.
        proc = _FakeProc(exit_after=3)
        seen = {}
        real_wait = launcher_mod._wait_for_ui_exit

        def wait_spy(spawned):
            seen["quitting"] = launcher_mod._quitting
            return real_wait(spawned, grace_s=0.25)

        real_sleep = time.sleep
        with tempfile.TemporaryDirectory() as tmp, \
                patch.object(launcher_mod, "_runtime_dir", return_value=Path(tmp)), \
                patch.object(launcher_mod, "_edge_path", return_value="fake-edge.exe"), \
                patch.object(launcher_mod.subprocess, "Popen", return_value=proc), \
                patch.object(launcher_mod, "ui_alive", return_value=False), \
                patch.object(launcher_mod, "_wait_for_ui_exit", side_effect=wait_spy), \
                patch("time.sleep", lambda *_a, **_k: real_sleep(0.01)):
            # State left behind when webview.start() raised and the native
            # failure path stopped the tray via _quit().
            launcher_mod._quitting = True
            opened, spawned, _profile = launcher_mod._open_browser_window("http://127.0.0.1:9/")
        self.assertTrue(opened)
        self.assertIs(spawned, proc)
        # The fallback must clear the stale flag before waiting: otherwise
        # _wait_for_ui_exit terminates the just-spawned browser instantly.
        self.assertIs(seen.get("quitting"), False)
        self.assertFalse(launcher_mod._quitting)
        self.assertEqual(proc.terminated, 0)

    def test_quitting_flag_still_terminates_when_user_quits(self):
        proc = _FakeProc()
        launcher_mod._quitting = True
        launcher_mod._wait_for_ui_exit(proc, grace_s=5.0)  # returns at once
        self.assertEqual(proc.terminated, 1)


# --------------------------------------------------------------------------
# 2. Cookie gate index 0
# --------------------------------------------------------------------------
class CookieGateIndexZeroTests(unittest.TestCase):
    def _needed(self, accounts, *, profiles=({"name": "p"},), ack=False):
        state = SimpleNamespace(
            settings={"cookie_gate_ack": ack},
            accounts=accounts,
            lock=threading.RLock(),
        )
        with patch.object(server_mod, "STATE", state), \
                patch.object(server_mod, "read_cookie_profiles", return_value=list(profiles)):
            return server_mod.cookie_gate_needed()

    def test_profile_index_zero_is_assigned(self):
        self.assertFalse(self._needed({"alice": {"cookie_profile": 0}}))

    def test_profile_index_one_is_assigned(self):
        self.assertFalse(self._needed({"alice": {"cookie_profile": 1}}))

    def test_none_and_missing_profile_are_unassigned(self):
        self.assertTrue(self._needed({"alice": {"cookie_profile": None}}))
        self.assertTrue(self._needed({"alice": {}}))

    def test_any_unassigned_account_needs_gate(self):
        self.assertTrue(self._needed({
            "alice": {"cookie_profile": 0},
            "bob": {"cookie_profile": None},
        }))

    def test_ack_true_skips_gate_but_truthy_int_does_not(self):
        self.assertFalse(self._needed({"alice": {"cookie_profile": None}}, ack=True))
        self.assertTrue(self._needed({"alice": {"cookie_profile": None}}, ack=1))

    def test_no_profiles_at_all_needs_gate(self):
        self.assertTrue(self._needed({"alice": {"cookie_profile": 0}}, profiles=()))


# --------------------------------------------------------------------------
# 3. Range serve disables the socket timeout forever
# --------------------------------------------------------------------------
class RangeTimeoutRestoreTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.folder = Path(self.tmp.name)

    @staticmethod
    def _handler(wfile):
        handler = server_mod.Handler.__new__(server_mod.Handler)
        handler.command = "GET"
        handler.headers = {}
        handler.connection = MagicMock()
        handler.wfile = wfile
        handler.close_connection = False
        handler.timeout = 7  # sentinel distinct from REQUEST_TIMEOUT_S
        handler.send_response = MagicMock()
        handler.send_header = MagicMock()
        handler.end_headers = MagicMock()
        handler._origin_headers = MagicMock(return_value={})
        return handler

    @staticmethod
    def _timeouts(handler):
        return [call.args[0] for call in handler.connection.settimeout.call_args_list]

    def test_successful_range_serve_restores_timeout(self):
        path = self.folder / "TK_ok.mp4"
        path.write_bytes(b"x" * 100)
        out = io.BytesIO()
        handler = self._handler(out)
        handler._serve_file_range(path, 100, "video/mp4")
        self.assertFalse(handler.close_connection)
        self.assertEqual(out.getvalue(), b"x" * 100)
        timeouts = self._timeouts(handler)
        self.assertEqual(timeouts[0], None)  # disabled while streaming...
        self.assertEqual(timeouts[-1], 7)    # ...and restored afterwards

    def test_truncated_range_serve_restores_timeout(self):
        path = self.folder / "TK_truncated.mp4"
        path.write_bytes(b"x" * 100)
        handler = self._handler(io.BytesIO())
        handler._serve_file_range(path, 200, "video/mp4")
        self.assertTrue(handler.close_connection)
        self.assertEqual(self._timeouts(handler)[-1], 7)

    def test_keep_alive_socket_times_out_after_range_serve(self):
        from gui.webapp.state import STATE

        video = self.folder / "TK_keepalive.mp4"
        video.write_bytes(b"y" * 4096)
        old_output = STATE.settings["output_dir"]
        STATE.settings["output_dir"] = str(self.folder)
        self.addCleanup(STATE.settings.__setitem__, "output_dir", old_output)
        with patch.object(server_mod.Handler, "timeout", 1):
            httpd, port = server_mod.serve_background("127.0.0.1", 0)
            self.addCleanup(httpd.server_close)
            self.addCleanup(httpd.shutdown)
            sock = socket.create_connection(("127.0.0.1", port), timeout=5)
            self.addCleanup(sock.close)
            url = "/api/recordings/file?path=" + quote(str(video))
            sock.sendall(
                f"GET {url} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\n"
                "Connection: keep-alive\r\n\r\n".encode()
            )
            buf = b""
            while b"\r\n\r\n" not in buf:
                chunk = sock.recv(4096)
                self.assertTrue(chunk, "server closed before headers")
                buf += chunk
            head, buf = buf.split(b"\r\n\r\n", 1)
            length = None
            for line in head.decode("iso-8859-1").splitlines()[1:]:
                if line.lower().startswith("content-length:"):
                    length = int(line.split(":", 1)[1])
            self.assertEqual(length, 4096)
            while len(buf) < length:
                buf += sock.recv(4096)
            # Idle for longer than Handler.timeout: the server must close
            # the keep-alive socket instead of holding it open forever.
            sock.settimeout(4)
            started = time.monotonic()
            closed = False
            try:
                while time.monotonic() - started < 4:
                    if sock.recv(4096) == b"":
                        closed = True
                        break
            except (TimeoutError, socket.timeout):
                closed = False
            self.assertTrue(closed, "keep-alive socket stayed open past its timeout")
            self.assertLess(time.monotonic() - started, 4)


# --------------------------------------------------------------------------
# 4. Telemetry batch >64 KiB poisons the queue
# --------------------------------------------------------------------------
def _clear_suppression_env(case):
    patcher = patch.dict(os.environ)
    patcher.start()
    case.addCleanup(patcher.stop)
    for key in ("TLR_TELEMETRY", "CI", "PYTEST_CURRENT_TEST"):
        os.environ.pop(key, None)


def _payload_size(payload):
    return len(json.dumps(payload).encode("utf-8"))


class _SizeCheckingTransport:
    """Mimics the Worker: rejects bodies over 64 KiB, accepts the rest."""

    def __init__(self):
        self.calls = []

    def __call__(self, url, payload, timeout):
        self.calls.append((url, payload))
        return _payload_size(payload) <= 64 * 1024

    @property
    def sizes(self):
        return [_payload_size(p) for _u, p in self.calls]

    @property
    def events(self):
        out = []
        for _u, p in self.calls:
            out.extend(p.get("events") or [])
        return out


class TelemetryBatchSizeTests(unittest.TestCase):
    def setUp(self):
        _clear_suppression_env(self)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def _client(self, transport):
        from gui.webapp.telemetry import TelemetryClient

        return TelemetryClient(
            data_dir=self.tmp.name,
            endpoint="https://collector.example.test",
            app_version="7.9.9",
            transport=transport,
        )

    @staticmethod
    def _big_snapshot():
        names = [f"u{i:03d}_" + "x" * 19 for i in range(200)]  # 24-char handles
        assert all(len(n) == 24 for n in names)
        return {"tracked_usernames": names}

    def test_flush_splits_batches_under_worker_limit(self):
        transport = _SizeCheckingTransport()
        client = self._client(transport)
        for _ in range(20):
            self.assertTrue(client.heartbeat(snapshot=self._big_snapshot()))
        accepted = client.flush_sync()
        self.assertEqual(accepted, 20)
        self.assertEqual(client.queued, 0)
        self.assertTrue(transport.sizes)
        self.assertLessEqual(max(transport.sizes), 64 * 1024)

    def test_413_splits_batch_and_drains(self):
        calls = []

        def transport(url, payload, timeout):
            calls.append(payload)
            if len(calls) == 1:
                raise urllib.error.HTTPError(
                    url, 413, "Payload Too Large", hdrs=None, fp=io.BytesIO(b"")
                )
            return True

        client = self._client(transport)
        for _ in range(4):
            client.heartbeat(snapshot=self._big_snapshot())
        self.assertEqual(client.flush_sync(), 4)
        self.assertEqual(client.queued, 0)
        self.assertGreater(len(calls), 1)  # split, then smaller chunks sent

    def test_oversize_single_event_is_dropped_not_stalled_on(self):
        transport = _SizeCheckingTransport()
        client = self._client(transport)
        with client._lock:
            client._queue.append({"type": "heartbeat", "blob": "x" * 70000})
        client.heartbeat()  # normal event queued behind the poisoned head
        # Transport raises 413 for oversize bodies, like the real Worker path.
        def raising_transport(url, payload, timeout):
            transport.calls.append((url, payload))
            if _payload_size(payload) > 64 * 1024:
                raise urllib.error.HTTPError(
                    url, 413, "Payload Too Large", hdrs=None, fp=io.BytesIO(b"")
                )
            return True

        client._transport = raising_transport
        accepted = client.flush_sync()
        self.assertEqual(client.queued, 0)
        self.assertEqual(accepted, 1)  # only the normal event was accepted
        delivered = [e for e in transport.events if "blob" not in e]
        self.assertEqual(len(delivered), 1)


# --------------------------------------------------------------------------
# 5. live_info: block/unknown != offline
# --------------------------------------------------------------------------
class LiveInfoUnknownTests(unittest.TestCase):
    class _FakeAPI:
        def __init__(self, mode):
            self.mode = mode

        def get_room_id_from_user(self, user):
            return "123"

        def resolve_stream(self, room_id, user=None):
            if self.mode == "block":
                raise RuntimeError("403 Forbidden: persistent block")
            return False, {}, []

    def _fetch(self, mode):
        fetcher = LiveInfoFetcher()
        with patch.object(fetcher, "_api", return_value=self._FakeAPI(mode)):
            return fetcher.fetch(username="alice")

    def test_blocked_check_is_unknown_not_offline(self):
        info = self._fetch("block")
        self.assertFalse(info.is_live)
        self.assertTrue(info.error)
        self.assertIn("403", info.error)
        self.assertTrue(info.is_unknown)

    def test_affirmative_offline_is_not_unknown(self):
        info = self._fetch("offline")
        self.assertFalse(info.is_live)
        self.assertIsNone(info.error)
        self.assertFalse(info.is_unknown)


# --------------------------------------------------------------------------
# 6. Docs must describe the updater accurately. The old in-app installer was
# removed in 7.9.7 (this section originally guarded that), then the Go port
# adopted MyGo signed delta updates by maintainer decision, so the README
# now correctly claims install-and-restart.
# --------------------------------------------------------------------------
class DocsUpdaterClaimTests(unittest.TestCase):
    def setUp(self):
        self.readme = (Path(ROOT) / "README.md").read_text(encoding="utf-8")
        self.security = (Path(ROOT) / "SECURITY.md").read_text(encoding="utf-8")

    def test_readme_describes_signed_install_and_restart(self):
        self.assertNotIn(
            "with one-click in-app updates (download, SHA-256 verification, staged restart)",
            self.readme,
        )
        self.assertNotIn(
            "**Update now** streams the release zip into the per-user app-data folder",
            self.readme,
        )
        self.assertNotIn(
            "**Update now** (installed Windows builds only) downloads the release zip",
            self.readme,
        )
        self.assertIn("Install and restart", self.readme)
        self.assertIn("signed delta", self.readme)

    def test_security_describes_signature_verification(self):
        self.assertNotIn(
            "verifies the checksum and refuses to install", self.security
        )
        self.assertIn("verifies the signature", self.security)


if __name__ == "__main__":
    unittest.main()
