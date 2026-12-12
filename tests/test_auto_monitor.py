"""Auto live detection: 60s deadline, real checks, no duplicate recordings."""
import atexit
import os
import shutil
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

if not os.environ.get("TIKTOK_RECORDER_DATA_DIR"):
    _DIR = tempfile.mkdtemp(prefix="agent7-tests-auto-")
    os.environ["TIKTOK_RECORDER_DATA_DIR"] = _DIR
    atexit.register(shutil.rmtree, _DIR, ignore_errors=True)

from tests._path import ROOT  # noqa: F401
from gui.webapp import state as state_mod
import gui.recorder_service as rs


class AutoMonitorTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(ignore_cleanup_errors=True)
        patcher = patch.object(state_mod, "STATE_DB_PATH", Path(self.tmp.name) / "gui_state.sqlite3")
        patcher.start()
        self.addCleanup(patcher.stop)
        self.app = state_mod.AppState()

        def cleanup():
            self.app.jobs.clear()
            self.app.shutdown()

        self.addCleanup(cleanup)
        self.app.settings["auto_record"] = True

    def add_auto(self, name="creator", live=False):
        self.app.add_account(name)
        acc = self.app.accounts[name.lower()]
        acc["auto_record"] = True
        acc["live"] = live
        acc["room_id"] = "777"
        return acc

    def test_auto_detect_interval_is_60_seconds(self):
        self.assertEqual(state_mod._AUTO_DETECT_INTERVAL_S, 60.0)

    def test_paced_delay_jitters_auto_accounts_within_detect_cap(self):
        acc = {"auto_record": True}

        class StubPacer:
            def __init__(self, value):
                self.value = value

            def next_delay(self, base, kind="api"):
                return self.value

        with patch.object(self.app, "_pacer", return_value=StubPacer(10.0)):
            low = self.app._paced_delay(65, acc)
        with patch.object(self.app, "_pacer", return_value=StubPacer(20.0)):
            high = self.app._paced_delay(65, acc)
        # Jittered cadence inside [60s floor, max-detect cap], never a
        # metronomic exactly-60.0s poll and never above the detect cap.
        self.assertGreaterEqual(low, 60.0)
        self.assertLessEqual(high, 120.0)
        self.assertGreater(high, low)
        with patch.object(self.app, "_pacer", return_value=None):
            capped = self.app._paced_delay(900, acc)
        self.assertTrue(60.0 <= capped <= 120.0, capped)

    def test_manual_accounts_keep_normal_backoff(self):
        acc = {"auto_record": False}
        with patch.object(self.app, "_pacer", return_value=None):
            delay = self.app._paced_delay(900, acc)
        self.assertGreater(delay, 65.0)

    def test_batch_gate_never_skips_auto_record_accounts(self):
        self.add_auto("creator")
        fake = MagicMock()
        fake.check_alive_batch.return_value = []
        with patch("core.tiktok_api.TikTokAPI", return_value=fake):
            result = self.app._batch_gate(["creator"], 1)
        self.assertIn("creator", result)
        fake.check_alive_batch.assert_not_called()

    def test_batch_gate_still_skips_plain_offline_accounts(self):
        self.app.add_account("viewer")
        self.app.accounts["viewer"]["room_id"] = "888"
        fake = MagicMock()
        fake.check_alive_batch.return_value = []
        with patch("core.tiktok_api.TikTokAPI", return_value=fake):
            result = self.app._batch_gate(["viewer"], 1)
        self.assertNotIn("viewer", result)

    def test_initial_phase_uses_60s_window_for_auto_accounts(self):
        acc = self.add_auto("creator")
        self.app.settings["poll_interval"] = 900
        self.app._ensure_initial_phases()
        deadline = self.app._next_check["creator"]
        self.assertLessEqual(deadline - time.time(), 60.0)
        self.assertGreaterEqual(deadline - time.time(), 0.0)

    def test_reconcile_starts_missing_recording(self):
        self.add_auto("creator", live=True)
        with patch.object(self.app, "start_recording", return_value={"live": True}) as start:
            count = self.app._reconcile_auto_recordings()
        self.assertEqual(count, 1)
        start.assert_called_once_with("creator", automatic=True)

    def test_reconcile_respects_manual_stop_and_master(self):
        self.add_auto("creator", live=True)
        self.app._manual_stop.add("creator")
        with patch.object(self.app, "start_recording") as start:
            self.assertEqual(self.app._reconcile_auto_recordings(), 0)
        start.assert_not_called()
        self.app._manual_stop.clear()
        self.app.settings["auto_record"] = False
        with patch.object(self.app, "start_recording") as start:
            self.assertEqual(self.app._reconcile_auto_recordings(), 0)
        start.assert_not_called()

    def test_reconcile_does_not_duplicate_running_job(self):
        self.add_auto("creator", live=True)
        job = MagicMock()
        job.is_running.return_value = True
        self.app.jobs["creator"] = job
        with patch.object(self.app, "start_recording") as start:
            self.assertEqual(self.app._reconcile_auto_recordings(), 0)
        start.assert_not_called()

    def test_watcher_tick_is_capped_at_ten_seconds(self):
        source = (Path(ROOT) / "src" / "gui" / "webapp" / "state.py").read_text(encoding="utf-8")
        self.assertIn("min(10, interval, _integer(", source)
        self.assertIn("self._reconcile_auto_recordings()", source)

    def test_start_recording_has_inflight_guard(self):
        source = (Path(ROOT) / "src" / "gui" / "webapp" / "state.py").read_text(encoding="utf-8")
        self.assertIn("_starting_recordings: set[str] = set()", source)
        self.assertIn("if key in self._starting_recordings:", source)

    def test_finished_job_sets_reconcile_cooldown(self):
        self.add_auto("creator", live=True)
        stats = MagicMock(elapsed=12.0, started_at=time.time() - 12.0, status="done", output_file="")
        self.app._on_job_event("creator", "finished", {"stats": stats})
        with patch.object(self.app, "start_recording") as start:
            self.assertEqual(self.app._reconcile_auto_recordings(), 0)
        start.assert_not_called()
        self.app._last_job_end["creator"] = time.time() - 61.0
        with patch.object(self.app, "start_recording", return_value={"live": True}) as start:
            self.assertEqual(self.app._reconcile_auto_recordings(), 1)
        start.assert_called_once_with("creator", automatic=True)

    def test_enabling_auto_record_caps_existing_long_backoff(self):
        self.app.add_account("creator")
        self.app._next_check["creator"] = time.time() + 900.0
        self.app.set_auto_record("creator", True)
        self.assertLessEqual(self.app._next_check["creator"] - time.time(), 60.5)

    def test_cycle_ten_non_sweep_tick_respects_next_check(self):
        self.add_auto("creator")
        self.app._next_check["creator"] = time.time() + 50.0
        with patch.object(self.app, "check_account") as check:
            self.assertTrue(self.app._check_all_cycle(automatic=True, cycle=10, full_sweep=False))
        check.assert_not_called()
        with patch.object(self.app, "check_account", return_value={"live": False, "recording": False}) as check:
            self.assertTrue(self.app._check_all_cycle(automatic=True, cycle=10, full_sweep=True))
        check.assert_called_once_with("creator", True)

    def test_batch_gate_closes_client_after_sweep(self):
        self.app.add_account("viewer")
        self.app.accounts["viewer"]["room_id"] = "888"
        fake = MagicMock()
        fake.check_alive_batch.return_value = []
        with patch("core.tiktok_api.TikTokAPI", return_value=fake):
            self.app._batch_gate(["viewer"], 1)
        fake.close.assert_called_once()

    def test_batch_gate_closes_client_on_gate_failure(self):
        self.app.add_account("viewer")
        self.app.accounts["viewer"]["room_id"] = "888"

        class BlowingUp:
            def check_alive_batch(self, room_ids):
                raise RuntimeError("gate down")

            def close(self):
                self.closed = True

        gate = BlowingUp()
        with patch("core.tiktok_api.TikTokAPI", return_value=gate):
            result = self.app._batch_gate(["viewer"], 1)
        self.assertIn("viewer", result)
        self.assertTrue(gate.closed)

    def test_automatic_start_prefetches_fresh_stream_urls(self):
        acc = self.add_auto("creator")
        streams = [{"url": "https://cdn/live.flv", "format": "flv"}]
        acc["streams"] = streams
        acc["last_checked"] = time.time()
        job = MagicMock()
        job.stats = rs.RecordingStats()
        with patch.object(state_mod, "RecordingJob", return_value=job) as job_cls:
            self.app.start_recording("creator", automatic=True)
        _, kwargs = job_cls.call_args
        self.assertEqual(kwargs["prefetched_streams"], streams)
        self.assertGreaterEqual(kwargs["prefetched_at"], acc["last_checked"] - 1.0)
        self.assertLessEqual(kwargs["prefetched_at"], time.time())

    def test_manual_start_does_not_prefetch_stale_urls(self):
        acc = self.add_auto("creator")
        acc["streams"] = [{"url": "https://cdn/hours-old.flv"}]
        acc["last_checked"] = time.time() - 3600.0
        job = MagicMock()
        job.stats = rs.RecordingStats()
        with patch.object(state_mod, "RecordingJob", return_value=job) as job_cls:
            self.app.start_recording("creator")
        _, kwargs = job_cls.call_args
        self.assertIsNone(kwargs["prefetched_streams"])
        self.assertEqual(kwargs["prefetched_at"], 0.0)

    def test_remove_account_clears_scheduler_state(self):
        self.add_auto("creator")
        self.app._next_check["creator"] = time.time() + 30.0
        self.app._check_backoff["creator"] = 3
        self.app._last_job_end["creator"] = time.time()
        self.app._starting_recordings.add("creator")
        self.app.remove_account("creator")
        self.assertNotIn("creator", self.app._next_check)
        self.assertNotIn("creator", self.app._check_backoff)
        self.assertNotIn("creator", self.app._last_job_end)
        self.assertNotIn("creator", self.app._starting_recordings)


class AutoMonitorUiTests(unittest.TestCase):
    WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"

    def test_accounts_page_shows_last_checked(self):
        html = (self.WEB / "index.html").read_text(encoding="utf-8")
        js = (self.WEB / "app.js").read_text(encoding="utf-8")
        css = (self.WEB / "styles.css").read_text(encoding="utf-8")
        self.assertIn("<span>Last checked</span>", html)
        self.assertIn('class="acc-sub acc-checked"', js)
        self.assertIn("function fmtLastChecked(ts)", js)
        self.assertIn("setInterval(refreshLastChecked, 10000)", js)
        self.assertIn(".acc-checked", css)
        self.assertIn('grid-area: checked', css)


if __name__ == "__main__":
    unittest.main()
