"""Regressions for fix batch R1 (recorder_service).

Covers: per-track FLV timestamps, payload false-reconnects / finish(),
CDN failover after a usable segment, signed-URL refresh on stall,
HLS/RTMP filtering, ffmpeg genpts placement, and honest-rename uniquify.
All fixtures are synthetic; no network or ffmpeg binary is required
except where subprocess.run is patched.
"""
import tempfile
import time as realtime
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from tests._path import *  # noqa: F401,F403

import gui.recorder_service as rs
from gui.recorder_service import FlvTimestampNormalizer, RecordingJob
from utils.custom_exceptions import LiveNotFound


HDR = b"FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"
FAKE_FLV_HEADER = b"FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"


def flv_tag(ts, data=b"abc", tag_type=18):
    size = len(data)
    return bytes([
        tag_type,
        (size >> 16) & 0xFF, (size >> 8) & 0xFF, size & 0xFF,
        (ts >> 16) & 0xFF, (ts >> 8) & 0xFF, ts & 0xFF, (ts >> 24) & 0xFF,
        0, 0, 0,
    ]) + data + (11 + size).to_bytes(4, "big")


def big_tag(ts, size=3000):
    return flv_tag(ts, b"x" * size, 18)


def tag_timestamps(raw):
    stamps = []
    pos = 13
    while pos + 11 <= len(raw):
        size = (raw[pos + 1] << 16) | (raw[pos + 2] << 8) | raw[pos + 3]
        if pos + 11 + size + 4 > len(raw):
            break
        stamps.append(
            (raw[pos + 4] << 16) | (raw[pos + 5] << 8)
            | raw[pos + 6] | (raw[pos + 7] << 24)
        )
        pos += 11 + size + 4
    return stamps


class _FakeHttpError(Exception):
    """Mimics requests' HTTPError carrying a response status code."""

    def __init__(self, status):
        super().__init__(
            f"{status} Client Error: Not Found for url: "
            "https://cdn.example/stream-hd.flv?sign=secret"
        )
        self.response = type("R", (), {"status_code": status})()


def fake_convert(path, **_kwargs):
    source = Path(path)
    final = source.with_name(source.stem.replace("_flv", "") + ".mp4")
    final.write_bytes(source.read_bytes())
    return str(final), True


class PerTrackTimestampTests(unittest.TestCase):
    def test_equal_cross_track_timestamps_are_not_bumped(self):
        normalizer = FlvTimestampNormalizer()
        stream = (
            HDR
            + flv_tag(0, tag_type=9)
            + flv_tag(0, tag_type=8)
            + flv_tag(40, tag_type=9)
            + flv_tag(40, tag_type=8)
        )
        out = normalizer.feed(stream) + normalizer.finish()
        self.assertEqual(tag_timestamps(out), [0, 0, 40, 40])
        self.assertEqual(normalizer.splices, 0)

    def test_same_type_equal_timestamps_still_bump(self):
        normalizer = FlvTimestampNormalizer()
        out = normalizer.feed(HDR + flv_tag(0, tag_type=9) + flv_tag(0, tag_type=9))
        self.assertEqual(tag_timestamps(out), [0, 40])

    def test_same_type_regression_after_reconnect_stays_increasing(self):
        # Preserves the deliberate post-reconnect behaviour: same-type tags
        # sharing a restarted clock must never repeat a DTS.
        normalizer = FlvTimestampNormalizer()
        stream = (
            HDR + flv_tag(0) + flv_tag(40)
            + HDR + flv_tag(0) + flv_tag(0) + flv_tag(40)
        )
        out = normalizer.feed(stream) + normalizer.finish()
        stamps = tag_timestamps(out)
        self.assertTrue(all(b > a for a, b in zip(stamps, stamps[1:])), stamps)


