"""Regressions for recording correctness, cleanup and lifecycle fixes.

All fixtures are synthetic FLV bytes and fake APIs: no network, no real
recordings, no cookies and no ffmpeg binary are required.
"""
import ssl
import subprocess
import tempfile
import threading
import time as realtime
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from tests._path import *  # noqa: F401,F403  (adds src/ to sys.path)

import core.tiktok_recorder as cr
import gui.recorder_service as rs
import utils.video_management as vm
from gui.recorder_service import (
    FlvTimestampNormalizer,
    RecordingJob,
    _is_retryable_network_error,
    _is_ssl_error,
)


FLV_HEADER = b"FLV\x01\x05\x00\x00\x00\x09" + b"\x00\x00\x00\x00"


def flv_tag(ts, data=b"abc", tag_type=18):
    size = len(data)
    header = bytes([
        tag_type,
        (size >> 16) & 0xFF, (size >> 8) & 0xFF, size & 0xFF,
        (ts >> 16) & 0xFF, (ts >> 8) & 0xFF, ts & 0xFF, (ts >> 24) & 0xFF,
        0, 0, 0,
    ])
    return header + data + (11 + size).to_bytes(4, "big")


def tag_timestamps(raw):
    stamps = []
    pos = 13
    while pos + 11 <= len(raw):
        size = (raw[pos + 1] << 16) | (raw[pos + 2] << 8) | raw[pos + 3]
        stamps.append(
            (raw[pos + 4] << 16) | (raw[pos + 5] << 8)
            | raw[pos + 6] | (raw[pos + 7] << 24)
        )
        pos += 11 + size + 4
    return stamps


def silent_logger():
    noop = lambda *args, **kwargs: None
    return SimpleNamespace(info=noop, warning=noop, error=noop, debug=noop,
                           exception=noop)


class DiskLimitTests(unittest.TestCase):
    def test_low_disk_space_detected_mid_stream(self):
        """The 30 s disk guard must be re-checked while chunks keep arriving."""
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")

            class Api:
                def download_live_stream(self, url):
                    for _ in range(40):
                        yield b"x" * 5000

            job = RecordingJob(username="creator", min_free_gb=1.0,
                               stall_timeout=600)
            clock = [1000.0]

            def fake_time():
                clock[0] += 10.0
                return clock[0]

            calls = [0]

            def fake_usage(path):
                calls[0] += 1
                free = 100.0 if calls[0] <= 2 else 0.0
                return SimpleNamespace(free=free * 1024 ** 3)

            with patch.object(rs, "time", SimpleNamespace(time=fake_time)), \
                 patch.object(rs.shutil, "disk_usage", side_effect=fake_usage), \
                 patch.object(job, "_convert", side_effect=lambda p: (p, True)):
                job._record_stream(Api(), "creator", "123",
                                   ["https://cdn/a.flv"], out)

            self.assertGreater(calls[0], 1, "disk check ran only once")
            self.assertTrue(job.stop_event.is_set())
            self.assertEqual(job.stats.status, "stopped")
            self.assertTrue(job.stats.message.startswith("Stopped: low disk space"))
            self.assertGreater(job.stats.bytes_written, 5000,
                               "guard must fire after the stream started")


