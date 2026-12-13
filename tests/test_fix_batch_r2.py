"""Regression tests for fix batch R2 (CLI recorder robustness).

Bug 1: the CLI recording loop could reconnect the same CDN forever after
one substantial download (cumulative byte counters / retry resets / no
duration check on chunkless iterations).
Bug 2: a failed FLV->MP4 conversion left raw FLV bytes in a ``*_flv.mp4``
name that recordings browsers list as a finished MP4.
Bug 3: the CLI automatic/followers watch loops crashed on the builtin
TimeoutError/OSError that resolve_stream deliberately raises as UNKNOWN.
"""
import subprocess
import tempfile
import threading
import time as realtime
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

from tests._path import *  # noqa: F401,F403  (adds src/ to sys.path)

import gui  # noqa: F401  (bind the package while src/ is first on sys.path)

import core.tiktok_recorder as cr
import utils.video_management as vm
from core.tiktok_recorder import TikTokRecorder
from utils.custom_exceptions import LiveNotFound
from utils.enums import Mode


class StopLoop(Exception):
    """Raised from a fake fetch to leave an infinite watch loop."""


class FakeAPI:
    """Minimal API double (pattern from tests.test_fix_core.bare_recorder)."""

    def __init__(self):
        self.closed = 0
        self.downloaded = []
        self.resolve_result = (True, {}, [])

    def get_followers_list(self, sec_uid):
        return ["creator"]

    def get_room_id_from_user(self, user):
        return "42"

    def resolve_stream(self, room_id, user=None):
        return self.resolve_result

    def download_live_stream(self, url):
        self.downloaded.append(url)
        yield b"x" * 5000

    def close(self):
        self.closed += 1


def bare_recorder(**overrides):
    """Build a recorder without __init__ (no HttpClient/proxy probe)."""
    recorder = TikTokRecorder.__new__(TikTokRecorder)
    defaults = dict(
        use_tikrec=False,
        _profile=None,
        _pacing=None,
        _proxy=None,
        _cookies=None,
        _api_proxy=None,
        url=None,
        user="me",
        room_id="1",
        mode=Mode.MANUAL,
        automatic_interval=1,
        duration=None,
        output=None,
        bitrate=None,
        ffmpeg_path=None,
        use_telegram=False,
        sec_uid="sec",
    )
    defaults.update(overrides)
    for key, value in defaults.items():
        setattr(recorder, key, value)
    recorder.tiktok = overrides.get("tiktok") or FakeAPI()
    return recorder


