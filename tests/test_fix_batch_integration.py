"""Integration regressions applied at merge time by the parent agent.

Covers fixes that crossed fix-batch ownership boundaries:
- core.check_alive_batch must propagate unknown/blocked outcomes instead
  of flattening them to "not alive" (state._batch_gate then falls back
  to full checks).
- state.check_account must not present an is_unknown LiveInfo as offline.
- AMF encoder CQP must use qp_i/qp_p/qp_b (generic -qp is ignored by
  ffmpeg's AMF encoder).
"""
import atexit
import os
import shutil
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

if not os.environ.get("TIKTOK_RECORDER_DATA_DIR"):
    _TEST_DATA_DIR = tempfile.mkdtemp(prefix="integration-tests-state-")
    os.environ["TIKTOK_RECORDER_DATA_DIR"] = _TEST_DATA_DIR
    atexit.register(shutil.rmtree, _TEST_DATA_DIR, ignore_errors=True)

from tests._path import *  # noqa: F401,F403,E402
from core.tiktok_api import TikTokAPI  # noqa: E402
from gui.live_info import LiveInfo  # noqa: E402
from gui.webapp import state as state_mod  # noqa: E402
from utils import encoder as encoder_mod  # noqa: E402


def _bare_api(exc=None):
    api = TikTokAPI.__new__(TikTokAPI)
    api.WEBCAST_URL = "https://webcast.example"
    api.browser_identity = lambda: {"region": "US"}
    api._has_cookies = lambda: True

    def _boom(url, kind, _exc=exc):
        raise _exc

    api._get_browser = _boom
    return api


class CheckAliveBatchUnknownTests(unittest.TestCase):
    def test_blocked_403_propagates_instead_of_flattening(self):
        api = _bare_api(RuntimeError("403 blocked"))
        with self.assertRaises(RuntimeError):
            api.check_alive_batch(["123"])

    def test_unclassified_error_still_never_fails_batch(self):
        api = _bare_api(Exception("weird parse"))
        self.assertEqual(api.check_alive_batch(["123"]), set())


class AmfEncoderArgsTests(unittest.TestCase):
    def test_amf_cqp_uses_per_frame_type_qp(self):
        args = encoder_mod.encoder_args("h264_amf", crf=28)
        self.assertNotIn("-qp", args)
        for flag in ("-qp_i", "-qp_p", "-qp_b"):
            self.assertIn(flag, args)
            self.assertEqual(args[args.index(flag) + 1], "28")


class _FakeFetcher:
    def __init__(self, info):
        self._info = info

    def fetch(self, username=None, room_id=None):
        return self._info


class StateUnknownPresentationTests(unittest.TestCase):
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
        self.app.add_account("viewer")
        self.app.accounts["viewer"]["live"] = True
        self.app.accounts["viewer"]["_offline_streak"] = 3

    def _check_with(self, info):
        self.app._live_fetcher = lambda **_kw: _FakeFetcher(info)
        self.app._notify = lambda *a, **k: None
        with patch.object(
            state_mod, "_cookie_profile",
            return_value={"cookies": {}, "device_id": "test-device"},
        ):
            self.app.check_account("viewer")

    def test_unknown_check_preserves_live_state_and_streak(self):
        self._check_with(
            LiveInfo(is_live=False, is_unknown=True, error="403 blocked",
                     username="viewer")
        )
        acc = self.app.accounts["viewer"]
        self.assertTrue(acc.get("live"))
        self.assertEqual(acc.get("_offline_streak"), 3)
        self.assertIn("403", acc.get("error") or "")

    def test_affirmative_offline_still_marks_offline(self):
        self._check_with(LiveInfo(is_live=False, username="viewer"))
        acc = self.app.accounts["viewer"]
        self.assertFalse(acc.get("live"))
        self.assertEqual(acc.get("_offline_streak"), 4)


if __name__ == "__main__":
    unittest.main()
