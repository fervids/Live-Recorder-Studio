"""Fast regressions for ffmpeg discovery, validation and launcher guidance.

No real ffmpeg binary or network access is used: server validation is checked
through the local loopback API, and run.bat / README.md are checked as text.
"""
import http.client
import json
import unittest
from pathlib import Path
from unittest.mock import patch

from tests._path import *  # noqa: F401,F403
from gui.webapp import server as server_mod

ROOT = Path(__file__).resolve().parents[1]


def _put_settings(port, payload):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    try:
        conn.request(
            "PUT", "/api/settings", body=json.dumps(payload),
            headers={"Content-Type": "application/json"},
        )
        res = conn.getresponse()
        return res.status, res.read()
    finally:
        conn.close()


class ServerFfmpegPathTests(unittest.TestCase):
    """SEC-5: PATH names (with or without .exe) only; no external binaries."""

    def test_bare_exe_name_is_accepted(self):
        for value in ("ffmpeg", "ffmpeg.exe", "FFMPEG.EXE"):
            with self.subTest(value=value):
                self.assertTrue(server_mod._valid_ffmpeg_path(value))

    def test_external_absolute_paths_are_rejected(self):
        for value in (
            r"C:\Windows\System32\calc.exe",
            r"C:\Windows\System32\ffmpeg.exe",
            "/usr/bin/ffmpeg",
        ):
            with self.subTest(value=value):
                self.assertFalse(server_mod._valid_ffmpeg_path(value))

    def test_path_traversal_is_still_rejected(self):
        for value in (
            r"..\..\outside\ffmpeg.exe",
            r"C:\Users\other\ffmpeg.exe\..\calc.exe",
        ):
            with self.subTest(value=value):
                self.assertFalse(server_mod._valid_ffmpeg_path(value))

    def test_settings_validation_rejects_external_path_and_accepts_bare_exe(self):
        httpd, port = server_mod.serve_background("127.0.0.1", 0)
        old = dict(server_mod.STATE.settings)
        try:
            with patch.object(server_mod.STATE, "save"):
                status, body = _put_settings(
                    port, {"ffmpeg_path": r"C:\Windows\System32\calc.exe"}
                )
            self.assertEqual(status, 400)
            self.assertIn(b"ffmpeg_path", body)
            self.assertIn(b"ffmpeg.exe", body)
            self.assertEqual(
                server_mod.STATE.settings.get("ffmpeg_path"), old.get("ffmpeg_path")
            )

            with patch.object(server_mod.STATE, "save"):
                status, _ = _put_settings(port, {"ffmpeg_path": "ffmpeg.exe"})
            self.assertEqual(status, 200)
            self.assertEqual(server_mod.STATE.settings["ffmpeg_path"], "ffmpeg.exe")
        finally:
            server_mod.STATE.settings.clear()
            server_mod.STATE.settings.update(old)
            httpd.shutdown()
            httpd.server_close()


class RunBatTests(unittest.TestCase):
    """The launcher must check paths properly and explain what to do next."""

    @classmethod
    def setUpClass(cls):
        cls.text = (ROOT / "run.bat").read_text(encoding="utf-8", errors="replace")

    def test_bare_names_use_where_and_paths_use_if_exist(self):
        text = self.text
        self.assertIn("where ffmpeg >nul 2>nul", text)
        self.assertIn('if defined FFMPEG_CFG (', text)
        self.assertIn('if defined FFMPEG_IS_PATH', text)
        self.assertIn('if exist "%FFMPEG_CFG%" set "FFMPEG_OK=1"', text)
        self.assertIn('where "%FFMPEG_CFG%" >nul 2>nul', text)

    def test_shared_helper_is_consulted_with_src_on_sys_path(self):
        text = self.text
        self.assertIn("from utils.ffmpeg import is_ffmpeg_available", text)
        self.assertIn("sys.path.insert(0, r'src')", text)
        self.assertIn("is_ffmpeg_available(sys.argv[1])", text)

    def test_missing_ffmpeg_message_is_actionable(self):
        lower = self.text.lower()
        self.assertIn("not found on path, at ffmpeg_path", lower)
        self.assertIn("raw .flv", lower)
        self.assertIn("add its bin folder to path", lower)
        self.assertIn("set ffmpeg_path in settings", lower)
        self.assertIn("https://ffmpeg.org/download.html", lower)

    def test_setup_shortcut_and_exit_codes_are_unchanged(self):
        text = self.text
        self.assertIn('if /I "%~1"=="--setup" exit /b 0', text)
        self.assertIn("exit /b %APP_RC%", text)
        self.assertIn("exit /b 1", text)


class ReadmeTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = (ROOT / "README.md").read_text(encoding="utf-8", errors="replace")
        cls.lower = cls.text.lower()

    def test_documents_discovery_order(self):
        section = self.lower.split("**ffmpeg lookup order:**", 1)[1]
        section = section.split("**preview pipeline:**", 1)[0]
        self.assertIn("`ffmpeg_path` in settings", section)
        self.assertIn("`ffmpeg` on `path`", section)
        self.assertIn("bundled or standard", section)
        # The Go resolver has no imageio-ffmpeg fallback (that was a
        # Python-only crutch); the bundle beside the exe covers it.
        self.assertNotIn("imageio-ffmpeg", section)

    def test_documents_how_to_set_ffmpeg_path(self):
        self.assertIn("settings → ffmpeg_path", self.lower)
        self.assertIn("spaces in the path are fine", self.lower)

    def test_troubleshooting_covers_winerror_2(self):
        self.assertIn("winerror 2", self.lower)
        self.assertIn('"ffmpeg was not found"', self.text)
        self.assertIn("raw `.flv`", self.text)

    def test_ffmpeg_is_not_required_to_be_on_path(self):
        self.assertIn("ffmpeg is bundled in the release zips", self.lower)


if __name__ == "__main__":
    unittest.main()