class ConversionCleanupTests(unittest.TestCase):
    def test_failed_conversion_removes_partial_mp4(self):
        with tempfile.TemporaryDirectory() as folder:
            src = Path(folder) / "TK_creator_x_flv.mp4"
            src.write_bytes(b"FLVDATA")
            temp = Path(folder) / "TK_creator_x.tmp1.mp4"
            temp.write_bytes(b"PARTIAL")

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"PARTIAL")
                return SimpleNamespace(returncode=1, stderr=b"boom")

            with patch("gui.recorder_service.subprocess.run", side_effect=fake_run):
                job = RecordingJob(username="creator", ffmpeg_path="ffmpeg")
                final, ok = job._convert(str(src))

            self.assertFalse(ok)
            self.assertTrue(final.endswith(".flv"))
            self.assertTrue(Path(final).exists())
            self.assertFalse((Path(folder) / "TK_creator_x.mp4").exists())
            self.assertFalse(temp.exists())

    def test_decode_validation_failure_removes_partial_mp4(self):
        with tempfile.TemporaryDirectory() as folder:
            src = Path(folder) / "TK_creator_x_flv.mp4"
            src.write_bytes(b"FLVDATA")

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"BADMP4")
                return SimpleNamespace(returncode=0, stderr=b"")

            job = RecordingJob(username="creator", ffmpeg_path="ffmpeg")
            with patch("gui.recorder_service.subprocess.run", side_effect=fake_run), \
                 patch.object(job, "_decode_ok", return_value=False):
                final, ok = job._convert(str(src), validate=True)

            self.assertFalse(ok)
            self.assertTrue(final.endswith(".flv"))
            self.assertTrue(Path(final).exists())
            self.assertFalse((Path(folder) / "TK_creator_x.mp4").exists())

    def test_conversion_command_suppresses_banner(self):
        with tempfile.TemporaryDirectory() as folder:
            src = Path(folder) / "TK_creator_x_flv.mp4"
            src.write_bytes(b"FLVDATA")
            seen = []

            def fake_run(cmd, **kwargs):
                seen.append(cmd)
                Path(cmd[-1]).write_bytes(b"MP4")
                return SimpleNamespace(returncode=0, stderr=b"")

            with patch("gui.recorder_service.subprocess.run", side_effect=fake_run):
                job = RecordingJob(username="creator", ffmpeg_path="ffmpeg")
                job._convert(str(src))

            cmd = next(c for c in seen if "-movflags" in c)
            self.assertIn("-hide_banner", cmd)
            self.assertEqual(cmd[cmd.index("-loglevel") + 1], "error")
            # Remux/seek flags must be untouched.
            self.assertEqual(cmd[cmd.index("-fflags") + 1], "+genpts")
            self.assertEqual(cmd[cmd.index("-avoid_negative_ts") + 1], "make_zero")
            self.assertEqual(cmd[cmd.index("-movflags") + 1], "+faststart")


class _FakeHttpError(Exception):
    """Mimics requests' HTTPError carrying a response status code."""

    def __init__(self, status):
        super().__init__(
            f"{status} Client Error: Not Found for url: "
            "https://cdn.example/stream-hd.flv?sign=secret"
        )
        self.response = type("R", (), {"status_code": status})()