class CliReconnectLoopTests(unittest.TestCase):
    def test_clean_eof_after_substantial_download_terminates(self):
        """Repro: 1st download 5000B then EOF, later calls empty EOF.

        duration=5 with sleep patched no-op. Pre-fix the cumulative
        per-CDN byte count stayed >= 4096 forever, so the recorder
        re-downloaded the same URL unboundedly.
        """

        class Api:
            def __init__(self):
                self.calls = 0

            def resolve_stream(self, room_id, user=None):
                return (True, {}, [])

            def download_live_stream(self, url):
                self.calls += 1
                if self.calls == 1:
                    yield b"x" * 5000

        with tempfile.TemporaryDirectory() as folder:
            api = Api()
            recorder = bare_recorder(
                tiktok=api, duration=5, output=folder, mode=Mode.MANUAL
            )
            converted = []
            result = {}

            def target():
                try:
                    result["value"] = recorder.start_recording(
                        "creator", "42",
                        live_urls=[{"url": "https://cdn/a.flv"}],
                    )
                except BaseException as exc:  # surfaced on the test thread
                    result["exc"] = exc

            thread = threading.Thread(target=target, daemon=True)
            with patch("core.tiktok_recorder.time.sleep", lambda *a, **k: None), \
                 patch.object(
                     vm.VideoManagement, "convert_flv_to_mp4",
                     side_effect=lambda *a, **k: converted.append(a),
                 ):
                thread.start()
                thread.join(2)

            self.assertFalse(
                thread.is_alive(),
                f"start_recording did not terminate (calls={api.calls})",
            )
            self.assertNotIn("exc", result)
            # One substantial download, one empty EOF, then finish.
            self.assertEqual(api.calls, 2)
            self.assertEqual(len(converted), 1)

    def test_chunkless_connection_errors_are_capped_and_rotate(self):
        """No-chunk ConnectionErrors: capped at 5/CDN, backoff progresses."""

        class Api:
            def __init__(self):
                self.downloaded = []

            def resolve_stream(self, room_id, user=None):
                return (True, {}, [])

            def download_live_stream(self, url):
                self.downloaded.append(url)
                raise ConnectionError("reset by peer")

        with tempfile.TemporaryDirectory() as folder:
            api = Api()
            recorder = bare_recorder(
                tiktok=api, output=folder, mode=Mode.MANUAL
            )
            sleeps = []
            with patch.object(cr, "logger", MagicMock()), \
                 patch("core.tiktok_recorder.time.sleep", side_effect=sleeps.append), \
                 patch.object(vm.VideoManagement, "convert_flv_to_mp4") as convert:
                with self.assertRaises(LiveNotFound):
                    recorder.start_recording(
                        "creator", "42",
                        live_urls=[
                            {"url": "https://cdn/a.flv"},
                            {"url": "https://cdn/b.flv"},
                        ],
                    )

            self.assertEqual(api.downloaded.count("https://cdn/a.flv"), 5)
            self.assertEqual(api.downloaded.count("https://cdn/b.flv"), 5)
            # _reconnect_delay(1..4); the 5th failure rotates without sleeping.
            self.assertEqual(sleeps, [0.1, 0.2, 0.4, 0.8] * 2)
            convert.assert_not_called()

    def test_tiny_chunk_does_not_reset_retry_backoff(self):
        """A tiny chunk then an error must not reset the retry counter."""

        class Api:
            def __init__(self):
                self.downloaded = []

            def resolve_stream(self, room_id, user=None):
                return (True, {}, [])

            def download_live_stream(self, url):
                self.downloaded.append(url)
                yield b"x" * 100  # far below a substantial segment
                raise ConnectionError("reset by peer")

        with tempfile.TemporaryDirectory() as folder:
            api = Api()
            recorder = bare_recorder(
                tiktok=api, output=folder, mode=Mode.MANUAL
            )
            sleeps = []
            with patch.object(cr, "logger", MagicMock()), \
                 patch("core.tiktok_recorder.time.sleep", side_effect=sleeps.append), \
                 patch.object(vm.VideoManagement, "convert_flv_to_mp4"):
                with self.assertRaises(LiveNotFound):
                    recorder.start_recording(
                        "creator", "42",
                        live_urls=[{"url": "https://cdn/a.flv"}],
                    )

            self.assertEqual(len(api.downloaded), 5)
            self.assertEqual(sleeps, [0.1, 0.2, 0.4, 0.8])

    def test_unknown_live_checks_are_bounded(self):
        """Transient resolve errors / explicit UNKNOWN (None) cannot spin."""

        for mode, side_effect, result in (
            ("exception", TimeoutError("slow"), None),
            ("none", None, (None, {}, [])),
        ):
            with self.subTest(mode=mode), \
                 tempfile.TemporaryDirectory() as folder:
                api = FakeAPI()
                if mode == "exception":
                    api.resolve_stream = MagicMock(side_effect=side_effect)
                else:
                    api.resolve_stream = MagicMock(return_value=result)
                api.download_live_stream = MagicMock(
                    side_effect=AssertionError("must not download while unknown")
                )
                recorder = bare_recorder(
                    tiktok=api, output=folder, mode=Mode.MANUAL
                )
                sleeps = []
                with patch.object(cr, "logger", MagicMock()), \
                     patch(
                         "core.tiktok_recorder.time.sleep",
                         side_effect=sleeps.append,
                     ), \
                     patch.object(vm.VideoManagement, "convert_flv_to_mp4"):
                    with self.assertRaises(LiveNotFound):
                        recorder.start_recording(
                            "creator", "42",
                            live_urls=[{"url": "https://cdn/a.flv"}],
                        )

                self.assertEqual(api.resolve_stream.call_count, 5)
                self.assertEqual(sleeps, [2, 2, 2, 2])
                api.download_live_stream.assert_not_called()

    def test_duration_is_checked_during_unknown_live_checks(self):
        """Unknown iterations must not skip the duration limit."""
        with tempfile.TemporaryDirectory() as folder:
            api = FakeAPI()
            api.resolve_stream = MagicMock(side_effect=TimeoutError("slow"))
            api.download_live_stream = MagicMock(
                side_effect=AssertionError("must not download while unknown")
            )
            recorder = bare_recorder(
                tiktok=api, output=folder, mode=Mode.MANUAL, duration=1
            )
            clock = [0.0]

            def fake_sleep(seconds):
                clock[0] += seconds

            fake_time = SimpleNamespace(
                time=lambda: clock[0],
                sleep=fake_sleep,
                strftime=realtime.strftime,
                localtime=realtime.localtime,
            )
            with patch.object(cr, "logger", MagicMock()), \
                 patch("core.tiktok_recorder.time", fake_time), \
                 patch.object(
                     vm.VideoManagement, "convert_flv_to_mp4"
                 ) as convert:
                recorder.start_recording(
                    "creator", "42",
                    live_urls=[{"url": "https://cdn/a.flv"}],
                )

            # First unknown check sleeps past the 1s duration; the top of
            # the next iteration must stop instead of checking forever.
            self.assertEqual(api.resolve_stream.call_count, 1)
            api.download_live_stream.assert_not_called()
            convert.assert_called_once()


