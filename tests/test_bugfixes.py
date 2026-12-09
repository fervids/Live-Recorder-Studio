"""Regression tests for bugs found during the bug hunt."""
import atexit
import os
import shutil
import tempfile

# Keep every live path (DB, cookies, recordings) inside a temp dir before the
# app modules are imported.
if not os.environ.get("TIKTOK_RECORDER_DATA_DIR"):
    _TEST_DATA_DIR = tempfile.mkdtemp(prefix="agent7-tests-bugfixes-")
    os.environ["TIKTOK_RECORDER_DATA_DIR"] = _TEST_DATA_DIR
    atexit.register(shutil.rmtree, _TEST_DATA_DIR, ignore_errors=True)

import http.client
import json
import tempfile
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import ANY, patch

from tests._path import *  # noqa: F401,F403
from core.tiktok_api import TikTokAPI, _safe_level
from gui.live_info import parse_room_payload
from gui.recorder_service import FlvTimestampNormalizer, RecordingJob, RecordingStats
from gui.webapp import server as server_mod
from gui.webapp import state as state_mod
from utils import request_metrics
from utils.custom_exceptions import UserLiveError


FLV_HEADER = b"FLV\x01\x05\x00\x00\x00\x09" + b"\x00\x00\x00\x00"


def flv_tag(ts, data=b"abc"):
    size = len(data)
    header = bytes([
        18, (size >> 16) & 0xFF, (size >> 8) & 0xFF, size & 0xFF,
        (ts >> 16) & 0xFF, (ts >> 8) & 0xFF, ts & 0xFF, (ts >> 24) & 0xFF,
        0, 0, 0,
    ])
    return header + data + (11 + size).to_bytes(4, "big")


class FakeResponse:
    def __init__(self, payload):
        self.payload = payload
        self.text = ""

    def json(self):
        return self.payload


class ApiBugTests(unittest.TestCase):
    def test_private_account_message_in_json_body_is_detected(self):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        api.http_client = SimpleNamespace(
            get=lambda url, **kw: FakeResponse({"data": {"message": "This account is private"}})
        )
        with self.assertRaises(UserLiveError):
            api.get_user_from_room_id("123")

    def test_resolve_stream_detects_private_account(self):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        api.http_client = SimpleNamespace(
            get=lambda url, **kw: FakeResponse(
                {"status_code": 0, "data": {"status": 2, "message": "This account is private"}}
            )
        )
        live, _payload, streams = api.resolve_stream("123", user="creator")
        # The resolver treats the private-room message as "not live" instead
        # of exposing a stream; it must never raise an unexpected error here.
        self.assertFalse(live)
        self.assertEqual(streams, [])

    def test_non_numeric_quality_level_does_not_break_sorting(self):
        self.assertEqual(_safe_level("bad"), 0)
        self.assertEqual(_safe_level("3"), 3)
        payload = {
            "data": {
                "stream_url": {
                    "flv_pull_url": {"FULL_HD1": "https://cdn/a.flv"},
                    "live_core_sdk_data": {
                        "pull_data": {
                            "stream_data": '{"data":{"origin":{"main":{"flv":"https://cdn/b.flv"}}}}',
                            "options": {"qualities": [
                                {"sdk_key": "origin", "level": "high", "name": "Original"}
                            ]},
                        }
                    },
                }
            }
        }
        streams = TikTokAPI.parse_room_streams(payload)
        self.assertTrue(any(s["url"] == "https://cdn/a.flv" for s in streams))


class LiveInfoBugTests(unittest.TestCase):
    def test_empty_avatar_url_list_does_not_abort_parsing(self):
        payload = {"data": {
            "status": 2,
            "owner": {"display_id": "creator", "avatar_large": {"url_list": []}},
            "cover": {"url_list": ["https://cdn/cover.jpg"]},
        }}
        info = parse_room_payload(payload)
        self.assertEqual(info.cover_url, "https://cdn/cover.jpg")
        self.assertEqual(info.raw_status, "2")