class FatalErrorNamingTests(unittest.TestCase):
    def test_404_after_capture_converts_instead_of_renaming(self):
        # Regression: creator ends the live abruptly; the reconnecting
        # download gets HTTP 404 and the captured footage was renamed to
        # .flv and never converted (invisible in the MP4-only library).
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")

            class Api:
                def download_live_stream(self, url):
                    yield b"x" * 5000
                    raise _FakeHttpError(404)

            job = RecordingJob(username="creator", stall_timeout=600)
            final = str(Path(folder) / "capture.mp4")
            with patch.object(job, "_convert", return_value=(final, True)) as convert:
                job._record_stream(Api(), "creator", "123", ["https://cdn/a.flv"], out)

            convert.assert_called_once()
            self.assertEqual(job.stats.status, "done")
            self.assertEqual(job.stats.output_file, final)
            self.assertFalse((Path(folder) / "capture.flv").exists())

    def test_404_before_any_data_reports_ended_with_no_data(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")

            class Api:
                def download_live_stream(self, url):
                    raise _FakeHttpError(404)
                    yield b""  # pragma: no cover - makes this a generator

            job = RecordingJob(username="creator", stall_timeout=600)
            with patch.object(job, "_convert") as convert:
                job._record_stream(Api(), "creator", "123", ["https://cdn/a.flv"], out)

            convert.assert_not_called()
            self.assertEqual(job.stats.status, "error")
            self.assertEqual(job.stats.message, "Stream ended with no data.")

    def test_404_on_first_cdn_rotates_when_nothing_captured_yet(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            tried = []

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    if url.endswith("a.flv"):
                        raise _FakeHttpError(404)
                        yield b""  # pragma: no cover
                    yield b"x" * 5000

            job = RecordingJob(username="creator", stall_timeout=600)
            final = str(Path(folder) / "capture.mp4")
            with patch.object(job, "_convert", return_value=(final, True)) as convert:
                job._record_stream(
                    Api(), "creator", "123",
                    ["https://cdn/a.flv", "https://cdn/b.flv"], out,
                )

            self.assertEqual(tried, ["https://cdn/a.flv", "https://cdn/b.flv"])
            convert.assert_called_once()
            self.assertEqual(job.stats.status, "done")

    def test_transient_5xx_rotates_and_still_converts_capture(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            tried = []

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    if url.endswith("a.flv"):
                        raise _FakeHttpError(503)
                        yield b""  # pragma: no cover
                    yield b"x" * 5000

            job = RecordingJob(username="creator", stall_timeout=600)
            final = str(Path(folder) / "capture.mp4")
            with patch.object(job, "_convert", return_value=(final, True)) as convert:
                job._record_stream(
                    Api(), "creator", "123",
                    ["https://cdn/a.flv", "https://cdn/b.flv"], out,
                )

            self.assertEqual(tried, ["https://cdn/a.flv", "https://cdn/b.flv"])
            convert.assert_called_once()
            self.assertEqual(job.stats.status, "done")

    def test_fatal_stream_error_renames_partial_capture(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            payload = b"x" * 5000

            class BoomApi:
                def download_live_stream(self, url):
                    yield payload
                    raise RuntimeError("decoder died")

            job = RecordingJob(username="creator", stall_timeout=600)
            job._record_stream(BoomApi(), "creator", "123",
                               ["https://cdn/a.flv"], out)

            honest = Path(folder) / "capture.flv"
            self.assertFalse(Path(out).exists())
            self.assertEqual(honest.read_bytes(), payload)
            self.assertEqual(job.stats.output_file, str(honest))
            self.assertEqual(job.stats.status, "error")


class CliDurationTests(unittest.TestCase):
    def test_cli_duration_not_reset_on_cdn_rotation(self):
        with tempfile.TemporaryDirectory() as folder:
            recorder = cr.TikTokRecorder.__new__(cr.TikTokRecorder)
            defaults = dict(
                use_tikrec=False, _profile=None, _pacing=None, _proxy=None,
                _cookies=None, _api_proxy=None, url=None, user="u", room_id="1",
                mode=cr.Mode.MANUAL, automatic_interval=1, duration=10,
                output=folder, bitrate=None, ffmpeg_path=None,
                use_telegram=False, sec_uid="s",
            )
            for key, value in defaults.items():
                setattr(recorder, key, value)

            class Api:
                def resolve_stream(self, room_id, user=None):
                    return (True, {}, [])

                def download_live_stream(self, url):
                    if url.endswith("a.flv"):
                        yield b"x" * 100  # below minimum -> rotate CDN
                    else:
                        for _ in range(50):
                            yield b"x" * 5000

            recorder.tiktok = Api()
            clock = [0.0]

            def fake_time():
                clock[0] += 1.0
                return clock[0]

            fake_time_module = SimpleNamespace(
                time=fake_time, sleep=lambda seconds: None,
                strftime=realtime.strftime, localtime=realtime.localtime,
            )
            with patch("core.tiktok_recorder.time", fake_time_module), \
                 patch("core.tiktok_recorder.logger", silent_logger()), \
                 patch("core.tiktok_recorder.VideoManagement.convert_flv_to_mp4"):
                recorder.start_recording(
                    "u", "1",
                    live_urls=[{"url": "https://cdn/a.flv"},
                               {"url": "https://cdn/b.flv"}],
                )

            # 1 session clock + ~10 chunk checks. A per-CDN reset reaches 13+.
            self.assertLessEqual(clock[0], 11.0)


class VideoManagementTests(unittest.TestCase):
    def test_output_path_with_flv_in_directory(self):
        with tempfile.TemporaryDirectory() as folder:
            parent = Path(folder) / "archive_flv.mp4"
            parent.mkdir()
            src = parent / "TK_creator_x_flv.mp4"
            src.write_bytes(b"FLVDATA")
            seen = {}

            def fake_run(cmd, **kwargs):
                seen["out"] = cmd[-1]
                Path(cmd[-1]).write_bytes(b"MP4")
                return SimpleNamespace(returncode=0)

            with patch("utils.video_management.subprocess.run", side_effect=fake_run), \
                 patch("utils.video_management.logger", silent_logger()):
                vm.VideoManagement.convert_flv_to_mp4(src)

            self.assertEqual(seen["out"], str(parent / "TK_creator_x.mp4"))
            self.assertTrue((parent / "TK_creator_x.mp4").exists())
            self.assertFalse(src.exists())

    def test_removes_partial_output_on_failure(self):
        with tempfile.TemporaryDirectory() as folder:
            src = Path(folder) / "TK_creator_x_flv.mp4"
            src.write_bytes(b"FLVDATA")

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"PARTIAL")
                raise subprocess.CalledProcessError(1, cmd, stderr=b"boom")

            with patch("utils.video_management.subprocess.run", side_effect=fake_run), \
                 patch("utils.video_management.logger", silent_logger()):
                vm.VideoManagement.convert_flv_to_mp4(src)

            # Failed conversion preserves the raw capture under an honest
            # .flv name instead of leaving it masquerading as an MP4.
            self.assertFalse(src.exists())
            preserved = Path(folder) / "TK_creator_x.flv"
            self.assertEqual(preserved.read_bytes(), b"FLVDATA")
            self.assertFalse((Path(folder) / "TK_creator_x.mp4").exists())


class MalformedTagTests(unittest.TestCase):
    def test_malformed_tag_size_resyncs(self):
        good1 = flv_tag(1000)
        bad = bytes([9, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0, 0, 0, 0]) + b"junk"
        stream = FLV_HEADER + good1 + bad + flv_tag(1040) + flv_tag(1080)

        normalizer = FlvTimestampNormalizer()
        out = normalizer.feed(stream) + normalizer.finish()

        self.assertEqual(normalizer.tag_count, 3)
        self.assertEqual(tag_timestamps(out), [1000, 1040, 1080])
        self.assertEqual(out.count(b"FLV"), 1)


class StallTests(unittest.TestCase):
    def test_stall_rotates_cdn_between_chunks(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            tried = []
            clock = [0.0]

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    if url.endswith("a.flv"):
                        yield b"x" * 100
                        clock[0] += 20.0  # trickle: 20 s until the next chunk
                        yield b"x" * 100
                    else:
                        yield b"x" * 5000

            job = RecordingJob(username="creator", stall_timeout=5)
            with patch.object(rs, "time", SimpleNamespace(time=lambda: clock[0])), \
                 patch.object(job, "_convert", side_effect=lambda p: (p, True)):
                job._record_stream(
                    Api(), "creator", "123",
                    ["https://cdn/a.flv", "https://cdn/b.flv"], out,
                )

            self.assertEqual(tried,
                             ["https://cdn/a.flv", "https://cdn/b.flv"])


class OutputPathTests(unittest.TestCase):
    def test_gui_output_path_rejects_traversal(self):
        job = RecordingJob(username="creator", output_dir="ignored")
        for bad in ("../evil", "a/b", "a\\b", "..", ".", "", "x/../y", "a\x00b"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                job._build_output_path(bad)

        plain = RecordingJob(username="creator")
        name = plain._build_output_path("bad user!")
        self.addCleanup(lambda: Path(name).unlink(missing_ok=True))
        self.assertTrue(name.startswith("TK_baduser_"))
        self.assertEqual(Path(name).name, name)


class LifecycleTests(unittest.TestCase):
    def test_request_stop_sets_event_when_not_running(self):
        job = RecordingJob(username="creator")
        self.assertFalse(job.request_stop())
        self.assertTrue(job.stop_event.is_set())

    def test_concurrent_start_creates_single_thread(self):
        job = RecordingJob(username="creator")
        release = threading.Event()
        started = []

        def fake_run():
            started.append(1)
            release.wait(5)

        with patch.object(job, "_run", side_effect=fake_run):
            barrier = threading.Barrier(4)

            def worker():
                barrier.wait()
                job.start()

            threads = [threading.Thread(target=worker) for _ in range(4)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(timeout=5)
            release.set()
            if job.thread is not None:
                job.thread.join(timeout=5)

        self.assertEqual(len(started), 1)

    def test_automatic_stop_overrides_stale_error(self):
        job = RecordingJob(username="creator", mode="automatic",
                           automatic_interval=1)
        job.stats.status = "error"
        job.stop_event.set()
        with patch.object(job, "_wait_jittered", return_value=False):
            job._run_automatic()
        self.assertEqual(job.stats.status, "stopped")


class ChunkSplitEquivalenceTests(unittest.TestCase):
    def test_chunk_split_equivalence_across_reconnects(self):
        stream = (
            FLV_HEADER + flv_tag(0) + flv_tag(40)
            + FLV_HEADER + flv_tag(0) + flv_tag(40)
            + FLV_HEADER + flv_tag(0)
        )
        # The fixture has 2 + 2 + 1 = 5 tags and two reconnect headers.
        baseline = None
        for width in (1, 2, 3, 7, 13, 64, len(stream)):
            normalizer = FlvTimestampNormalizer()
            out = b"".join(
                normalizer.feed(stream[i:i + width])
                for i in range(0, len(stream), width)
            ) + normalizer.finish()
            if baseline is None:
                baseline = out
            self.assertEqual(out, baseline, f"chunk width {width}")
            self.assertEqual(normalizer.reconnects, 2, f"chunk width {width}")
        self.assertEqual(baseline.count(b"FLV"), 1)
        self.assertEqual(tag_timestamps(baseline), [0, 40, 80, 120, 160])

    def test_split_reconnect_header_after_partial_tag(self):
        first = FLV_HEADER + flv_tag(0) + flv_tag(40)
        partial = bytes([9, 0, 0, 200]) + b"\x00" * 11
        stream = first + partial + FLV_HEADER + flv_tag(0) + flv_tag(40)

        normalizer = FlvTimestampNormalizer()
        out = b"".join(normalizer.feed(stream[i:i + 1])
                       for i in range(len(stream))) + normalizer.finish()

        self.assertEqual(normalizer.reconnects, 1)
        self.assertEqual(out.count(b"FLV"), 1)
        self.assertEqual(tag_timestamps(out), [0, 40, 80, 120])


class TlsErrorClassificationTests(unittest.TestCase):
    def test_raw_and_wrapped_ssl_errors_are_retryable(self):
        raw = ssl.SSLError(
            "[SSL: DECRYPTION_FAILED_OR_BAD_RECORD_MAC] "
            "decryption failed or bad record mac (_ssl.c:2580)"
        )
        self.assertTrue(_is_retryable_network_error(raw))
        self.assertTrue(_is_ssl_error(raw))

        class ProtocolErrorLike(Exception):
            pass

        try:
            raise raw
        except ssl.SSLError as cause:
            wrapped = ProtocolErrorLike("connection interrupted")
            wrapped.__cause__ = cause
        self.assertTrue(_is_retryable_network_error(wrapped))
        self.assertTrue(_is_ssl_error(wrapped))

    def test_non_network_errors_are_not_retryable(self):
        self.assertFalse(_is_retryable_network_error(ValueError("bad frame")))
        # A plain application error merely mentioning ssl must stay fatal.
        self.assertFalse(_is_retryable_network_error(ValueError("ssl config missing")))
        self.assertFalse(_is_ssl_error(RuntimeError("decoder died")))

    def test_http_client_and_os_connection_errors_are_retryable(self):
        import http.client
        self.assertTrue(_is_retryable_network_error(http.client.IncompleteRead(b"x", 9)))
        self.assertTrue(_is_retryable_network_error(
            OSError("[SSL: WRONG_VERSION_NUMBER] wrong version number")))
        self.assertTrue(_is_retryable_network_error(ConnectionError("reset by peer")))


class TlsRetryIntegrationTests(unittest.TestCase):
    @staticmethod
    def _job(**kwargs):
        params = dict(username="creator", stall_timeout=600)
        params.update(kwargs)
        return RecordingJob(**params)

    def test_ssl_error_retries_reconnect_and_preserves_bytes(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            tried = []

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    yield b"x" * 5000
                    if len(tried) == 1:
                        raise ssl.SSLError(
                            "[SSL: DECRYPTION_FAILED_OR_BAD_RECORD_MAC] "
                            "decryption failed or bad record mac (_ssl.c:2580)"
                        )

            job = self._job()
            logs = []

            def on_event(kind, payload):
                if kind == "log":
                    logs.append(payload.get("message", ""))

            job.on_event = on_event
            with patch.object(job, "_wait_jittered", return_value=False), \
                 patch.object(job, "_convert", side_effect=lambda p: (p, True)):
                job._record_stream(Api(), "creator", "123",
                                   ["https://cdn/a.flv"], out)

            self.assertEqual(len(tried), 2)
            self.assertTrue(any("TLS connection interrupted" in m for m in logs))
            self.assertTrue(any("reconnecting" in m for m in logs))
            # Raw TLS/certificate details must not reach the user-facing log.
            self.assertFalse(any("DECRYPTION_FAILED" in m for m in logs))
            self.assertEqual(job.stats.status, "done")
            self.assertGreaterEqual(job.stats.bytes_written, 10_000)

    def test_wrapped_protocol_error_is_retried(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            tried = []

            class ProtocolErrorLike(Exception):
                pass

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    yield b"x" * 5000
                    if len(tried) == 1:
                        try:
                            raise ssl.SSLError("decryption failed or bad record mac")
                        except ssl.SSLError as cause:
                            wrapped = ProtocolErrorLike("connection interrupted")
                            wrapped.__cause__ = cause
                            raise wrapped

            job = self._job()
            logs = []
            job.on_event = lambda kind, payload: (
                logs.append(payload.get("message", "")) if kind == "log" else None
            )
            with patch.object(job, "_wait_jittered", return_value=False), \
                 patch.object(job, "_convert", side_effect=lambda p: (p, True)):
                job._record_stream(Api(), "creator", "123",
                                   ["https://cdn/a.flv"], out)

            self.assertEqual(len(tried), 2)
            self.assertTrue(any("TLS connection interrupted" in m for m in logs))
            self.assertEqual(job.stats.status, "done")

    def test_repeated_ssl_errors_rotate_cdn_after_cap(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            tried = []

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    yield b"x" * 100
                    if url.endswith("c.flv"):
                        yield b"x" * 5000  # final CDN succeeds
                        return
                    raise ssl.SSLError("handshake failure")

            job = self._job()
            logs = []
            job.on_event = lambda kind, payload: (
                logs.append(payload.get("message", "")) if kind == "log" else None
            )
            with patch.object(job, "_wait_jittered", return_value=False), \
                 patch.object(job, "_convert", side_effect=lambda p: (p, True)):
                job._record_stream(
                    Api(), "creator", "123",
                    ["https://cdn/a.flv", "https://cdn/b.flv", "https://cdn/c.flv"],
                    out,
                )

            self.assertEqual(tried.count("https://cdn/a.flv"), 5)
            self.assertEqual(tried.count("https://cdn/b.flv"), 5)
            self.assertEqual(tried[-1], "https://cdn/c.flv")
            self.assertTrue(any("trying next stream" in m for m in logs))
            self.assertEqual(job.stats.status, "done")

    def test_non_network_error_remains_fatal(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")

            class Api:
                def download_live_stream(self, url):
                    yield b"x" * 5000
                    raise ValueError("corrupt internal state")

            job = self._job()
            with patch.object(job, "_wait_jittered", return_value=False), \
                 patch.object(job, "_convert", side_effect=lambda p: (p, True)):
                job._record_stream(Api(), "creator", "123",
                                   ["https://cdn/a.flv"], out)

            self.assertEqual(job.stats.status, "error")
            self.assertIn("corrupt internal state", job.stats.message)


class PrefetchStreamTests(unittest.TestCase):
    """Auto-record right after a live check reuses freshly fetched stream URLs."""

    @staticmethod
    def _job(**kwargs):
        params = dict(username="creator", room_id="123", stall_timeout=600)
        params.update(kwargs)
        return RecordingJob(**params)

    class _Api:
        def __init__(self, alive=True):
            self.resolve_calls = []
            self._alive = alive
            self.closed = False

        def resolve_stream(self, room_id, user=None):
            self.resolve_calls.append(room_id)
            streams = [{"url": "https://cdn/fresh.flv"}] if self._alive else []
            return self._alive, {}, streams

        def close(self):
            self.closed = True

    def _run_once(self, job, api, **kwargs):
        captured = []

        def fake_record(api_, user, room_id, live_urls, output):
            captured.append((list(live_urls), output))

        with patch.object(job, "_api", return_value=api), \
             patch.object(job, "_record_stream", side_effect=fake_record):
            job._run_once()
        return captured

    def test_fresh_prefetch_skips_resolve_stream(self):
        job = self._job(
            prefetched_streams=[{"url": "https://cdn/prefetched.flv", "label": "sd"}],
            prefetched_at=realtime.time(),
        )
        api = self._Api()
        captured = self._run_once(job, api)
        self.assertEqual(api.resolve_calls, [])
        self.assertEqual(captured[0][0], ["https://cdn/prefetched.flv"])

    def test_stale_prefetch_falls_back_to_resolve(self):
        job = self._job(
            prefetched_streams=[{"url": "https://cdn/old.flv"}],
            prefetched_at=realtime.time() - 60.0,
        )
        api = self._Api()
        captured = self._run_once(job, api)
        self.assertEqual(api.resolve_calls, ["123"])
        self.assertEqual(captured[0][0], ["https://cdn/fresh.flv"])

    def test_expired_prefetch_urls_trigger_one_refetch(self):
        job = self._job(
            prefetched_streams=[{"url": "https://cdn/expired.flv"}],
            prefetched_at=realtime.time(),
        )
        api = self._Api()
        calls = []

        def fail_once(api_, user, room_id, live_urls, output):
            calls.append(list(live_urls))
            if len(calls) == 1:
                from utils.custom_exceptions import LiveNotFound
                raise LiveNotFound("stream gone")
            calls.append("recorded:" + ",".join(live_urls))

        with patch.object(job, "_api", return_value=api), \
             patch.object(job, "_record_stream", side_effect=fail_once):
            job._run_once()
        # Used the prefetch first, hit an expired URL, resolved exactly once
        # and recorded with the fresh URL — no "not live" false failure.
        self.assertEqual(calls[0], ["https://cdn/expired.flv"])
        self.assertEqual(api.resolve_calls, ["123"])
        self.assertEqual(calls[1], ["https://cdn/fresh.flv"])

    def test_no_prefetch_resolves_normally(self):
        job = self._job()
        api = self._Api()
        self._run_once(job, api)
        self.assertEqual(api.resolve_calls, ["123"])

    def test_fresh_prefetch_trusted_within_window(self):
        # Within the 30 s freshness window the job trusts the URLs from the
        # preceding live check even though resolve_stream would already say
        # offline; the recorder's connect-ended handling stops the capture.
        job = self._job(
            prefetched_streams=[{"url": "https://cdn/just-ended.flv"}],
            prefetched_at=realtime.time(),
        )
        api = self._Api(alive=False)
        captured = self._run_once(job, api)
        self.assertEqual(api.resolve_calls, [])
        self.assertEqual(captured[0][0], ["https://cdn/just-ended.flv"])


if __name__ == "__main__":
    unittest.main()