class PayloadReconnectTests(unittest.TestCase):
    def test_flv_header_inside_complete_tag_payload_is_not_reconnect(self):
        normalizer = FlvTimestampNormalizer()
        payload = FAKE_FLV_HEADER + b"hello"
        out = normalizer.feed(HDR + flv_tag(0, payload) + flv_tag(40)) + normalizer.finish()
        self.assertEqual(normalizer.reconnects, 0)
        self.assertEqual(tag_timestamps(out), [0, 40])
        self.assertIn(payload, out)

    def test_payload_header_then_real_reconnect_both_handled(self):
        normalizer = FlvTimestampNormalizer()
        payload = FAKE_FLV_HEADER + b"hello"
        stream = HDR + flv_tag(0, payload) + flv_tag(40) + HDR + flv_tag(0)
        out = normalizer.feed(stream) + normalizer.finish()
        self.assertEqual(normalizer.reconnects, 1)
        self.assertEqual(tag_timestamps(out), [0, 40, 80])

    def test_finish_emits_complete_tags_behind_partial_header_tail(self):
        normalizer = FlvTimestampNormalizer()
        out = normalizer.feed(HDR + flv_tag(0) + flv_tag(40) + b"FLV")
        out += normalizer.finish()
        self.assertEqual(tag_timestamps(out), [0, 40])

    def test_finish_emits_complete_tags_behind_partial_header_fragment(self):
        normalizer = FlvTimestampNormalizer()
        out = normalizer.feed(HDR + flv_tag(0) + flv_tag(40) + b"FL")
        out += normalizer.finish()
        self.assertEqual(tag_timestamps(out), [0, 40])

    def test_reconnect_inside_stale_partial_tag_still_detected(self):
        # The genuine case the old scan-first code protected: a partial tag
        # whose declared size reaches into the next connection.
        normalizer = FlvTimestampNormalizer()
        out = normalizer.feed(HDR + flv_tag(0) + flv_tag(40))
        partial = bytes([9, 0, 0, 200]) + b"\x00" * 11
        out += normalizer.feed(partial)
        out += normalizer.feed(HDR + flv_tag(0) + flv_tag(40))
        out += normalizer.finish()
        self.assertEqual(normalizer.reconnects, 1)
        self.assertEqual(tag_timestamps(out), [0, 40, 80, 120])


