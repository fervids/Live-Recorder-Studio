"""Regressions for indicators lingering after a creator ends their live.

Reported symptoms (sidebar engine bars stay animated, the Sessions row
stays up — still reading STARTING — and the watchlist dot stays red long
after the stream ended):

* the recorder rotated through every remaining CDN candidate when the
  stall room-check never answered "offline" (unknown challenges and
  lagging metadata each cost a full read timeout per candidate),
* a wedged recorder thread (blocked socket read / paced room check) kept
  the account excluded from live checks indefinitely,
* a finished job left the stale live flag until the account's normal
  poll deadline instead of rechecking promptly,
* the session row label was built once at "starting" and never updated,
* the engine bars kept stale high samples for eight sparse idle renders.
"""
import atexit
import json
import os
import shutil
import tempfile
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

_DATA_DIR = tempfile.mkdtemp(prefix="tikrec-stuck-live-")
os.environ["TIKTOK_RECORDER_DATA_DIR"] = _DATA_DIR
os.environ.setdefault("TLR_TELEMETRY", "0")
os.environ["TIKTOK_RECORDER_LOG_FILE"] = "0"
atexit.register(shutil.rmtree, _DATA_DIR, ignore_errors=True)

from tests._path import *  # noqa: F401,F403,E402 (adds src/ to sys.path)

import gui.recorder_service as rs  # noqa: E402
import gui.webapp.state as state_mod  # noqa: E402
from gui.recorder_service import RecordingJob, RecordingStats  # noqa: E402

ROOT = Path(__file__).resolve().parents[1]


def flv_header():
    return b"FLV\x01\x05\x00\x00\x00\x09" + b"\x00\x00\x00\x00"


def flv_tag(ts, data=b"x" * 3000):
    size = len(data)
    return bytes([
        18,
        (size >> 16) & 0xFF, (size >> 8) & 0xFF, size & 0xFF,
        (ts >> 16) & 0xFF, (ts >> 8) & 0xFF, ts & 0xFF, (ts >> 24) & 0xFF,
        0, 0, 0,
    ]) + data + (11 + size).to_bytes(4, "big")


def fake_convert(path, **_kwargs):
    source = Path(path)
    final = source.with_name(source.stem.replace("_flv", "") + ".mp4")
    final.write_bytes(source.read_bytes())
    return str(final), True


def run_bounded(job, api, urls, output, timeout=5.0):
    result = {}

    def target():
        try:
            result["value"] = job._record_stream(api, "creator", "123", list(urls), str(output))
        except BaseException as exc:
            result["exc"] = exc

    thread = threading.Thread(target=target, daemon=True, name="stuck-live-test")
    thread.start()
    thread.join(timeout)
    if thread.is_alive():
        raise AssertionError("_record_stream did not finish within the deadline")
    if "exc" in result:
        raise result["exc"]
    return result.get("value")