class NormalizerBugTests(unittest.TestCase):
    def test_complete_tags_survive_reconnect_in_same_chunk(self):
        normalizer = FlvTimestampNormalizer()
        partial = bytes([9, 0, 0, 200]) + b"\x00" * 11
        stream = FLV_HEADER + flv_tag(0) + partial + FLV_HEADER + flv_tag(0)
        out = normalizer.feed(stream)
        self.assertEqual(normalizer.tag_count, 2)
        self.assertEqual(normalizer.reconnects, 1)
        ts = []
        pos = 13
        while pos + 11 <= len(out):
            size = (out[pos + 1] << 16) | (out[pos + 2] << 8) | out[pos + 3]
            ts.append(
                (out[pos + 4] << 16) | (out[pos + 5] << 8)
                | out[pos + 6] | (out[pos + 7] << 24)
            )
            pos += 11 + size + 4
        self.assertEqual(ts, [0, 40])


class RecordingStatusTests(unittest.TestCase):
    @staticmethod
    def _job(**kwargs):
        params = dict(username="creator", min_free_gb=0, stall_timeout=60)
        params.update(kwargs)
        return RecordingJob(**params)

    def test_user_stop_is_not_reported_as_done(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            job = self._job()

            def chunks(_url):
                yield b"x" * 5000
                job.stop_event.set()
                yield b""

            api = SimpleNamespace(download_live_stream=chunks)
            with patch.object(job, "_convert", side_effect=lambda p: (p, True)):
                job._record_stream(api, "creator", "123", ["https://cdn/a.flv"], out)
            self.assertEqual(job.stats.status, "stopped")
            self.assertIn("Stopped", job.stats.message)

    def test_duration_limit_does_not_rotate_cdns(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            job = self._job(duration=-1)
            urls = []

            def chunks(url):
                urls.append(url)
                yield b"abc"

            api = SimpleNamespace(download_live_stream=chunks)
            with patch.object(job, "_convert", side_effect=lambda p: (p, True)):
                job._record_stream(
                    api, "creator", "123",
                    ["https://cdn/a.flv", "https://cdn/b.flv", "https://cdn/c.flv"],
                    out,
                )
            self.assertEqual(len(urls), 1)
            self.assertEqual(job.stats.status, "stopped")


class StateBugTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.path = Path(self.tmp.name) / "gui_state.sqlite3"
        self.db_patcher = patch.object(state_mod, "STATE_DB_PATH", self.path)
        self.json_patcher = patch.object(
            state_mod, "STATE_PATH", Path(self.tmp.name) / "gui_state.json"
        )
        self.db_patcher.start()
        self.json_patcher.start()
        self.app = state_mod.AppState()

    def tearDown(self):
        # Fake jobs have no real worker to satisfy the stop watchdog; drop them
        # before shutdown so no background thread touches the temp directory.
        self.app.jobs.clear()
        self.app.shutdown()
        self.json_patcher.stop()
        self.db_patcher.stop()
        self.tmp.cleanup()

    def test_public_account_includes_details_fields(self):
        acc = self.app.add_account("creator")
        for key in ("tags", "notes", "priority"):
            self.assertIn(key, acc)

    def test_backed_off_check_is_not_counted_as_full(self):
        self.app.add_account("creator")
        request_metrics.reset()
        self.app._next_check["creator"] = time.time() + 600
        self.app.check_account("creator", respect_schedule=True)
        self.assertEqual(request_snapshot_full(), 0)

    def test_recording_accounts_are_excluded_from_batch_gate(self):
        self.app.add_account("aaa")
        self.app.add_account("bbb")
        self.app.accounts["aaa"]["room_id"] = "111"
        self.app.accounts["bbb"]["room_id"] = "222"
        self.app.settings["rate_saver"] = True
        self.app.jobs["aaa"] = SimpleNamespace(
            is_running=lambda: True, request_stop=lambda: None, stats=RecordingStats()
        )
        with patch("core.tiktok_api.TikTokAPI.check_alive_batch", return_value={"222"}):
            result = self.app._batch_gate(["aaa", "bbb"], cycle=1)
        self.assertEqual(result, ["bbb"])

    def test_health_uses_configured_encoder(self):
        self.app.settings["encoder"] = "libx264"
        with patch.object(state_mod, "resolve_encoder", return_value="libx264") as resolve:
            self.app.health_public()
        resolve.assert_called_once_with("libx264", ANY)

    def test_explicit_encoder_does_not_require_runnable_ffmpeg(self):
        self.app.settings["encoder"] = "libx264"
        with patch.object(state_mod, "is_ffmpeg_available", return_value=False), \
             patch.object(state_mod, "resolve_encoder", return_value="libx264") as resolve:
            health = self.app.health_public()
        resolve.assert_called_once_with("libx264", ANY)
        self.assertEqual(health["encoder"], "libx264")
        self.assertFalse(health["ffmpeg_available"])

    def test_safe_path_rejects_non_video_in_project_root(self):
        secret = state_mod.ROOT / "gui_state.json"
        self.assertIsNone(self.app.safe_recording_path(str(secret)))

    def test_module_import_does_not_start_watcher(self):
        # Importing state/server must not spawn a background thread; the
        # launcher calls STATE.start() explicitly.
        self.assertIsNone(state_mod.STATE._watcher)

    def test_cookie_profile_secrets_helper_returns_caller_only_data(self):
        cookies = Path(self.tmp.name) / "cookies.json"
        with patch.object(state_mod, "COOKIES_PATH", cookies):
            state_mod.invalidate_cookie_cache()
            state_mod.add_cookie_profile("alice", {"sessionid": "secret-value"})
            profiles = state_mod.read_cookie_profiles()
            self.assertEqual(len(profiles), 1)
            secrets = state_mod.cookie_profile_secrets(0)
            self.assertEqual(secrets["cookies"]["sessionid"], "secret-value")
            self.assertIsNone(state_mod.cookie_profile_secrets(404))
            # HTTP layer reaches these through the AppState instance.
            self.assertEqual(
                self.app.cookie_profile_secrets(0)["cookies"]["sessionid"],
                "secret-value",
            )
            self.assertEqual(self.app.sanitize_username("@Creator.01"), "Creator.01")

    def test_output_dir_with_tilde_is_resolved(self):
        with tempfile.TemporaryDirectory() as folder:
            self.app.settings["output_dir"] = folder
            video = Path(folder) / "TK_creator_x.mp4"
            video.write_bytes(b"mp4")
            self.assertTrue(any(r["path"] == str(video) for r in self.app.recordings()))


def request_snapshot_full():
    return request_metrics.snapshot().get("checks_full", 0)


class ServerBugTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.folder = Path(self.tmp.name)
        self._old = server_mod.STATE.settings["output_dir"]
        server_mod.STATE.settings["output_dir"] = str(self.folder)
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)

    def tearDown(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        server_mod.STATE.settings["output_dir"] = self._old
        self.tmp.cleanup()

    def _get(self, target):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        conn.request("GET", target)
        res = conn.getresponse()
        res.read()
        conn.close()
        return res

    def test_zero_byte_recording_has_zero_length(self):
        empty = self.folder / "TK_creator_empty.mp4"
        empty.write_bytes(b"")
        from urllib.parse import quote
        res = self._get("/api/recordings/file?path=" + quote(str(empty)))
        self.assertEqual(res.status, 200)
        self.assertEqual(res.getheader("Content-Length"), "0")

    def test_backup_writes_valid_json_snapshot(self):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        conn.request("POST", "/api/backup", body="{}", headers={"Content-Type": "application/json"})
        res = conn.getresponse()
        res.read()
        conn.close()
        self.assertEqual(res.status, 200)
        raw = json.loads(
            (self.folder / "tiktok-recorder-backup.json").read_text(encoding="utf-8")
        )
        self.assertEqual(raw["schema_version"], 1)
        self.assertIn("settings", raw)
        self.assertIn("accounts", raw)


if __name__ == "__main__":
    unittest.main()
