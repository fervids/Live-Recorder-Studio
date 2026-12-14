"""Tests for the lightweight "new update available" notifier."""
import http.client
import json
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

from tests._path import *  # noqa: F401,F403
from gui.webapp import server as server_mod
from gui.webapp import updater as updater_mod
from gui.webapp.updater import UpdateManager, is_newer_version, parse_version


def _release_payload(tag="v7.7.6"):
    return {
        "tag_name": tag,
        "html_url": "https://github.com/fervids/TikTokLiveRecorderStudio/releases/tag/" + tag,
        "published_at": "2026-11-30T00:00:00Z",
        "body": "Release notes",
        "assets": [
            {
                "name": "TikTokLiveRecorder-v7.7.6-win64.zip",
                "size": 4096,
                "browser_download_url": (
                    "https://github.com/fervids/TikTokLiveRecorderStudio/releases/download/"
                    "v7.7.6/TikTokLiveRecorder-v7.7.6-win64.zip"
                ),
            }
        ],
    }


class _Response:
    def __init__(self, payload, error=None):
        self._payload = payload
        self._error = error

    def raise_for_status(self):
        if self._error:
            raise self._error

    def json(self):
        return self._payload


class VersionTests(unittest.TestCase):
    def test_parse_version(self):
        self.assertEqual(parse_version("v7.7.6"), (7, 7, 6))
        self.assertEqual(parse_version("7.7.5"), (7, 7, 5))
        self.assertIsNone(parse_version("latest"))

    def test_compare(self):
        self.assertTrue(is_newer_version("v7.7.6", "7.7.5"))
        self.assertFalse(is_newer_version("v7.7.5", "7.7.5"))
        self.assertFalse(is_newer_version("nightly", "7.7.5"))


class CheckerTests(unittest.TestCase):
    def setUp(self):
        self.manager = UpdateManager()
        patches = [
            patch.object(UpdateManager, "_save_last_check"),
            patch.object(UpdateManager, "_broadcast"),
        ]
        for item in patches:
            item.start()
            self.addCleanup(item.stop)

    def test_newer_release_is_available(self):
        with patch.object(
            updater_mod.requests, "get", return_value=_Response(_release_payload())
        ):
            status = self.manager.check("7.7.5", force=True)
        self.assertEqual(status["state"], "available")
        self.assertTrue(status["available"])
        self.assertEqual(status["latest"], "7.7.6")
        self.assertEqual(status["tag"], "v7.7.6")
        self.assertIn("/releases/tag/v7.7.6", status["url"])
        self.assertEqual(status["notes"], "Release notes")
        self.assertNotIn("asset", status)
        self.assertNotIn("progress", status)

    def test_same_version_is_up_to_date(self):
        with patch.object(
            updater_mod.requests, "get",
            return_value=_Response(_release_payload("v7.7.5")),
        ):
            status = self.manager.check("7.7.5", force=True)
        self.assertEqual(status["state"], "up_to_date")
        self.assertFalse(status["available"])

    def test_invalid_tag_is_an_error(self):
        payload = _release_payload()
        payload["tag_name"] = "nightly"
        with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
            status = self.manager.check("7.7.5", force=True)
        self.assertEqual(status["state"], "error")
        self.assertFalse(status["available"])

    def test_checks_are_throttled(self):
        with patch.object(
            updater_mod.requests, "get", return_value=_Response(_release_payload())
        ) as get:
            self.manager.check("7.7.5", force=True)
            self.manager.check("7.7.5", force=False)
        get.assert_called_once()


def _request(port, method, target, body=None, headers=None):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    conn.request(method, target, body=body, headers=headers or {})
    res = conn.getresponse()
    payload = res.read()
    conn.close()
    return res.status, json.loads(payload or b"{}")


class UpdateApiTests(unittest.TestCase):
    def setUp(self):
        self.fake = MagicMock()
        self.fake.status.return_value = {"state": "idle", "available": False}
        self.fake.start_check.return_value = {"state": "checking"}
        self._patch = patch.object(server_mod, "UPDATER", self.fake)
        self._patch.start()
        self.addCleanup(self._patch.stop)
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)
        self.addCleanup(self.httpd.server_close)
        self.addCleanup(self.httpd.shutdown)

    def test_status_and_bootstrap(self):
        code, data = _request(self.port, "GET", "/api/update/status")
        self.assertEqual(code, 200)
        self.assertEqual(data["update"]["state"], "idle")
        code, data = _request(self.port, "GET", "/api/bootstrap")
        self.assertEqual(code, 200)
        self.assertIn("update", data)

    def test_check_endpoint(self):
        code, data = _request(
            self.port, "POST", "/api/update/check", body="{}",
            headers={"Content-Type": "application/json"},
        )
        self.assertEqual(code, 200)
        self.assertEqual(data["update"]["state"], "checking")
        self.fake.start_check.assert_called_once_with(server_mod.VERSION, force=True)

    def test_install_and_restart_endpoints_are_gone(self):
        headers = {"Content-Type": "application/json"}
        for path in ("/api/update/install", "/api/update/restart"):
            code, _data = _request(self.port, "POST", path, body="{}", headers=headers)
            self.assertEqual(code, 404, path)


class UpdateUiTests(unittest.TestCase):
    def setUp(self):
        web = Path(server_mod.WEB_DIR)
        self.index = (web / "index.html").read_text(encoding="utf-8")
        self.script = (web / "app.js").read_text(encoding="utf-8")

    def test_banner_has_release_link(self):
        for marker in (
            'id="updateBanner"', 'id="updateTitle"', 'id="updateDetail"',
            'id="updateOpenBtn"', 'id="updateDismissBtn"',
            'target="_blank"', 'rel="noopener"',
        ):
            self.assertIn(marker, self.index)

    def test_script_installs_signed_update_with_release_fallback(self):
        # The banner calls the signed-update endpoint (Go build) and falls
        # back to opening the release page when the build cannot install.
        self.assertIn("New update:", self.script)
        self.assertIn('case "update_available"', self.script)
        self.assertIn("/api/update/install", self.script)
        self.assertIn("window.open", self.script)
        self.assertNotIn("/api/update/restart", self.script)
        self.assertNotIn("update_ready", self.script)
        self.assertIn("update_check_enabled:", self.script)


if __name__ == "__main__":
    unittest.main()