class CdnFailoverTests(unittest.TestCase):
    def _run(self, api, urls, folder):
        out = str(Path(folder) / "capture_flv.mp4")
        job = RecordingJob(username="creator", stall_timeout=600)
        with patch.object(job, "_convert", side_effect=fake_convert):
            job._record_stream(api, "creator", "123", urls, out)
        return job

    def test_http_error_after_usable_segment_rotates(self):
        for status in (403, 429, 503):
            with self.subTest(status=status), tempfile.TemporaryDirectory() as folder:
                tried = []

                class Api:
                    def download_live_stream(self, url):
                        tried.append(url)
                        if url.endswith("a.flv"):
                            yield HDR + big_tag(0) + big_tag(40)
                            raise _FakeHttpError(status)
                        yield HDR + big_tag(100000) + big_tag(100040)

                job = self._run(Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], folder)
                self.assertEqual(tried, ["https://cdn/a.flv", "https://cdn/b.flv"])
                self.assertEqual(job.stats.status, "done")

    def test_all_candidates_http_error_after_capture_still_converts(self):
        with tempfile.TemporaryDirectory() as folder:
            tried = []

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    yield HDR + big_tag(0) + big_tag(40)
                    raise _FakeHttpError(503)

            job = self._run(Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], folder)
            self.assertEqual(tried, ["https://cdn/a.flv", "https://cdn/b.flv"])
            self.assertEqual(job.stats.status, "done")
            self.assertTrue(Path(job.stats.output_file).exists())

    def test_stall_after_usable_segment_finishes_without_rotating(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            tried = []
            clock = [1000.0]

            class Api:
                def resolve_stream(self, room_id, user=None):
                    return True, {}, []

                def download_live_stream(self, url):
                    tried.append(url)
                    if url.endswith("a.flv"):
                        yield HDR + big_tag(0) + big_tag(40)
                        clock[0] += 60
                        yield big_tag(80)
                    else:
                        yield HDR + big_tag(100000) + big_tag(100040)

            job = RecordingJob(username="creator", stall_timeout=5)
            with patch.object(rs, "time", SimpleNamespace(time=lambda: clock[0])), \
                 patch.object(job, "_wait_jittered", return_value=False), \
                 patch.object(job, "_convert", side_effect=fake_convert):
                job._record_stream(Api(), "creator", "123",
                                   ["https://cdn/a.flv", "https://cdn/b.flv"], out)
            # Shipped v7.9.8 semantics (test_stuck_live_indicators): a stall
            # right after a healthy segment finishes to conversion instead
            # of rotating through remaining candidates. HTTP errors rotate.
            self.assertEqual(tried, ["https://cdn/a.flv"])
            self.assertEqual(job.stats.status, "done")
            self.assertTrue(Path(out).exists() or Path(job.stats.output_file).exists())

    def test_clean_eof_after_usable_segment_converts_without_rotating(self):
        with tempfile.TemporaryDirectory() as folder:
            tried = []

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    yield HDR + big_tag(0) + big_tag(40)

            job = self._run(Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], folder)
            self.assertEqual(tried, ["https://cdn/a.flv"])
            self.assertEqual(job.stats.status, "done")

    def test_404_after_capture_converts_without_rotating(self):
        with tempfile.TemporaryDirectory() as folder:
            tried = []

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    yield HDR + big_tag(0) + big_tag(40)
                    raise _FakeHttpError(404)

            job = self._run(Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], folder)
            self.assertEqual(tried, ["https://cdn/a.flv"])
            self.assertEqual(job.stats.status, "done")


class SignedUrlRefreshTests(unittest.TestCase):
    def _stalling_api(self, tried, clock, fresh_streams):
        class Api:
            def resolve_stream(self, room_id, user=None):
                return True, {}, fresh_streams

            def download_live_stream(self, url):
                tried.append(url)
                if url.endswith("a.flv"):
                    yield HDR + flv_tag(0, b"x" * 16)
                    clock[0] += 60
                    yield flv_tag(40, b"x" * 16)
                else:
                    yield HDR + big_tag(100000) + big_tag(100040)
        return Api()

    def _run_stall(self, api, clock, folder):
        out = str(Path(folder) / "capture_flv.mp4")
        job = RecordingJob(username="creator", stall_timeout=5)
        with patch.object(rs, "time", SimpleNamespace(time=lambda: clock[0])), \
             patch.object(job, "_wait_jittered", return_value=False), \
             patch.object(job, "_convert", side_effect=fake_convert):
            job._record_stream(api, "creator", "123",
                               ["https://cdn/a.flv", "https://cdn/old-b.flv"], out)
        return job

    def test_stall_while_live_replaces_remaining_with_fresh_signed_urls(self):
        with tempfile.TemporaryDirectory() as folder:
            tried = []
            clock = [1000.0]
            api = self._stalling_api(
                tried, clock, [{"url": "https://cdn/fresh.flv", "format": "flv"}]
            )
            self._run_stall(api, clock, folder)
            self.assertEqual(tried, ["https://cdn/a.flv", "https://cdn/fresh.flv"])

    def test_fresh_signed_urls_filtered_and_tried_urls_excluded(self):
        with tempfile.TemporaryDirectory() as folder:
            tried = []
            clock = [1000.0]
            api = self._stalling_api(tried, clock, [
                {"url": "https://cdn/a.flv", "format": "flv"},
                {"url": "https://cdn/live.m3u8", "format": "hls"},
                {"url": "rtmp://cdn/live", "format": "rtmp"},
                {"url": "https://cdn/fresh.flv", "format": "flv"},
            ])
            self._run_stall(api, clock, folder)
            self.assertEqual(tried, ["https://cdn/a.flv", "https://cdn/fresh.flv"])

    def test_stall_while_live_keeps_remaining_when_no_fresh_streams(self):
        with tempfile.TemporaryDirectory() as folder:
            tried = []
            clock = [1000.0]
            api = self._stalling_api(tried, clock, [])
            self._run_stall(api, clock, folder)
            self.assertEqual(tried, ["https://cdn/a.flv", "https://cdn/old-b.flv"])