class ConversionPreservesFlvTests(unittest.TestCase):
    def _source(self, folder, name="TK_creator_x_flv.mp4"):
        src = Path(folder) / name
        src.write_bytes(b"FLVDATA")
        return src

    def test_called_process_error_preserves_flv_and_discards_partial(self):
        with tempfile.TemporaryDirectory() as folder:
            src = self._source(folder)

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"PARTIAL")
                raise subprocess.CalledProcessError(1, cmd, stderr=b"boom")

            with patch.object(vm, "logger", MagicMock()), \
                 patch.object(vm.subprocess, "run", side_effect=fake_run):
                converted = vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertFalse(converted)
            self.assertFalse(src.exists())
            self.assertEqual(
                (Path(folder) / "TK_creator_x.flv").read_bytes(), b"FLVDATA"
            )
            self.assertFalse((Path(folder) / "TK_creator_x.mp4").exists())

    def test_timeout_preserves_flv_and_discards_partial(self):
        with tempfile.TemporaryDirectory() as folder:
            src = self._source(folder)

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"PARTIAL")
                raise subprocess.TimeoutExpired(cmd, 600)

            with patch.object(vm, "logger", MagicMock()), \
                 patch.object(vm.subprocess, "run", side_effect=fake_run):
                converted = vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertFalse(converted)
            self.assertFalse(src.exists())
            self.assertTrue((Path(folder) / "TK_creator_x.flv").exists())
            self.assertFalse((Path(folder) / "TK_creator_x.mp4").exists())

    def test_generic_error_preserves_flv(self):
        with tempfile.TemporaryDirectory() as folder:
            src = self._source(folder)

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"PARTIAL")
                raise RuntimeError("nope")

            with patch.object(vm, "logger", MagicMock()), \
                 patch.object(vm.subprocess, "run", side_effect=fake_run):
                converted = vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertFalse(converted)
            self.assertFalse(src.exists())
            self.assertEqual(
                (Path(folder) / "TK_creator_x.flv").read_bytes(), b"FLVDATA"
            )
            self.assertFalse((Path(folder) / "TK_creator_x.mp4").exists())

    def test_preexisting_output_keeps_output_and_preserves_source_as_flv(self):
        with tempfile.TemporaryDirectory() as folder:
            src = self._source(folder)
            existing = Path(folder) / "TK_creator_x.mp4"
            existing.write_bytes(b"OLDMP4")

            with patch.object(vm, "logger", MagicMock()), \
                 patch.object(vm.subprocess, "run") as run:
                converted = vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertFalse(converted)
            run.assert_not_called()
            self.assertEqual(existing.read_bytes(), b"OLDMP4")
            self.assertFalse(src.exists())
            self.assertEqual(
                (Path(folder) / "TK_creator_x.flv").read_bytes(), b"FLVDATA"
            )

    def test_locked_source_is_preserved_as_flv(self):
        with tempfile.TemporaryDirectory() as folder:
            src = self._source(folder)

            with patch.object(vm, "logger", MagicMock()), \
                 patch.object(
                     vm.VideoManagement, "wait_for_file_release",
                     return_value=False,
                 ), \
                 patch.object(vm.subprocess, "run") as run:
                converted = vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertFalse(converted)
            run.assert_not_called()
            self.assertFalse(src.exists())
            self.assertEqual(
                (Path(folder) / "TK_creator_x.flv").read_bytes(), b"FLVDATA"
            )

    def test_empty_output_preserves_flv(self):
        with tempfile.TemporaryDirectory() as folder:
            src = self._source(folder)

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"")
                return MagicMock()

            with patch.object(vm, "logger", MagicMock()), \
                 patch.object(vm.subprocess, "run", side_effect=fake_run):
                converted = vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertFalse(converted)
            self.assertFalse(src.exists())
            self.assertEqual(
                (Path(folder) / "TK_creator_x.flv").read_bytes(), b"FLVDATA"
            )
            self.assertFalse((Path(folder) / "TK_creator_x.mp4").exists())

    def test_existing_flv_is_uniquified_never_overwritten(self):
        with tempfile.TemporaryDirectory() as folder:
            src = self._source(folder)
            (Path(folder) / "TK_creator_x.flv").write_bytes(b"OLD")

            def fake_run(cmd, **kwargs):
                raise subprocess.CalledProcessError(1, cmd, stderr=b"boom")

            with patch.object(vm, "logger", MagicMock()), \
                 patch.object(vm.subprocess, "run", side_effect=fake_run):
                converted = vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertFalse(converted)
            self.assertFalse(src.exists())
            self.assertEqual(
                (Path(folder) / "TK_creator_x.flv").read_bytes(), b"OLD"
            )
            self.assertEqual(
                (Path(folder) / "TK_creator_x_1.flv").read_bytes(), b"FLVDATA"
            )

    def test_success_returns_true_and_removes_source(self):
        with tempfile.TemporaryDirectory() as folder:
            src = self._source(folder)

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"MP4DATA")
                return MagicMock()

            with patch.object(vm, "logger", MagicMock()), \
                 patch.object(vm.subprocess, "run", side_effect=fake_run):
                converted = vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertTrue(converted)
            self.assertFalse(src.exists())
            self.assertEqual(
                (Path(folder) / "TK_creator_x.mp4").read_bytes(), b"MP4DATA"
            )
            self.assertFalse((Path(folder) / "TK_creator_x.flv").exists())


