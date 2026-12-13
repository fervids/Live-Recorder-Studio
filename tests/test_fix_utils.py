"""Regression tests for fixes in the utils/ and upload/ modules."""
import io
import logging
import os
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock, mock_open, patch

from tests._path import *  # noqa: F401,F403

# pytest prepends the project root before importing each test module, so a
# later sibling test could resolve `gui` to the root-level gui.py launcher
# instead of the src/gui package. Pinning the package in sys.modules here keeps
# collection order independent.
import gui  # noqa: F401,E402

from upload import telegram as telegram_mod
from utils import logger_manager as logger_manager_mod
from utils import request_metrics as metrics
from utils import utils as utils_mod
from utils import video_management as vm
from utils.enums import Error


def _fake_telegram(authorized=True, premium=False):
    """Build a Telegram instance with an async fake client (no network)."""
    client = MagicMock()
    client.connect = AsyncMock()
    client.is_user_authorized = AsyncMock(return_value=authorized)
    client.start = AsyncMock()
    client.get_me = AsyncMock(return_value=SimpleNamespace(premium=premium))
    client.send_file = AsyncMock()
    client.disconnect = AsyncMock()

    instance = telegram_mod.Telegram.__new__(telegram_mod.Telegram)
    instance.client = client
    instance.chat_id = "me"
    return instance, client