class StreamFilterTests(unittest.TestCase):
    def _job(self, folder, **kwargs):
        params = dict(username="creator", room_id="123", output_dir=folder,
                      stall_timeout=600)
        params.update(kwargs)
        return RecordingJob(**params)

    @staticmethod
    def _capture(job, api):
        captured = []

        def fake_record(api_, user, room_id, live_urls, output):
            captured.append(list(live_urls))

        with patch.object(job, "_api", return_value=api), \
             patch.object(job, "_record_stream", side_effect=fake_record):
            job._run_once()
        return captured

    class _Api:
        def __init__(self, streams):
            self._streams = streams

        def resolve_stream(self, room_id, user=None):
            return True, {}, self._streams

        def close(self):
            pass

    def test_prefetched_hls_and_rtmp_filtered_before_recording(self):
        with tempfile.TemporaryDirectory() as folder:
            job = self._job(
                folder,
                prefetched_streams=[
                    {"url": "https://cdn/live.m3u8", "format": "hls"},
                    {"url": "rtmp://cdn/live", "format": "rtmp"},
                    {"url": "https://cdn/good.flv", "format": "flv"},
                ],
                prefetched_at=realtime.time(),
            )
            api = self._Api([{"url": "https://cdn/fresh.flv", "format": "flv"}])
            self.assertEqual(self._capture(job, api), [["https://cdn/good.flv"]])

    def test_resolved_streams_filter_format_scheme_and_path(self):
        with tempfile.TemporaryDirectory() as folder:
            job = self._job(folder)
            api = self._Api([
                {"url": "https://cdn/x.flv", "format": "hls"},
                {"url": "https://cdn/x.flv", "format": "rtmp"},
                {"url": "https://cdn/live.m3u8?token=1", "format": "flv"},
                {"url": "rtmp://cdn/live", "format": "flv"},
                {"url": "https://cdn/good.flv"},
                {"url": "https://cdn/also.flv", "format": "flv"},
            ])
            self.assertEqual(
                self._capture(job, api),
                [["https://cdn/good.flv", "https://cdn/also.flv"]],
            )

    def test_only_non_flv_streams_raise_live_not_found(self):
        with tempfile.TemporaryDirectory() as folder:
            job = self._job(folder)
            api = self._Api([
                {"url": "https://cdn/live.m3u8", "format": "hls"},
                {"url": "rtmp://cdn/live", "format": "rtmp"},
            ])
            with patch.object(job, "_api", return_value=api), \
                 patch.object(job, "_record_stream") as record:
                with self.assertRaises(LiveNotFound):
                    job._run_once()
            record.assert_not_called()

    def test_record_stream_directly_drops_non_flv_urls(self):
        with tempfile.TemporaryDirectory() as folder:
            out = str(Path(folder) / "capture_flv.mp4")
            tried = []

            class Api:
                def download_live_stream(self, url):
                    tried.append(url)
                    yield HDR + big_tag(0) + big_tag(40)

            job = RecordingJob(username="creator", stall_timeout=600)
            with patch.object(job, "_convert", side_effect=fake_convert):
                job._record_stream(
                    Api(), "creator", "123",
                    ["https://cdn/live.m3u8", "rtmp://cdn/live", "https://cdn/good.flv"],
                    out,
                )
            self.assertEqual(tried, ["https://cdn/good.flv"])


