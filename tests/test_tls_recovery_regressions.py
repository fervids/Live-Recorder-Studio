"""End-to-end TLS recovery regressions (synthetic, offline, isolated).

Reproduces the user-visible failure
``Recording error: [SSL: DECRYPTION_FAILED_OR_BAD_RECORD_MAC] ...`` with raw
``ssl.SSLError`` objects and proves the recorder/proxy recover without turning
a transport blip into a fatal recording error or leaking TLS details.
"""
import atexit
import os
import shutil
import ssl
import tempfile
import threading
import unittest
from pathlib import Path
from unittest.mock import patch

# Redirect app data and disable file logging before any application import.
os.environ["TIKTOK_RECORDER_LOG_FILE"] = "0"
if not os.environ.get("TIKTOK_RECORDER_DATA_DIR"):
    _AUDIT_DIR = tempfile.mkdtemp(prefix="agent9-tls-")
    os.environ["TIKTOK_RECORDER_DATA_DIR"] = _AUDIT_DIR
    atexit.register(shutil.rmtree, _AUDIT_DIR, ignore_errors=True)

from tests._path import *  # noqa: E402,F401,F403  (adds src/ to sys.path)

import requests  # noqa: E402
import urllib3.exceptions as u3e  # noqa: E402
from http_utils.http_client import is_transient_transport_error  # noqa: E402
from gui.recorder_service import RecordingJob  # noqa: E402
from gui.webapp import stream as stream_mod  # noqa: E402


TLS_TEXT = (
    "[SSL: DECRYPTION_FAILED_OR_BAD_RECORD_MAC] "
    "decryption failed or bad record mac (0xDEADBEEFCAFEBABE, _ssl.c:2580)"
)
USER_FACING = ("log", "error", "warn", "warning", "success")


def ssl_error(text=TLS_TEXT):
    return ssl.SSLError(text)


def flv_header():
    return b"FLV\x01\x05\x00\x00\x00\x09" + b"\x00\x00\x00\x00"


def flv_tag(ts, data=b"x" * 3000, tag_type=18):
    size = len(data)
    return bytes([
        tag_type,
        (size >> 16) & 0xFF, (size >> 8) & 0xFF, size & 0xFF,
        (ts >> 16) & 0xFF, (ts >> 8) & 0xFF, ts & 0xFF, (ts >> 24) & 0xFF,
        0, 0, 0,
    ]) + data + (11 + size).to_bytes(4, "big")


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


def fake_convert(path, **_kwargs):
    """Stand in for ffmpeg: rename the raw capture to an .mp4 stand-in."""
    source = Path(path)
    final = source.with_name(source.stem.replace("_flv", "") + ".mp4")
    final.write_bytes(source.read_bytes())
    return str(final), True


def run_bounded(job, api, urls, output, timeout=3.0):
    """ Drive the synchronous recorder with a hard deadline (anti-hang guard). """
    result = {}

    def target():
        try:
            result["value"] = job._record_stream(
                api, "creator", "123", list(urls), str(output)
            )
        except BaseException as exc:  # re-raised on the test thread
            result["exc"] = exc

    thread = threading.Thread(target=target, daemon=True, name="tls-recording-test")
    thread.start()
    thread.join(timeout)
    if thread.is_alive():
        raise AssertionError("_record_stream did not finish within the deadline")
    if "exc" in result:
        raise result["exc"]
    return result.get("value")


class TransportClassifierTests(unittest.TestCase):
    def test_raw_wrapped_and_requests_ssl_errors_are_transient(self):
        raw = ssl_error()
        try:
            raise raw
        except ssl.SSLError as cause:
            proto = u3e.ProtocolError("connection broken mid-stream")
            proto.__cause__ = cause
            requests_wrapped = requests.exceptions.SSLError("HTTPS pool failure")
            requests_wrapped.__cause__ = cause

            class UnknownWrapper(Exception):
                pass

            unknown = UnknownWrapper("connection interrupted")
            unknown.__cause__ = cause

        for error in (raw, proto, requests_wrapped, unknown):
            with self.subTest(error=type(error).__name__):
                self.assertTrue(is_transient_transport_error(error))

    def test_disk_and_configuration_errors_are_not_transient(self):
        for error in (
            ValueError("bad frame"),
            OSError("disk full"),
            OSError("[SSL: WRONG_VERSION_NUMBER] on disk image"),
            requests.exceptions.InvalidURL("ssl://bad"),
            None,
        ):
            with self.subTest(error=error):
                self.assertFalse(is_transient_transport_error(error))


class RecordingTlsTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.output = Path(self.tmp.name) / "TK_creator_x_flv.mp4"

    def _job(self, on_event=None):
        job = RecordingJob(username="creator", stall_timeout=600)
        events = []

        def emit(kind, payload):
            events.append((kind, str(payload.get("message", ""))))
            if on_event is not None:
                on_event(kind, payload)

        job.on_event = emit
        wait_patcher = patch.object(job, "_wait_jittered", return_value=False)
        wait_patcher.start()
        self.addCleanup(wait_patcher.stop)
        return job, events

    @staticmethod
    def _user_facing_messages(events):
        return [message for kind, message in events if kind in USER_FACING]

    def _assert_no_tls_details(self, messages):
        forbidden = ("DECRYPTION_FAILED", "DEADBEEF", "_ssl.c", "bad record mac")
        for message in messages:
            for marker in forbidden:
                self.assertNotIn(marker, message, message)

    def test_ssl_blip_retries_without_fatal_error_event(self):
        attempts = []

        class Api:
            def download_live_stream(self, url):
                attempts.append(url)
                if len(attempts) == 1:
                    yield flv_header() + flv_tag(1000)
                    raise ssl_error()
                yield flv_tag(1040) + flv_tag(1080)

        job, events = self._job()
        convert_patcher = patch.object(job, "_convert", side_effect=fake_convert)
        convert_patcher.start()
        self.addCleanup(convert_patcher.stop)

        run_bounded(job, Api(), ["https://cdn/a.flv"], self.output)

        self.assertEqual(len(attempts), 2)
        self.assertFalse([msg for kind, msg in events if kind == "error"])
        messages = self._user_facing_messages(events)
        self.assertTrue(any("TLS connection interrupted" in m for m in messages))
        self.assertTrue(any("reconnecting" in m for m in messages))
        self._assert_no_tls_details(messages)
        self.assertEqual(job.stats.status, "done")
        self.assertGreater(job.stats.bytes_written, 4096)
        final = self.output.with_name("TK_creator_x.mp4")
        self.assertTrue(final.exists())

    def test_repeated_ssl_failures_hit_cap_and_rotate_cdn(self):
        attempts = []

        class Api:
            def download_live_stream(self, url):
                attempts.append(url)
                if url.endswith("c.flv"):
                    yield flv_header() + flv_tag(0) + flv_tag(40) + flv_tag(80)
                    return
                # Keep this CDN below the 4096-byte "usable capture" threshold
                # so the retry cap must rotate instead of finalizing early.
                yield flv_header() + flv_tag(0, b"x" * 16)
                raise ssl.SSLError("TLS handshake failure")

        job, events = self._job()
        convert_patcher = patch.object(job, "_convert", side_effect=fake_convert)
        convert_patcher.start()
        self.addCleanup(convert_patcher.stop)

        run_bounded(
            job, Api(),
            ["https://cdn/a.flv", "https://cdn/b.flv", "https://cdn/c.flv"],
            self.output,
        )

        self.assertEqual(attempts.count("https://cdn/a.flv"), 5)
        self.assertEqual(attempts.count("https://cdn/b.flv"), 5)
        self.assertEqual(attempts.count("https://cdn/c.flv"), 1)
        self.assertFalse([msg for kind, msg in events if kind == "error"])
        messages = self._user_facing_messages(events)
        self.assertTrue(any("trying next stream" in m for m in messages))
        self._assert_no_tls_details(messages)
        self.assertEqual(job.stats.status, "done")
        # Earlier CDN segments are appended (not truncated away) and spliced
        # onto one continuous timeline before the healthy final segment.
        self.assertEqual(
            tag_timestamps(final_bytes(self.output)), [40 * i for i in range(13)]
        )

    def test_retry_cap_after_usable_bytes_still_rotates_instead_of_finishing(self):
        """A capped CDN must rotate even when its retries accumulated bytes.

        This is the user-visible variant of the cap bug: each retry yields a
        full FLV tag before the TLS failure, so ``bytes_written`` crosses the
        4096-byte "usable capture" threshold while ``network_retries`` also
        reaches the cap. The recorder must try the next CDN, not declare the
        broken CDN a completed recording.
        """
        attempts = []

        class Api:
            def download_live_stream(self, url):
                attempts.append(url)
                if url.endswith("b.flv"):
                    yield flv_header() + flv_tag(200) + flv_tag(240)
                    return
                yield flv_header() + flv_tag(0)
                raise ssl.SSLError("TLS handshake failure")

        job, _events = self._job()
        convert_patcher = patch.object(job, "_convert", side_effect=fake_convert)
        convert_patcher.start()
        self.addCleanup(convert_patcher.stop)

        run_bounded(
            job, Api(),
            ["https://cdn/a.flv", "https://cdn/b.flv"],
            self.output,
        )

        self.assertEqual(attempts.count("https://cdn/a.flv"), 5)
        self.assertIn("https://cdn/b.flv", attempts)

    def test_stop_during_ssl_recovery_is_a_truthful_stopped_status(self):
        attempts = []

        def stop_on_tls(kind, payload):
            if kind == "log" and "TLS connection interrupted" in str(payload):
                job.stop_event.set()

        job, events = self._job(on_event=stop_on_tls)
        convert_patcher = patch.object(job, "_convert", side_effect=fake_convert)
        convert_patcher.start()
        self.addCleanup(convert_patcher.stop)

        class Api:
            def download_live_stream(self, url):
                attempts.append(url)
                # Enough bytes to be worth converting when the stop is honoured.
                yield flv_header() + flv_tag(1000) + flv_tag(1040)
                raise ssl_error()

        run_bounded(job, Api(), ["https://cdn/a.flv"], self.output)

        self.assertEqual(len(attempts), 1)
        self.assertFalse([msg for kind, msg in events if kind == "error"])
        self.assertEqual(job.stats.status, "stopped")
        self.assertTrue(job.stats.message.startswith("Stopped"))
        self.assertTrue(self.output.with_name("TK_creator_x.mp4").exists())

    def test_ultimate_failure_keeps_raw_capture_under_honest_name(self):
        attempts = []

        class Api:
            def download_live_stream(self, url):
                attempts.append(url)
                if len(attempts) <= 2:
                    raise ssl_error("TLS handshake failure")
                yield flv_header() + flv_tag(0)
                raise ValueError("fatal decoder bug")

        job, events = self._job()
        convert = patch.object(job, "_convert", side_effect=fake_convert)
        convert.start()
        self.addCleanup(convert.stop)

        run_bounded(job, Api(), ["https://cdn/a.flv"], self.output)

        self.assertEqual(len(attempts), 3)
        self.assertEqual(job.stats.status, "error")
        self.assertIn("fatal decoder bug", job.stats.message)
        self.assertFalse(self.output.exists())
        honest = self.output.with_name("TK_creator_x.flv")
        self.assertTrue(honest.exists())
        self.assertEqual(job.stats.output_file, str(honest))
        self.assertGreater(len(honest.read_bytes()), 3000)
        errors = [msg for kind, msg in events if kind == "error"]
        self.assertTrue(any("fatal decoder bug" in m for m in errors))
        self._assert_no_tls_details(self._user_facing_messages(events))