class WatchLoopTimeoutTests(unittest.TestCase):
    def test_automatic_mode_survives_timeout_and_os_errors(self):
        for error in (TimeoutError("slow"), OSError("unreachable")):
            with self.subTest(error=type(error).__name__):
                recorder = bare_recorder(
                    mode=Mode.AUTOMATIC, automatic_interval=1
                )
                recorder.manual_mode = MagicMock(
                    side_effect=[error, StopLoop()]
                )
                sleeps = []
                with patch(
                    "core.tiktok_recorder.time.sleep",
                    side_effect=sleeps.append,
                ):
                    with self.assertRaises(StopLoop):
                        recorder.automatic_mode()
                self.assertEqual(recorder.manual_mode.call_count, 2)
                self.assertEqual(sleeps, [120])

    def test_followers_mode_survives_timeout_and_os_errors(self):
        for error in (TimeoutError("slow"), OSError("unreachable")):
            with self.subTest(error=type(error).__name__):
                api = FakeAPI()
                api.get_followers_list = MagicMock(
                    side_effect=[error, StopLoop()]
                )
                recorder = bare_recorder(
                    mode=Mode.FOLLOWERS, automatic_interval=1, tiktok=api
                )
                sleeps = []
                with patch(
                    "core.tiktok_recorder.time.sleep",
                    side_effect=sleeps.append,
                ):
                    with self.assertRaises(StopLoop):
                        recorder.followers_mode()
                self.assertEqual(api.get_followers_list.call_count, 2)
                self.assertEqual(sleeps, [120])


if __name__ == "__main__":
    unittest.main()