class ConversionCommandTests(unittest.TestCase):
    def test_genpts_is_input_option_before_i(self):
        with tempfile.TemporaryDirectory() as folder:
            src = Path(folder) / "TK_creator_x_flv.mp4"
            src.write_bytes(b"FLVDATA")
            seen = []

            def fake_run(cmd, **kwargs):
                seen.append(list(cmd))
                Path(cmd[-1]).write_bytes(b"MP4")
                return SimpleNamespace(returncode=0, stderr=b"")

            with patch("gui.recorder_service.subprocess.run", side_effect=fake_run):
                job = RecordingJob(username="creator", ffmpeg_path="ffmpeg")
                _final, ok = job._convert(str(src))
            self.assertTrue(ok)
            cmd = next(c for c in seen if "-movflags" in c)
            self.assertLess(cmd.index("-fflags"), cmd.index("-i"))
            self.assertEqual(cmd[cmd.index("-fflags") + 1], "+genpts")
            self.assertGreater(cmd.index("-avoid_negative_ts"), cmd.index("-i"))
            self.assertEqual(cmd[cmd.index("-avoid_negative_ts") + 1], "make_zero")


class HonestRenameTests(unittest.TestCase):
    def test_failed_conversion_uniquifies_existing_flv(self):
        with tempfile.TemporaryDirectory() as folder:
            src = Path(folder) / "TK_creator_x_flv.mp4"
            src.write_bytes(b"FLVDATA2")
            (Path(folder) / "TK_creator_x.flv").write_bytes(b"existing")

            def fake_run(cmd, **kwargs):
                Path(cmd[-1]).write_bytes(b"PARTIAL")
                return SimpleNamespace(returncode=1, stderr=b"boom")

            with patch("gui.recorder_service.subprocess.run", side_effect=fake_run):
                job = RecordingJob(username="creator", ffmpeg_path="ffmpeg")
                final, ok = job._convert(str(src))
            self.assertFalse(ok)
            self.assertTrue(final.endswith("_1.flv"), final)
            self.assertEqual(Path(folder, "TK_creator_x.flv").read_bytes(), b"existing")
            self.assertEqual(Path(final).read_bytes(), b"FLVDATA2")
            self.assertFalse(src.exists())
            self.assertFalse((Path(folder) / "TK_creator_x.mp4").exists())

    def test_failed_conversion_without_collision_keeps_plain_flv_name(self):
        with tempfile.TemporaryDirectory() as folder:
            src = Path(folder) / "TK_creator_x_flv.mp4"
            src.write_bytes(b"FLVDATA")

            def fake_run(cmd, **kwargs):
                return SimpleNamespace(returncode=1, stderr=b"boom")

            with patch("gui.recorder_service.subprocess.run", side_effect=fake_run):
                job = RecordingJob(username="creator", ffmpeg_path="ffmpeg")
                final, ok = job._convert(str(src))
            self.assertFalse(ok)
            self.assertTrue(final.endswith("TK_creator_x.flv"), final)
            self.assertEqual(Path(final).read_bytes(), b"FLVDATA")

    def test_fatal_stream_error_uniquifies_existing_flv(self):
        with tempfile.TemporaryDirectory() as folder:
            out = Path(folder) / "capture_flv.mp4"
            (Path(folder) / "capture.flv").write_bytes(b"existing")
            payload = b"y" * 5000

            class Api:
                def download_live_stream(self, url):
                    yield payload
                    raise RuntimeError("decoder died")

            job = RecordingJob(username="creator", stall_timeout=600)
            job._record_stream(Api(), "creator", "123", ["https://cdn/a.flv"], str(out))
            self.assertEqual(job.stats.status, "error")
            self.assertFalse(out.exists())
            self.assertEqual((Path(folder) / "capture.flv").read_bytes(), b"existing")
            self.assertEqual((Path(folder) / "capture_1.flv").read_bytes(), payload)
            self.assertEqual(job.stats.output_file, str(Path(folder) / "capture_1.flv"))


if __name__ == "__main__":
    unittest.main()
