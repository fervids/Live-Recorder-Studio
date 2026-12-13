"""Regression tests for fix batch R3 (cookie lists, ordering, encoder, ffprobe, batch gate).

Cookie values below are sentinels only; never paste real cookie values here.
"""
import atexit
import os
import shutil
import subprocess
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

# Must be set before importing gui.webapp.state (module-level STATE).
if not os.environ.get("TIKTOK_RECORDER_DATA_DIR"):
    _TEST_DATA_DIR = tempfile.mkdtemp(prefix="r3-tests-state-")
    os.environ["TIKTOK_RECORDER_DATA_DIR"] = _TEST_DATA_DIR
    atexit.register(shutil.rmtree, _TEST_DATA_DIR, ignore_errors=True)

import json  # noqa: E402

from tests._path import *  # noqa: F401,F403,E402
from gui.webapp import state as state_mod  # noqa: E402
from utils import encoder as encoder_mod  # noqa: E402


def _list_data():
    return [
        {"name": "A", "cookies": {"sessionid": "SENTINEL_A"}},
        {"name": "B", "cookies": {"sessionid": "SENTINEL_B"}},
        {"name": "C", "cookies": {"sessionid": "SENTINEL_C"}},
    ]


class ListCookieProfileTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name) / "cookies.json"
        self.base.write_text(json.dumps(_list_data()), encoding="utf-8")
        self.patcher = patch.object(state_mod, "COOKIES_PATH", self.base)
        self.patcher.start()
        self.addCleanup(self.patcher.stop)
        state_mod.invalidate_cookie_cache()
        self.addCleanup(state_mod.invalidate_cookie_cache)

    def _pairs(self):
        return [
            (p["name"], p["cookies"].get("sessionid"))
            for p in state_mod.read_cookie_profiles()
        ]

    def test_update_list_entry_preserves_siblings(self):
        state_mod.update_cookie_profile(1, {"cookies": {"sessionid": "SENTINEL_B2"}})
        self.assertEqual(
            self._pairs(),
            [("A", "SENTINEL_A"), ("B", "SENTINEL_B2"), ("C", "SENTINEL_C")],
        )
        raw = json.loads(self.base.read_text(encoding="utf-8"))
        self.assertIsInstance(raw, list)
        self.assertEqual(len(raw), 3)

    def test_update_list_entry_name_only_preserves_cookies(self):
        state_mod.update_cookie_profile(0, {"name": "A-renamed"})
        self.assertEqual(
            self._pairs(),
            [("A-renamed", "SENTINEL_A"), ("B", "SENTINEL_B"), ("C", "SENTINEL_C")],
        )

    def test_delete_list_entry_removes_only_target(self):
        state_mod.delete_cookie_profile(1)
        self.assertEqual(
            self._pairs(), [("A", "SENTINEL_A"), ("C", "SENTINEL_C")]
        )

    def test_delete_last_list_entry_writes_empty_sentinel(self):
        state_mod.delete_cookie_profile(0)
        state_mod.delete_cookie_profile(0)
        state_mod.delete_cookie_profile(0)
        self.assertEqual(state_mod.read_cookie_profiles(), [])
        self.assertEqual(
            json.loads(self.base.read_text(encoding="utf-8")),
            {"name": "cookie-1", "cookies": {}},
        )

    def test_delete_list_entry_shifts_account_indices_by_one(self):
        folder = Path(self.tmp.name)
        with patch.object(state_mod, "STATE_DB_PATH", folder / "s.sqlite3"), \
             patch.object(state_mod, "STATE_PATH", folder / "s.json"):
            app = state_mod.AppState()
            try:
                for name, idx in (("one", 0), ("two", 1), ("three", 2)):
                    app.add_account(name)
                    app.accounts[name]["cookie_profile"] = idx
                with patch.object(state_mod, "STATE", app):
                    state_mod.delete_cookie_profile(1)  # delete B
                self.assertEqual(app.accounts["one"]["cookie_profile"], 0)
                # Pointed AT the deleted entry: existing policy -> 0.
                self.assertEqual(app.accounts["two"]["cookie_profile"], 0)
                # Pointed after it: shifts down by exactly 1.
                self.assertEqual(app.accounts["three"]["cookie_profile"], 1)
                self.assertEqual(
                    self._pairs(), [("A", "SENTINEL_A"), ("C", "SENTINEL_C")]
                )
                # Index 1 must now resolve to C's cookies, not B's.
                self.assertEqual(
                    state_mod.read_cookie_profiles()[1]["cookies"],
                    {"sessionid": "SENTINEL_C"},
                )
            finally:
                app.shutdown()

    def test_delete_in_nonbase_list_file_preserves_siblings(self):
        extra = Path(self.tmp.name) / "cookies-extra.json"
        extra.write_text(json.dumps(_list_data()), encoding="utf-8")
        self.base.write_text(
            json.dumps({"name": "base", "cookies": {"sessionid": "SENTINEL_BASE"}}),
            encoding="utf-8",
        )
        state_mod.invalidate_cookie_cache()
        # Profiles: base(0), A(1), B(2), C(3); delete B inside the list file.
        state_mod.delete_cookie_profile(2)
        self.assertEqual(
            self._pairs(),
            [("base", "SENTINEL_BASE"), ("A", "SENTINEL_A"), ("C", "SENTINEL_C")],
        )


class CookieProfileOrderingTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name) / "cookies.json"  # absent base file
        self.patcher = patch.object(state_mod, "COOKIES_PATH", self.base)
        self.patcher.start()
        self.addCleanup(self.patcher.stop)
        state_mod.invalidate_cookie_cache()
        self.addCleanup(state_mod.invalidate_cookie_cache)

    def test_add_does_not_renumber_existing_profile(self):
        state_mod.add_cookie_profile("Zulu", {"sessionid": "SENTINEL_Z"})
        zulu_index = state_mod.read_cookie_profiles()[0]["index"]
        self.assertEqual(
            state_mod.read_cookie_profiles()[zulu_index]["cookies"],
            {"sessionid": "SENTINEL_Z"},
        )
        state_mod.add_cookie_profile("Alpha", {"sessionid": "SENTINEL_A2"})
        # Simulate creation order Zulu-then-Alpha; "Alpha" sorts first by name.
        profs = state_mod.read_cookie_profiles()
        for p in profs:
            ts = time.time() - 100 if p["name"] == "Zulu" else time.time()
            os.utime(p["source"], (ts, ts))
        state_mod.invalidate_cookie_cache()
        profs = state_mod.read_cookie_profiles()
        self.assertEqual([p["name"] for p in profs], ["Zulu", "Alpha"])
        self.assertEqual(
            profs[zulu_index]["cookies"], {"sessionid": "SENTINEL_Z"}
        )

    def test_new_profile_is_last_in_public_list(self):
        state_mod.add_cookie_profile("Zulu", {"sessionid": "SENTINEL_Z"})
        profiles = state_mod.add_cookie_profile(
            "Alpha", {"sessionid": "SENTINEL_A2"}
        )
        # The guided-import finish in server.py uses len(profiles) - 1.
        self.assertEqual(profiles[-1]["name"], "Alpha")
        self.assertEqual(profiles[-1]["index"], len(profiles) - 1)


class EncoderNegativeCacheTests(unittest.TestCase):
    def setUp(self):
        encoder_mod.detect_encoder.cache_clear()
        self.addCleanup(encoder_mod.detect_encoder.cache_clear)
        self.calls = []

    def _failing_run(self, cmd, **_kw):
        self.calls.append(cmd)
        return subprocess.CompletedProcess(cmd, 1, stdout=b"", stderr=b"")

    def _detect(self):
        with self.assertRaises(RuntimeError):
            encoder_mod.detect_encoder("ffmpeg")

    def test_failure_is_not_reprobed_within_ttl(self):
        with patch.object(encoder_mod, "resolve_ffmpeg", return_value="ffmpeg"), \
             patch.object(encoder_mod.subprocess, "run", side_effect=self._failing_run):
            self._detect()
            first = len(self.calls)
            self._detect()
            self.assertEqual(first, 5)
            self.assertEqual(len(self.calls), first)

    def test_failure_reprobes_after_ttl_expiry(self):
        now = [1000.0]
        with patch.object(encoder_mod, "resolve_ffmpeg", return_value="ffmpeg"), \
             patch.object(encoder_mod.subprocess, "run", side_effect=self._failing_run), \
             patch.object(encoder_mod.time, "monotonic", side_effect=lambda: now[0]):
            self._detect()
            first = len(self.calls)
            now[0] += encoder_mod._DETECT_FAILURE_TTL_S + 1
            self._detect()
            self.assertEqual(len(self.calls), first * 2)

    def test_cache_clear_forgets_failure(self):
        with patch.object(encoder_mod, "resolve_ffmpeg", return_value="ffmpeg"), \
             patch.object(encoder_mod.subprocess, "run", side_effect=self._failing_run):
            self._detect()
            first = len(self.calls)
            encoder_mod.detect_encoder.cache_clear()
            self._detect()
            self.assertEqual(len(self.calls), first * 2)

    def test_success_still_cached(self):
        def ok_run(cmd, **_kw):
            self.calls.append(cmd)
            return subprocess.CompletedProcess(cmd, 0, stdout=b"", stderr=b"")

        with patch.object(encoder_mod, "resolve_ffmpeg", return_value="ffmpeg"), \
             patch.object(encoder_mod.subprocess, "run", side_effect=ok_run):
            self.assertEqual(encoder_mod.detect_encoder("ffmpeg"), "h264_nvenc")
            self.assertEqual(encoder_mod.detect_encoder("ffmpeg"), "h264_nvenc")
            self.assertEqual(len(self.calls), 1)