class SilentCandidateBoundTests(unittest.TestCase):
    """Ended live + room check that never says offline must still finish."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.output = Path(self.tmp.name) / "TK_creator_x_flv.mp4"
        self.final = self.output.with_name("TK_creator_x.mp4")

    def _job(self):
        job = RecordingJob(username="creator", stall_timeout=30)
        for patcher in (
            patch.object(job, "_wait_jittered", return_value=False),
            patch.object(job, "_convert", side_effect=fake_convert),
        ):
            patcher.start()
            self.addCleanup(patcher.stop)
        return job

    def _silent_api(self, clock, attempts, resolves, mode):
        class Api:
            def resolve_stream(self, room_id, user=None):
                resolves.append(room_id)
                if mode == "unknown":
                    raise ConnectionError("TikTok challenge: HTTP 403")
                return True, {}, []

            def download_live_stream(self, url):
                attempts.append(url)
                # A trickle below the usable-capture threshold, then silence
                # until the 30 s socket read timeout fires.
                yield flv_header()
                clock[0] += 31
                raise ConnectionError("read timed out")

        return Api()

    def _run_silent(self, mode):
        clock, attempts, resolves = [1000.0], [], []
        job = self._job()
        api = self._silent_api(clock, attempts, resolves, mode)
        urls = [f"https://cdn/{i}.flv" for i in range(6)]
        with patch.object(rs, "time", SimpleNamespace(time=lambda: clock[0])):
            run_bounded(job, api, urls, self.output)
        return job, attempts, resolves, clock[0] - 1000.0

    def test_unknown_room_check_ends_after_two_silent_candidates(self):
        job, attempts, resolves, phantom = self._run_silent("unknown")
        self.assertEqual(len(attempts), 2, attempts)
        self.assertEqual(len(resolves), 2)
        self.assertLess(phantom, 6 * 31, "still probing every dead candidate")

    def test_alive_room_check_ends_after_three_silent_candidates(self):
        job, attempts, resolves, phantom = self._run_silent("alive")
        self.assertEqual(len(attempts), 3, attempts)
        self.assertEqual(len(resolves), 3)
        self.assertLess(phantom, 6 * 31, "still probing every dead candidate")

    def test_healthy_segment_stall_does_not_count_toward_bound(self):
        clock = [1000.0]
        attempts = []

        class Api:
            def resolve_stream(self, room_id, user=None):
                return True, {}, []

            def download_live_stream(self, url):
                attempts.append(url)
                yield flv_header() + flv_tag(0) + flv_tag(40)
                clock[0] += 60
                yield flv_tag(80)

        job = self._job()
        with patch.object(rs, "time", SimpleNamespace(time=lambda: clock[0])):
            run_bounded(job, Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], self.output)

        self.assertEqual(attempts, ["https://cdn/a.flv"])
        self.assertEqual(job.stats.status, "done")
        self.assertTrue(self.final.exists())


class _TempAppMixin:
    def _new_app(self):
        tmp = tempfile.TemporaryDirectory(prefix="tikrec-state-", ignore_cleanup_errors=True)
        self.addCleanup(tmp.cleanup)
        folder = Path(tmp.name)
        db = folder / "gui_state.sqlite3"
        cookie_file = folder / "cookies.json"
        cookie_file.write_text(json.dumps({"name": "base", "cookies": {}}), encoding="utf-8")
        with patch.multiple(
            state_mod,
            STATE_DB_PATH=db,
            STATE_PATH=folder / "gui_state.json",
            COOKIES_PATH=cookie_file,
        ):
            app = state_mod.AppState()
        self.addCleanup(app.shutdown)
        app.settings["output_dir"] = str(folder)
        return app


class _FakeJob:
    def __init__(self, status="recording", written=100):
        self.stats = RecordingStats(
            username="creator", status=status, elapsed=10.0, bytes_written=written
        )
        self.stall_timeout = 30
        self.thread = None
        self._running = True
        self.stop_requested = False

    def is_running(self):
        return self._running

    def request_stop(self):
        self.stop_requested = True
        self._running = False
        return True


class StuckJobWatchdogTests(_TempAppMixin, unittest.TestCase):
    def _app_with_job(self, job):
        app = self._new_app()
        self.addCleanup(app.jobs.clear)
        app.add_account("creator")
        acc = app.accounts["creator"]
        acc["live"] = True
        acc["recording"] = True
        app.jobs["creator"] = job
        app._on_job_stats("creator", job.stats, job)
        return app

    def _backdate(self, app, job, seconds=1000.0):
        app._job_progress["creator"] = (id(job), job.stats.bytes_written, time.time() - seconds)

    def test_job_with_no_progress_is_stopped(self):
        job = _FakeJob()
        app = self._app_with_job(job)
        self._backdate(app, job)
        app._reap_stuck_jobs()
        self.assertTrue(job.stop_requested)

    def test_progressing_job_is_left_alone(self):
        job = _FakeJob()
        app = self._app_with_job(job)
        self._backdate(app, job)
        job.stats.bytes_written = 999
        app._reap_stuck_jobs()
        self.assertFalse(job.stop_requested)
        ident, written, _ts = app._job_progress["creator"]
        self.assertEqual((ident, written), (id(job), 999))

    def test_converting_job_is_exempt(self):
        job = _FakeJob(status="converting")
        app = self._app_with_job(job)
        self._backdate(app, job)
        app._reap_stuck_jobs()
        self.assertFalse(job.stop_requested)

    def test_finished_job_makes_account_due_for_immediate_recheck(self):
        job = _FakeJob(status="done", written=0)
        job.stats.elapsed = 0
        app = self._app_with_job(job)
        app._next_check["creator"] = time.time() + 3600
        app._on_job_event("creator", "finished", {"stats": job.stats}, job)
        self.assertLessEqual(app._next_check["creator"], time.time() + 1)
        self.assertNotIn("creator", app._job_progress)


class FrontendStaleIndicatorTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.js = (ROOT / "src" / "gui" / "webapp" / "web" / "app.js").read_text(encoding="utf-8")

    def test_session_label_text_follows_status_changes(self):
        # Rows are built while the job is "starting"; the in-place refresh
        # must rewrite the visible label, not only its class.
        self.assertIn(
            'row.querySelector(".session-state").textContent = sessionLabel(status);',
            self.js,
        )

    def test_engine_bars_snap_to_idle_instead_of_decaying_slowly(self):
        self.assertIn("if (!rec && !live) engineHistory.fill(level);", self.js)


if __name__ == "__main__":
    unittest.main()