class TelegramUploadTests(unittest.TestCase):
    def test_unauthorized_session_returns_false_without_interactive_start(self):
        instance, client = _fake_telegram(authorized=False)
        with patch.object(telegram_mod.logger, "warning") as warn:
            self.assertFalse(instance.upload("unused.mp4"))

        client.start.assert_not_called()
        client.send_file.assert_not_awaited()
        client.disconnect.assert_awaited_once()
        self.assertTrue(
            any("not authorized" in str(call) for call in warn.call_args_list)
        )
        self.assertTrue(
            any("interactive terminal" in str(call) for call in warn.call_args_list)
        )

    def test_authorized_upload_still_sends_the_file(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "clip.mp4"
            path.write_bytes(b"x" * 1024)
            instance, client = _fake_telegram(authorized=True)
            self.assertTrue(instance.upload(str(path)))

        client.send_file.assert_awaited_once()
        kwargs = client.send_file.await_args.kwargs
        self.assertEqual(kwargs["entity"], "me")
        self.assertEqual(kwargs["file"], str(path))
        client.disconnect.assert_awaited_once()

    def test_upload_does_not_hold_the_parent_owned_guard(self):
        """The upload worker must not own the guard it cannot release."""
        self.assertIsInstance(telegram_mod._UPLOAD_GUARD, threading.Semaphore)
        instance, _client = _fake_telegram(authorized=False)
        observed = []

        def fake_run(coro):
            # Do not leave the coroutine un-awaited; we only inspect guard state.
            coro.close()
            acquired = telegram_mod.acquire_upload_slot(0)
            observed.append(acquired)
            if acquired:
                telegram_mod.release_upload_slot()
            return False

        with patch.object(telegram_mod.asyncio, "run", side_effect=fake_run):
            self.assertFalse(instance.upload("unused.mp4"))

        # Nothing is held by upload(): the parent owns the guard around join().
        self.assertEqual(observed, [True])

    def test_each_upload_uses_its_own_authorized_session_copy(self):
        """An abandoned worker's Telethon session cannot block a later one."""
        with tempfile.TemporaryDirectory() as folder:
            base = Path(folder) / "tiktok_live_recorder_session.session"
            base.write_bytes(b"authorized-session")
            config = {"api_id": 1, "api_hash": "hash", "chat_id": "me"}
            paths = []
            try:
                with patch.object(telegram_mod, "_SESSION_FILE", str(base)), \
                     patch.object(telegram_mod, "read_telegram_config", return_value=config), \
                     patch.object(telegram_mod, "TelegramClient") as client_cls:
                    for _ in range(2):
                        telegram_mod.Telegram()
                        paths.append(client_cls.call_args.args[0])

                self.assertEqual(len(paths), 2)
                self.assertNotEqual(paths[0], paths[1])
                for path in paths:
                    self.assertEqual(Path(path).read_bytes(), b"authorized-session")
            finally:
                for path in paths:
                    Path(path).unlink(missing_ok=True)

    def test_session_copy_retries_past_transient_file_lock(self):
        """A brief temp-session lock (scanner/CI churn) must not abort upload."""
        with tempfile.TemporaryDirectory() as folder:
            base = Path(folder) / "tiktok_live_recorder_session.session"
            base.write_bytes(b"authorized-session")
            config = {"api_id": 1, "api_hash": "hash", "chat_id": "me"}
            attempts = {"calls": 0}
            real_copy = telegram_mod.shutil.copyfile

            def flaky_copy(src, dst):
                attempts["calls"] += 1
                if attempts["calls"] == 1:
                    raise PermissionError("temporarily locked")
                return real_copy(src, dst)

            path = None
            try:
                with patch.object(telegram_mod, "_SESSION_FILE", str(base)), \
                     patch.object(telegram_mod, "read_telegram_config", return_value=config), \
                     patch.object(telegram_mod, "TelegramClient") as client_cls, \
                     patch.object(telegram_mod.shutil, "copyfile", side_effect=flaky_copy):
                    telegram_mod.Telegram()
                    path = client_cls.call_args.args[0]

                self.assertEqual(attempts["calls"], 2)
                self.assertEqual(Path(path).read_bytes(), b"authorized-session")
            finally:
                if path:
                    Path(path).unlink(missing_ok=True)

    def test_unremovable_partial_session_raises_explicitly(self):
        """A partial session that cannot be removed is an explicit error."""
        with tempfile.TemporaryDirectory() as folder:
            base = Path(folder) / "tiktok_live_recorder_session.session"
            base.write_bytes(b"authorized-session")
            config = {"api_id": 1, "api_hash": "hash", "chat_id": "me"}

            def locked(src, dst):
                Path(dst).write_bytes(b"partial")
                raise PermissionError("still locked")

            with patch.object(telegram_mod, "_SESSION_FILE", str(base)), \
                 patch.object(telegram_mod, "read_telegram_config", return_value=config), \
                 patch.object(telegram_mod, "TelegramClient"), \
                 patch.object(telegram_mod.shutil, "copyfile", side_effect=locked), \
                 patch.object(telegram_mod, "_remove_session_artifacts", lambda p: None):
                with self.assertRaises(RuntimeError) as ctx:
                    telegram_mod.Telegram()

            self.assertEqual(
                str(ctx.exception), "Could not remove partial Telegram session"
            )


class VideoManagementTests(unittest.TestCase):
    def _convert(self, folder, name="clip_flv.mp4", make_output=True, size=16, **kwargs):
        source = Path(folder) / name
        source.write_bytes(b"flv-data")
        output = Path(folder) / name.replace("_flv.mp4", ".mp4")
        captured = {}

        def fake_run(cmd, **run_kwargs):
            captured["cmd"] = cmd
            captured["run_kwargs"] = run_kwargs
            if make_output:
                output.write_bytes(b"x" * size)
            return subprocess.CompletedProcess(cmd, 0, stdout=b"", stderr=b"")

        with patch.object(vm.subprocess, "run", side_effect=fake_run) as run:
            vm.VideoManagement.convert_flv_to_mp4(
                source, ffmpeg_path="C:/bin/ffmpeg.exe", **kwargs
            )
        return source, output, run, captured

    def test_wait_for_file_release_rejects_missing_path_without_creating_it(self):
        with tempfile.TemporaryDirectory() as folder:
            missing = Path(folder) / "never-created.mp4"
            self.assertFalse(vm.VideoManagement.wait_for_file_release(missing))
            self.assertFalse(missing.exists())

    def test_wait_for_file_release_accepts_existing_file(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "clip.mp4"
            path.write_bytes(b"abc")
            self.assertTrue(vm.VideoManagement.wait_for_file_release(path, timeout=1))

    def test_convert_runs_bounded_checked_subprocess(self):
        with tempfile.TemporaryDirectory() as folder:
            source, output, run, captured = self._convert(folder)

            cmd = captured["cmd"]
            self.assertEqual(cmd[0], "C:/bin/ffmpeg.exe")
            self.assertIn("-i", cmd)
            self.assertIn(str(source), cmd)
            self.assertEqual(cmd[-1], str(output))

            run_kwargs = captured["run_kwargs"]
            self.assertEqual(run_kwargs["timeout"], 600)
            self.assertTrue(run_kwargs["check"])
            self.assertEqual(run_kwargs["stdout"], subprocess.DEVNULL)
            self.assertEqual(run_kwargs["stderr"], subprocess.PIPE)
            run.assert_called_once()

            # Verified output: source removed, converted file kept.
            self.assertFalse(source.exists())
            self.assertTrue(output.is_file())

    def test_convert_keeps_source_when_output_is_missing(self):
        with tempfile.TemporaryDirectory() as folder:
            source, output, _run, _captured = self._convert(folder, make_output=False)
            # Source is preserved under an honest .flv name, not left as _flv.mp4.
            self.assertFalse(source.exists())
            self.assertTrue((Path(folder) / "clip.flv").is_file())
            self.assertFalse(output.exists())

    def test_convert_discards_empty_output_and_keeps_source(self):
        # An empty MP4 is not a usable conversion and must never be presented
        # to the library as a completed recording (audit bug H2).
        with tempfile.TemporaryDirectory() as folder:
            source, output, _run, _captured = self._convert(folder, size=0)
            self.assertFalse(source.exists())
            self.assertTrue((Path(folder) / "clip.flv").is_file())
            self.assertFalse(output.exists())

    def test_convert_keeps_source_on_timeout(self):
        with tempfile.TemporaryDirectory() as folder:
            source = Path(folder) / "clip_flv.mp4"
            source.write_bytes(b"flv")
            with patch.object(
                vm.subprocess, "run",
                side_effect=subprocess.TimeoutExpired("ffmpeg", 600),
            ):
                vm.VideoManagement.convert_flv_to_mp4(source)
            self.assertFalse(source.exists())
            self.assertTrue((Path(folder) / "clip.flv").is_file())

    def test_convert_keeps_source_on_nonzero_exit(self):
        with tempfile.TemporaryDirectory() as folder:
            source = Path(folder) / "clip_flv.mp4"
            source.write_bytes(b"flv")
            failure = subprocess.CalledProcessError(1, "ffmpeg", stderr=b"malformed flv")
            with patch.object(vm.subprocess, "run", side_effect=failure):
                vm.VideoManagement.convert_flv_to_mp4(source)
            self.assertFalse(source.exists())
            self.assertTrue((Path(folder) / "clip.flv").is_file())


class LoggerManagerTests(unittest.TestCase):
    @staticmethod
    def _handlers_for(stream):
        return [
            handler
            for handler in logger_manager_mod.logger.handlers
            if isinstance(handler, logging.StreamHandler)
            and getattr(handler, "stream", None) is stream
        ]

    def test_stderr_handler_accepts_warning_level(self):
        handlers = self._handlers_for(sys.stderr)
        self.assertTrue(handlers)
        for handler in handlers:
            self.assertLessEqual(handler.level, logging.WARNING)

    def test_warning_reaches_stderr_but_not_stdout(self):
        stderr_handlers = self._handlers_for(sys.stderr)
        stdout_handlers = self._handlers_for(sys.stdout)
        stderr_buf, stdout_buf = io.StringIO(), io.StringIO()
        originals = [
            (handler, handler.stream) for handler in stderr_handlers + stdout_handlers
        ]
        try:
            for handler in stderr_handlers:
                handler.setStream(stderr_buf)
            for handler in stdout_handlers:
                handler.setStream(stdout_buf)
            logger_manager_mod.logger.warning("warning-visibility-probe")
        finally:
            for handler, stream in originals:
                handler.setStream(stream)

        self.assertIn("warning-visibility-probe", stderr_buf.getvalue())
        self.assertNotIn("warning-visibility-probe", stdout_buf.getvalue())

    def test_logger_does_not_propagate_to_root(self):
        self.assertFalse(logger_manager_mod.logger.propagate)

    def test_log_filename_is_per_process(self):
        with tempfile.TemporaryDirectory() as folder:
            with patch.object(logger_manager_mod, "_log_dir", return_value=Path(folder)):
                path = logger_manager_mod._log_path()
        self.assertEqual(path.name, f"tiktok-recorder-{os.getpid()}.log")

    def test_file_handler_can_be_disabled_by_environment(self):
        with patch.dict(os.environ, {"TIKTOK_RECORDER_LOG_FILE": "0"}):
            self.assertIsNone(logger_manager_mod._make_file_handler())

    def test_unwritable_log_directory_keeps_stream_only_logging(self):
        with patch.object(logger_manager_mod, "_log_dir", return_value=None):
            self.assertIsNone(logger_manager_mod._make_file_handler())

    def test_rollover_failure_does_not_raise(self):
        with tempfile.TemporaryDirectory() as folder:
            handler = logger_manager_mod.SafeRotatingFileHandler(
                Path(folder) / "tiktok-recorder-test.log", encoding="utf-8"
            )
            try:
                with patch.object(
                    logging.handlers.RotatingFileHandler, "doRollover",
                    side_effect=OSError("locked by another process"),
                ), patch.object(logger_manager_mod.os, "replace", side_effect=OSError("locked")):
                    handler.doRollover()
                self.assertIsNotNone(handler.stream)
            finally:
                handler.close()


class RequestMetricsPenaltyTests(unittest.TestCase):
    def setUp(self):
        metrics.reset()

    def tearDown(self):
        metrics.reset()

    def test_slow_response_is_not_reapplied_to_later_clean_outcomes(self):
        metrics.record_outcome("api", 200, 6_000)
        self.assertEqual(metrics.snapshot()["adaptive_factor"], 1.5)

        for _ in range(5):
            metrics.record_outcome("api", 200, 10)

        snapshot = metrics.snapshot()
        self.assertLess(snapshot["adaptive_factor"], 1.5)
        self.assertGreaterEqual(snapshot["adaptive_factor"], 1.0)
        self.assertEqual(snapshot["rate_limit_hits"], 0)

    def test_each_slow_response_penalizes_only_once(self):
        metrics.record_outcome("api", 200, 6_000)
        metrics.record_outcome("api", 200, 6_000)
        self.assertAlmostEqual(metrics.snapshot()["adaptive_factor"], 2.25)

    def test_throttled_outcome_still_counts_and_penalizes(self):
        metrics.record_outcome("api", 429, 10)
        snapshot = metrics.snapshot()
        self.assertEqual(snapshot["rate_limit_hits"], 1)
        self.assertEqual(snapshot["adaptive_factor"], 1.5)


class EnumMessageTests(unittest.TestCase):
    def test_automatic_connection_message_has_single_period(self):
        message = str(Error.CONNECTION_CLOSED_AUTOMATIC)
        self.assertNotIn("..", message)
        self.assertIn("server. Try again", message)
        self.assertIn("2 minutes", message)


class UtilsTests(unittest.TestCase):
    def test_read_cookies_returns_empty_dict_when_file_is_missing(self):
        with patch("builtins.open", side_effect=FileNotFoundError):
            self.assertEqual(utils_mod.read_cookies(), {})

    def test_read_cookies_opens_with_utf8_encoding(self):
        opened = mock_open(read_data='{"session": "abc"}')
        with patch("builtins.open", opened):
            self.assertEqual(utils_mod.read_cookies(), {"session": "abc"})
        self.assertEqual(opened.call_args.kwargs.get("encoding"), "utf-8")


if __name__ == "__main__":
    unittest.main()