class ResolveFfprobeTests(unittest.TestCase):
    def test_recording_metadata_uses_resolved_ffprobe(self):
        captured = {}

        def run(cmd, **_kw):
            captured["argv0"] = cmd[0]
            return subprocess.CompletedProcess(
                cmd, 0,
                stdout=b'{"streams":[{"width":640,"height":360,'
                       b'"avg_frame_rate":"60/1","nb_frames":"180",'
                       b'"duration":"3.0"}],"format":{"duration":"3.0"}}',
                stderr=b"",
            )

        with patch.object(state_mod, "resolve_ffprobe",
                          return_value="C:/sentinel/ffprobe.exe"), \
             patch.object(state_mod.subprocess, "run", side_effect=run):
            meta = state_mod.AppState.recording_metadata(Path("clip.mp4"))
        self.assertEqual(captured["argv0"], "C:/sentinel/ffprobe.exe")
        self.assertEqual(meta["fps"], 60.0)
        self.assertEqual(meta["width"], 640)

    def test_unresolvable_ffprobe_keeps_zero_defaults(self):
        with patch.object(state_mod, "resolve_ffprobe", return_value=None), \
             patch.object(state_mod.subprocess, "run",
                          side_effect=AssertionError("must not probe")):
            meta = state_mod.AppState.recording_metadata(Path("clip.mp4"))
        self.assertEqual(meta["fps"], 30.0)
        self.assertEqual(meta["duration"], 0.0)

    def test_failed_probe_keeps_fps_default_30(self):
        def run(cmd, **_kw):
            return subprocess.CompletedProcess(cmd, 0, stdout=b"{}", stderr=b"")

        with patch.object(state_mod, "resolve_ffprobe",
                          return_value="C:/sentinel/ffprobe.exe"), \
             patch.object(state_mod.subprocess, "run", side_effect=run):
            meta = state_mod.AppState.recording_metadata(Path("clip.mp4"))
        self.assertEqual(meta["fps"], 30.0)


class BatchGateErrorContractTests(unittest.TestCase):
    """State-side contract for bug 5.

    The per-chunk swallow lives in core.tiktok_api.check_alive_batch
    (not owned here); once core re-raises block/unknown errors, state
    already falls back to full checks without marking accounts offline.
    This locks that contract.
    """

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        folder = Path(self.tmp.name)
        self._db = patch.object(state_mod, "STATE_DB_PATH", folder / "s.sqlite3")
        self._js = patch.object(state_mod, "STATE_PATH", folder / "s.json")
        self._db.start()
        self._js.start()
        self.addCleanup(self._db.stop)
        self.addCleanup(self._js.stop)
        self.app = state_mod.AppState()
        self.addCleanup(self.app.shutdown)

    def test_batch_gate_error_keeps_account_for_full_check(self):
        self.app.add_account("viewer")
        self.app.accounts["viewer"]["room_id"] = "888"
        self.app.settings["rate_saver"] = True

        class BlockedGate:
            def check_alive_batch(self, room_ids, chunk_size=50):
                raise RuntimeError("403 blocked")

            def close(self):
                pass

        with patch("core.tiktok_api.TikTokAPI", return_value=BlockedGate()):
            result = self.app._batch_gate(["viewer"], cycle=1)
        self.assertEqual(result, ["viewer"])
        acc = self.app.accounts["viewer"]
        self.assertFalse(acc.get("live"))
        self.assertEqual(acc.get("_offline_streak", 0), 0)


if __name__ == "__main__":
    unittest.main()
