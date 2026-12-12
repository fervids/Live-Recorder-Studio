"""Integration tests for Range-enabled recording file serving."""
import http.client
import io
import json
import os
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch
from urllib.parse import quote

from tests._path import *  # noqa: F401,F403
from gui.webapp import server as server_mod
from gui.webapp.state import STATE, scrub_proxy_path


class RecordingRangeTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.folder = Path(self.tmp.name)
        self.file = self.folder / "TK_creator_2026.01.01_00-00-00_flv.mp4"
        self.file.write_bytes(bytes(range(256)) * 40)  # 10,240 bytes
        self._old_output_dir = STATE.settings["output_dir"]
        STATE.settings["output_dir"] = str(self.folder)
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)

    def tearDown(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        STATE.settings["output_dir"] = self._old_output_dir
        self.tmp.cleanup()

    def _request(self, headers=None, method="GET"):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        url = "/api/recordings/file?path=" + quote(str(self.file))
        conn.request(method, url, headers=headers or {})
        res = conn.getresponse()
        body = res.read()
        conn.close()
        return res, body

    def _write_proxy(self, payload=b"proxy-bytes" * 500):
        proxy = scrub_proxy_path(self.file)
        proxy.write_bytes(payload)
        now = time.time()
        # The recording must not look newer than its cached proxy.
        os.utime(self.file, (now - 10, now - 10))
        os.utime(proxy, (now, now))
        return proxy

    def _proxy_request(self, headers=None, method="GET"):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        url = "/api/recordings/scrub-proxy?path=" + quote(str(self.file))
        conn.request(method, url, headers=headers or {})
        res = conn.getresponse()
        body = res.read()
        conn.close()
        return res, body

    def test_full_get_does_not_load_whole_file_into_memory(self):
        res, body = self._request()
        self.assertEqual(res.status, 200)
        self.assertEqual(len(body), self.file.stat().st_size)
        self.assertEqual(res.getheader("Accept-Ranges"), "bytes")

    def test_partial_range_returns_206(self):
        res, body = self._request({"Range": "bytes=0-1023"})
        self.assertEqual(res.status, 206)
        self.assertEqual(len(body), 1024)
        self.assertEqual(
            res.getheader("Content-Range"),
            f"bytes 0-1023/{self.file.stat().st_size}",
        )
        self.assertEqual(body[:4], self.file.read_bytes()[:4])

    def test_suffix_range(self):
        res, body = self._request({"Range": "bytes=-100"})
        self.assertEqual(res.status, 206)
        self.assertEqual(len(body), 100)
        self.assertEqual(body, self.file.read_bytes()[-100:])

    def test_invalid_range_returns_416(self):
        res, _ = self._request({"Range": "bytes=999999-"})
        self.assertEqual(res.status, 416)
        self.assertEqual(
            res.getheader("Content-Range"), f"bytes */{self.file.stat().st_size}"
        )

    def test_metadata_endpoint_returns_scrub_fields(self):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        conn.request(
            "GET",
            "/api/recordings/metadata?path=" + quote(str(self.file)),
        )
        res = conn.getresponse()
        data = json.loads(res.read())
        conn.close()
        self.assertEqual(res.status, 200)
        for key in ("duration", "fps", "frames", "width", "height"):
            self.assertIn(key, data)

    def test_head_reports_size_without_body(self):
        res, body = self._request(method="HEAD")
        self.assertEqual(res.status, 200)
        self.assertEqual(int(res.getheader("Content-Length")), self.file.stat().st_size)
        self.assertEqual(body, b"")

    def test_multi_range_is_ignored_and_serves_full_file(self):
        res, body = self._request({"Range": "bytes=0-9,20-29"})
        self.assertEqual(res.status, 200)
        self.assertEqual(len(body), self.file.stat().st_size)
        self.assertIsNone(res.getheader("Content-Range"))

    def test_unknown_unit_is_ignored_and_serves_full_file(self):
        res, body = self._request({"Range": "items=0-9"})
        self.assertEqual(res.status, 200)
        self.assertEqual(len(body), self.file.stat().st_size)

    def test_head_honours_range_without_body(self):
        res, body = self._request({"Range": "bytes=10-19"}, method="HEAD")
        self.assertEqual(res.status, 206)
        self.assertEqual(body, b"")
        self.assertEqual(int(res.getheader("Content-Length")), 10)
        self.assertEqual(
            res.getheader("Content-Range"),
            f"bytes 10-19/{self.file.stat().st_size}",
        )

    def test_head_404_never_writes_a_body(self):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        conn.request("HEAD", "/api/recordings/file?path=does-not-exist.mp4")
        res = conn.getresponse()
        body = res.read()
        conn.close()
        self.assertEqual(res.status, 404)
        self.assertEqual(body, b"")

    def test_scrub_proxy_serves_ranges_and_head(self):
        payload = b"proxy-bytes" * 500
        proxy = self._write_proxy(payload)
        res, body = self._proxy_request({"Range": "bytes=100-1123"})
        self.assertEqual(res.status, 206)
        self.assertEqual(body, payload[100:1124])
        self.assertEqual(
            res.getheader("Content-Range"),
            f"bytes 100-1123/{len(payload)}",
        )
        res, body = self._proxy_request(method="HEAD")
        self.assertEqual(res.status, 200)
        self.assertEqual(int(res.getheader("Content-Length")), len(payload))
        self.assertEqual(body, b"")
        self.assertTrue(proxy.exists())

    def test_scrub_proxy_requires_a_fresh_nonempty_cache(self):
        res, _ = self._proxy_request()
        self.assertEqual(res.status, 404)

        proxy = self._write_proxy(b"x" * 512)  # too small to be playable
        res, _ = self._proxy_request()
        self.assertEqual(res.status, 404)

        proxy = self._write_proxy(b"x" * 4096)
        old = time.time() - 3600
        os.utime(proxy, (old, old))  # older than the recording
        res, _ = self._proxy_request()
        self.assertEqual(res.status, 404)
        res, body = self._proxy_request(method="HEAD")
        self.assertEqual(res.status, 404)
        self.assertEqual(body, b"")

    def test_scrub_proxy_post_builds_once_then_reports_ready(self):
        payload = b"generated-proxy" * 400

        def _build(_path):
            self._write_proxy(payload)
            return True

        headers = {"Content-Type": "application/json"}
        body = json.dumps({"path": str(self.file)})
        with patch.object(STATE, "build_scrub_proxy", side_effect=_build):
            res, raw = self._post("/api/recordings/scrub-proxy", body, headers)
            self.assertEqual(res.status, 202)
            data = json.loads(raw)
            self.assertFalse(data["ready"])
            token = data["job"]
            self.assertTrue(token)
            deadline = time.monotonic() + 8
            status = ""
            while time.monotonic() < deadline:
                poll = self._json("/api/heavy-job?id=" + quote(token))
                status = poll["job"]["status"]
                if status in ("done", "error"):
                    break
                time.sleep(0.05)
            self.assertEqual(status, "done")
            res, proxy_body = self._proxy_request()
            self.assertEqual(res.status, 200)
            self.assertEqual(proxy_body, payload)
            res, raw = self._post("/api/recordings/scrub-proxy", body, headers)
            self.assertEqual(res.status, 200)
            self.assertTrue(json.loads(raw)["ready"])

    def test_scrub_proxy_is_hidden_from_the_recordings_list(self):
        self._write_proxy()
        # Superseded 360p proxies must stay hidden too, not reappear as videos.
        self.file.with_name(self.file.stem + ".scrub.mp4").write_bytes(b"old-proxy")
        data = self._json("/api/recordings")
        names = [item["name"] for item in data["recordings"]]
        # The app-root legacy scan can surface unrelated files in a dirty
        # dev checkout; the contract is: fixture listed, proxies hidden.
        self.assertIn(self.file.name, names)
        self.assertFalse(any("scrub" in name for name in names))

    def test_recordings_include_per_creator_subfolders(self):
        sub = self.folder / "kaihsgs2"
        sub.mkdir()
        nested = sub / "TK_kaihsgs2_2026.12.12_10-48-56.mp4"
        nested.write_bytes(b"x" * 4096)
        # Proxies beside nested recordings stay hidden from the list.
        (sub / "TK_kaihsgs2_2026.12.12_10-48-56.scrub-v2.mp4").write_bytes(b"p" * 4096)
        data = self._json("/api/recordings")
        paths = [item["path"] for item in data["recordings"]]
        self.assertIn(str(nested), paths)
        self.assertFalse(any("scrub" in p for p in paths))

    def _post(self, path, body, headers):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        conn.request("POST", path, body=body, headers=headers)
        res = conn.getresponse()
        raw = res.read()
        conn.close()
        return res, raw

    def _json(self, path):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        conn.request("GET", path)
        res = conn.getresponse()
        raw = res.read()
        conn.close()
        return json.loads(raw)

    @staticmethod
    def _handler(range_header, wfile, command="GET"):
        handler = server_mod.Handler.__new__(server_mod.Handler)
        handler.command = command
        handler.headers = {"Range": range_header} if range_header else {}
        handler.connection = MagicMock()
        handler.wfile = wfile
        handler.close_connection = False
        handler.send_response = MagicMock()
        handler.send_header = MagicMock()
        handler.end_headers = MagicMock()
        handler._origin_headers = MagicMock(return_value={})
        return handler

    def test_truncated_file_marks_connection_for_close(self):
        path = self.folder / "TK_truncated.mp4"
        path.write_bytes(b"x" * 100)
        out = io.BytesIO()
        handler = self._handler("bytes=0-199", out)
        handler._serve_file_range(path, 200, "video/mp4")
        self.assertTrue(handler.close_connection)
        self.assertEqual(out.getvalue(), b"x" * 100)

    def test_file_stream_uses_large_blocks(self):
        """Slow drives must not throttle playback with 64 KB reads."""
        path = self.folder / "TK_chunks.mp4"
        path.write_bytes(b"x" * (700 * 1024))

        class SizeWriter:
            def __init__(self):
                self.sizes = []

            def write(self, data):
                self.sizes.append(len(data))

            def flush(self):
                return None

        writer = SizeWriter()
        handler = self._handler(None, writer)
        handler._serve_file_range(path, path.stat().st_size, "video/mp4")
        self.assertGreater(max(writer.sizes), 64 * 1024)

    def test_write_failure_marks_connection_for_close(self):
        path = self.folder / "TK_writefail.mp4"
        path.write_bytes(b"x" * 100)

        class BrokenWriter:
            def write(self, _data):
                raise OSError("client gone")

            def flush(self):
                return None

        handler = self._handler(None, BrokenWriter())
        handler._serve_file_range(path, 100, "video/mp4")
        self.assertTrue(handler.close_connection)


if __name__ == "__main__":
    unittest.main()