def final_bytes(path):
    """Read the converted stand-in left by fake_convert()."""
    source = Path(path)
    return source.with_name(source.stem.replace("_flv", "") + ".mp4").read_bytes()


# ---------------------------------------------------------------------------
# Preview proxy
# ---------------------------------------------------------------------------

class _FakeResponse:
    status_code = 200

    def __init__(self, chunks):
        self.chunks = list(chunks)

    def __enter__(self):
        return self

    def __exit__(self, *_args):
        return False

    def raise_for_status(self):
        return None

    def iter_content(self, chunk_size):
        yield from self.chunks

    def close(self):
        return None


class _SslThenSuccessSession:
    def __init__(self, failure, chunks):
        self.entries = [failure, _FakeResponse(chunks)]
        self.gets = 0

    def get(self, *_args, **_kwargs):
        self.gets += 1
        entry = self.entries.pop(0) if self.entries else _FakeResponse([])
        if isinstance(entry, BaseException):
            raise entry
        return entry

    def close(self):
        return None


class PreviewTlsTests(unittest.TestCase):
    URL = "https://pull.tiktokcdn.com/live.flv"

    def test_ssl_blip_then_success_keeps_one_continuous_timeline(self):
        payload = flv_header() + flv_tag(1000, b"abc") + flv_tag(1040, b"abc")
        session = _SslThenSuccessSession(ssl_error(), [payload])
        written, delays = [], []

        def fake_wait(_should_stop, delay):
            delays.append(delay)
            return True

        with patch.object(stream_mod, "_session", return_value=session), \
             patch.object(stream_mod, "_wait_for_retry", side_effect=fake_wait):
            stream_mod.pipe_flv(
                self.URL, write=written.append, max_failures=3, retry_delay=0.01
            )

        raw = b"".join(written)
        self.assertEqual(session.gets, 2)
        self.assertEqual(tag_timestamps(raw), [1000, 1040])
        self.assertEqual(raw.count(b"FLV\x01"), 1)
        self.assertEqual(delays, [stream_mod._retry_delay_for(1)])
        self.assertNotIn(b"DEADBEEF", raw)

    def test_should_stop_cancels_backoff_before_second_attempt(self):
        payload = flv_header() + flv_tag(1000, b"abc")
        session = _SslThenSuccessSession(ssl_error(), [payload])
        stop = threading.Event()
        written = []

        def cancel(_should_stop, _delay):
            stop.set()
            return False

        with patch.object(stream_mod, "_session", return_value=session), \
             patch.object(stream_mod, "_wait_for_retry", side_effect=cancel):
            stream_mod.pipe_flv(
                self.URL, write=written.append, should_stop=stop,
                max_failures=10, retry_delay=1.0,
            )

        self.assertEqual(session.gets, 1)
        self.assertEqual(written, [])

    def test_wait_for_retry_observes_stop_during_sleep(self):
        stop = threading.Event()

        def fake_sleep(_seconds):
            stop.set()

        with patch.object(stream_mod.time, "sleep", side_effect=fake_sleep):
            self.assertFalse(stream_mod._wait_for_retry(stop, 0.3))


if __name__ == "__main__":
    unittest.main()
