"""Foolproof recording deletion on Windows.

Regression coverage for ``Could not delete recording``: every independent
way a recording can be held open while the user deletes it must now either
delete immediately (our own streams, via FILE_SHARE_DELETE opens plus
server-side stream release) or queue a deferred delete that hides the
recording and finishes in the background (foreign holders such as an
external player or an ffmpeg job).

Only this test module is added; production changes are confined to
``gui.webapp.server`` / ``gui.webapp.state`` / ``web/app.js``.
"""
from __future__ import annotations

import http.client
import json
import os
import socket
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch
from urllib.parse import quote

from tests._path import *  # noqa: F401,F403
from gui.webapp import server as server_mod
from gui.webapp import state as state_mod
from gui.webapp.state import STATE


def _request(port, method, target, body=None, headers=None, timeout=10):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    conn.request(method, target, body=body, headers=headers or {})
    res = conn.getresponse()
    payload = res.read()
    result = (res.status, payload)
    conn.close()
    return result


def _json_headers():
    return {"Content-Type": "application/json"}


def _delete(port, video):
    return _request(
        port, "POST", "/api/recordings/delete",
        body=json.dumps({"path": str(video)}), headers=_json_headers(),
    )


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


@unittest.skipUnless(sys.platform.startswith("win"), "Windows file-sharing semantics")
class ShareDeleteOpenTests(_ServerTestCase):
    def test_share_delete_open_allows_unlink_while_open(self):
        video = self.folder / "TK_share.mp4"
        video.write_bytes(b"video-bytes")
        with state_mod.open_read_share_delete(video) as fh:
            self.assertEqual(fh.read(5), b"video")
            # Plain open() would fail here with WinError 32.
            state_mod.unlink_with_retry(video, timeout=1.0)
            self.assertFalse(video.exists())


class BlockedStreamDeleteTests(_ServerTestCase):
    def test_delete_succeeds_while_own_stream_blocked_on_client(self):
        # The hard case from real playback: the client stops reading (paused
        # <video>), so the server thread parks in wfile.write() holding the
        # file open with no socket timeout.  Deleting must still succeed.
        video = self.folder / "TK_blocked.mp4"
        video.write_bytes(b"x" * (48 * 1024 * 1024))

        raw = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        raw.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4096)
        raw.settimeout(10)
        raw.connect(("127.0.0.1", self.port))
        target = "/api/recordings/file?path=" + quote(str(video))
        raw.sendall(
            f"GET {target} HTTP/1.1\r\nHost: 127.0.0.1:{self.port}\r\n"
            "Connection: close\r\n\r\n".encode("ascii")
        )
        try:
            # Read headers only, then stop reading: the server blocks
            # mid-body trying to deliver the rest.
            buffered = b""
            while b"\r\n\r\n" not in buffered:
                chunk = raw.recv(4096)
                if not chunk:
                    break
                buffered += chunk
            self.assertIn(b"200", buffered.splitlines()[0])
            # Give the streaming thread time to park in write().
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline:
                with server_mod._STREAM_LOCK:
                    if server_mod._STREAMS:
                        break
                time.sleep(0.02)
            time.sleep(0.5)

            status, body = _delete(self.port, video)
            self.assertEqual(status, 200, body)
            payload = json.loads(body)
            self.assertTrue(payload.get("ok"), payload)
            self.assertFalse(payload.get("pending"), payload)
            self.assertFalse(video.exists())
        finally:
            raw.close()


@unittest.skipUnless(sys.platform.startswith("win"), "Windows file-sharing semantics")
class ForeignLockDeleteTests(_ServerTestCase):
    def test_locked_by_other_program_queues_then_finishes(self):
        video = self.folder / "TK_foreign.mp4"
        video.write_bytes(b"video")
        sidecar = video.with_suffix(".json")
        sidecar.write_text(json.dumps({"file": video.name}), encoding="utf-8")
        thumb = video.with_suffix(".jpg")
        thumb.write_bytes(b"jpg")
        marker = state_mod.pending_delete_marker(video)

        # A plain open() is what VLC/Explorer/ffmpeg do: no delete sharing,
        # so unlink() cannot succeed while it is held.
        locker = video.open("rb")
        try:
            with patch.object(server_mod, "_DELETE_SYNC_TIMEOUT_S", 0.4):
                status, body = _delete(self.port, video)
            self.assertEqual(status, 200, body)
            payload = json.loads(body)
            self.assertTrue(payload.get("ok"), payload)
            self.assertTrue(payload.get("pending"), payload)

            # Gone from the user's point of view immediately...
            self.assertTrue(video.exists())  # ...but not yet off disk
            self.assertTrue(marker.exists())
            self.assertNotIn(
                str(video), {rec["path"] for rec in STATE.recordings()}
            )
            status, _ = _request(
                self.port, "GET",
                "/api/recordings/file?path=" + quote(str(video)),
            )
            self.assertEqual(status, 404)
        finally:
            locker.close()

        # Once the holder lets go, the reaper (or an explicit pass) finishes.
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline and video.exists():
            STATE.retry_pending_deletes_once()
            time.sleep(0.05)
        self.assertFalse(video.exists())
        self.assertFalse(marker.exists())
        self.assertFalse(sidecar.exists())
        self.assertFalse(thumb.exists())


class ReadonlyDeleteTests(_ServerTestCase):
    def test_delete_readonly_recording_succeeds(self):
        video = self.folder / "TK_readonly.mp4"
        video.write_bytes(b"video")
        os.chmod(video, 0o444)
        try:
            status, body = _delete(self.port, video)
            self.assertEqual(status, 200, body)
            self.assertFalse(json.loads(body).get("pending"), body)
            self.assertFalse(video.exists())
        finally:
            if video.exists():
                os.chmod(video, 0o644)


class PendingMarkerTests(_ServerTestCase):
    def test_marker_hides_recording_and_blocks_republish(self):
        video = self.folder / "TK_pending.mp4"
        video.write_bytes(b"video")
        marker = state_mod.pending_delete_marker(video)
        marker.write_text("1\n", encoding="utf-8")
        try:
            self.assertTrue(STATE.is_pending_delete(video))
            self.assertNotIn(
                str(video), {rec["path"] for rec in STATE.recordings()}
            )
            # Jobs must not start work on a recording that is being deleted.
            self.assertFalse(STATE.optimize_recording(str(video)))
            self.assertFalse(STATE.repair_timestamps(str(video)))
            self.assertFalse(STATE.build_scrub_proxy(str(video)))
            # A job that already republished the file in place must not
            # resurrect it: the pending delete discards the new copy.
            self.assertTrue(STATE._discard_if_pending_delete(video))
            self.assertFalse(video.exists())
            self.assertFalse(marker.exists())
        finally:
            for leftover in (video, marker):
                try:
                    leftover.unlink(missing_ok=True)
                except OSError:
                    pass


if __name__ == "__main__":
    unittest.main()
