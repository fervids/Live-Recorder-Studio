"""Resilience regressions: short blips must not become visible gaps or lost frames.

Covers the reported symptom (preview/recording loses the feed for a few
hundred milliseconds, buffers, then resumes) at every layer:

* recording reconnects retry almost immediately instead of waiting ~2s,
* rotating CDNs appends to the same capture instead of truncating it,
* footage captured before every CDN failed is still saved,
* TLS failures refresh pooled API sessions before retrying,
* the preview proxy reconnects after a healthy EOF without a long pause and
  the browser players keep a real buffer reserve,
* media sessions are pooled so HLS segments reuse keep-alive connections.
"""
import ssl
import threading
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from tests._path import *  # noqa: F401,F403  (adds src/ to sys.path)

import core.tiktok_api as api_mod
import core.tiktok_recorder as cr
import gui.recorder_service as rs
from utils.custom_exceptions import UserLiveError
from gui.recorder_service import RecordingJob, _reconnect_delay
from gui.webapp import state as state_mod
from gui.webapp import stream as stream_mod
from gui.webapp.state import STATE
from tests._path import ROOT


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
        except BaseException as exc:  # re-raised on the test thread
            result["exc"] = exc

    thread = threading.Thread(target=target, daemon=True, name="resilience-recording-test")
    thread.start()
    thread.join(timeout)
    if thread.is_alive():
        raise AssertionError("_record_stream did not finish within the deadline")
    if "exc" in result:
        raise result["exc"]
    return result.get("value")


class ReconnectDelayTests(unittest.TestCase):
    def test_backoff_starts_almost_immediately(self):
        self.assertEqual(_reconnect_delay(1), 0.1)
        self.assertAlmostEqual(_reconnect_delay(2), 0.2)
        self.assertAlmostEqual(_reconnect_delay(3), 0.4)
        self.assertLessEqual(_reconnect_delay(99), 2.0)


class RecordingContinuityTests(unittest.TestCase):
    def setUp(self):
        import tempfile

        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.output = Path(self.tmp.name) / "TK_creator_x_flv.mp4"
        self.final = self.output.with_name("TK_creator_x.mp4")

    def _job(self, waits):
        job = RecordingJob(username="creator", stall_timeout=600)

        def fake_wait(seconds, *args, **kwargs):
            waits.append(seconds)
            return False

        patcher = patch.object(job, "_wait_jittered", side_effect=fake_wait)
        patcher.start()
        self.addCleanup(patcher.stop)
        convert = patch.object(job, "_convert", side_effect=fake_convert)
        convert.start()
        self.addCleanup(convert.stop)
        return job

    def test_cdn_rotation_appends_instead_of_truncating(self):
        attempts = []
        waits = []

        class Api:
            def download_live_stream(self, url):
                attempts.append(url)
                if url.endswith("a.flv"):
                    yield flv_header() + flv_tag(0) + flv_tag(40)
                    raise ssl.SSLError("TLS handshake failure")
                yield flv_header() + flv_tag(100000) + flv_tag(100040)

        job = self._job(waits)
        run_bounded(job, Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], self.output)

        self.assertEqual(attempts.count("https://cdn/a.flv"), 5)
        self.assertEqual(attempts.count("https://cdn/b.flv"), 1)
        # First reconnect is immediate, not the old fixed ~2s wait.
        self.assertEqual(waits[0], 0.1)
        self.assertTrue(all(delay <= 0.8 for delay in waits), waits)
        raw = self.final.read_bytes()
        self.assertEqual(raw.count(b"FLV\x01"), 1)
        stamps = tag_timestamps(raw)
        # 10 tags from the five failing attempts on a.flv, then b.flv spliced
        # on with no gap, duplicate header or reset timestamps.
        self.assertEqual(stamps, [40 * i for i in range(12)])
        self.assertEqual(job.stats.status, "done")
        self.assertGreater(job.stats.bytes_written, 30000)

    def test_all_cdns_interrupted_still_saves_captured_footage(self):
        attempts = []

        class Api:
            def download_live_stream(self, url):
                attempts.append(url)
                yield flv_header() + flv_tag(0) + flv_tag(40)
                raise ssl.SSLError("TLS handshake failure")

        job = self._job([])
        run_bounded(
            job, Api(),
            ["https://cdn/a.flv", "https://cdn/b.flv"], self.output,
        )

        self.assertEqual(attempts.count("https://cdn/a.flv"), 5)
        self.assertEqual(attempts.count("https://cdn/b.flv"), 5)
        self.assertTrue(self.final.exists())
        self.assertEqual(job.stats.status, "done")
        raw = self.final.read_bytes()
        self.assertEqual(raw.count(b"FLV\x01"), 1)
        self.assertGreater(len(tag_timestamps(raw)), 10)

    def test_tls_failure_refreshes_api_sessions_before_retry(self):
        attempts = []
        refreshes = []
        waits = []

        class Api:
            def _refresh_http_sessions(self):
                refreshes.append(True)
                return True

            def download_live_stream(self, url):
                attempts.append(url)
                yield flv_header() + flv_tag(0)
                if len(attempts) == 1:
                    raise ssl.SSLError("bad record mac")
                yield flv_tag(40)

        job = self._job(waits)
        run_bounded(job, Api(), ["https://cdn/a.flv"], self.output)

        self.assertEqual(len(attempts), 2)
        self.assertGreaterEqual(len(refreshes), 1)
        self.assertEqual(waits[0], 0.1)
        self.assertEqual(job.stats.status, "done")


class OutputLayoutTests(unittest.TestCase):
    def test_gui_recording_path_uses_per_creator_folder(self):
        import tempfile

        with tempfile.TemporaryDirectory() as folder:
            job = RecordingJob(username="creator", output_dir=folder)
            path = Path(job._build_output_path("Creator.Jr"))
            self.assertEqual(path.parent, Path(folder) / "Creator.Jr")
            self.assertTrue(path.parent.is_dir())
            self.assertTrue(path.name.startswith("TK_Creator.Jr_"))
            self.assertTrue(path.name.endswith("_flv.mp4"))


class AutomaticLifecycleTests(unittest.TestCase):
    """Automatic watching must not resurrect finished sessions as STARTING."""

    def _job(self, snapshots):
        job = RecordingJob(username="creator", mode="automatic", automatic_interval=1)

        def fake_wait(*_args, **_kwargs):
            snapshots.append((
                job.stats.status,
                job.stats.elapsed,
                job.stats.bytes_written,
                job.stats.output_file,
            ))
            return True  # stop after the first wait

        patcher = patch.object(job, "_wait_jittered", side_effect=fake_wait)
        patcher.start()
        self.addCleanup(patcher.stop)
        return job

    def test_offline_recheck_clears_stale_session_stats(self):
        snapshots = []
        job = self._job(snapshots)
        job.stats.status = "done"
        job.stats.elapsed = 2076.0
        job.stats.bytes_written = 272 * 1024 * 1024
        job.stats.output_file = "TK_creator_old_flv.mp4"
        with patch.object(job, "_run_once", side_effect=UserLiveError("not live")):
            job._run_automatic()
        # While watching offline the job is idle with zeroed counters — never
        # a phantom STARTING session carrying the last recording's numbers.
        self.assertEqual(snapshots, [("idle", 0, 0, "")])
        self.assertEqual(job.stats.status, "stopped")

    def test_finished_session_clears_stats_before_wait(self):
        snapshots = []
        job = self._job(snapshots)

        def fake_run_once():
            job.stats.status = "done"
            job.stats.elapsed = 2076.0
            job.stats.bytes_written = 272 * 1024 * 1024
            job.stats.output_file = "TK_creator_saved.mp4"

        with patch.object(job, "_run_once", side_effect=fake_run_once):
            job._run_automatic()
        self.assertEqual(snapshots, [("idle", 0, 0, "")])

    def test_run_once_starts_from_clean_counters(self):
        job = RecordingJob(username="creator", room_id="123", stall_timeout=600)
        job.stats.status = "done"
        job.stats.elapsed = 999.0
        job.stats.bytes_written = 555
        job.stats.output_file = "stale.mp4"
        captured = {}

        class Api:
            def resolve_stream(self, room_id, user=None):
                return True, {}, [{"url": "https://cdn/a.flv"}]

        def fake_record(api, user, room_id, live_urls, output):
            captured["stats"] = (
                job.stats.status, job.stats.elapsed, job.stats.bytes_written,
            )
            captured["output"] = job.stats.output_file

        with patch.object(job, "_api", return_value=Api()), \
             patch.object(job, "_record_stream", side_effect=fake_record):
            job._run_once()
        self.assertEqual(captured["stats"], ("starting", 0, 0))
        self.assertTrue(captured["output"].endswith("_flv.mp4"))
        self.assertNotIn("stale", captured["output"])


class StreamEndTests(unittest.TestCase):
    """A stall with the room offline ends the session now; a wedged CDN on a
    still-live room still rotates to the next candidate."""

    def setUp(self):
        import tempfile

        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.output = Path(self.tmp.name) / "TK_creator_x_flv.mp4"
        self.final = self.output.with_name("TK_creator_x.mp4")

    def _job(self):
        job = RecordingJob(username="creator", stall_timeout=5)
        patcher = patch.object(job, "_wait_jittered", return_value=False)
        patcher.start()
        self.addCleanup(patcher.stop)
        convert = patch.object(job, "_convert", side_effect=fake_convert)
        convert.start()
        self.addCleanup(convert.stop)
        return job

    def test_stall_with_room_offline_ends_without_rotating(self):
        clock = [1000.0]
        attempts, resolves = [], []

        class Api:
            def resolve_stream(self, room_id, user=None):
                resolves.append(room_id)
                return False, {}, []

            def download_live_stream(self, url):
                attempts.append(url)
                yield flv_header() + flv_tag(0) + flv_tag(40)
                clock[0] += 60
                yield flv_tag(80)

        job = self._job()
        with patch.object(rs, "time", SimpleNamespace(time=lambda: clock[0])):
            run_bounded(job, Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], self.output)

        self.assertEqual(attempts, ["https://cdn/a.flv"])
        self.assertEqual(resolves, ["123"])
        self.assertEqual(job.stats.status, "done")
        self.assertEqual(tag_timestamps(self.final.read_bytes()), [0, 40])

    def test_error_after_silence_with_room_offline_ends_without_rotating(self):
        clock = [1000.0]
        attempts, resolves = [], []

        class Api:
            def resolve_stream(self, room_id, user=None):
                resolves.append(room_id)
                return False, {}, []

            def download_live_stream(self, url):
                attempts.append(url)
                yield flv_header() + flv_tag(0) + flv_tag(40)
                clock[0] += 60
                raise ConnectionError("reset by peer")

        job = self._job()
        with patch.object(rs, "time", SimpleNamespace(time=lambda: clock[0])):
            run_bounded(job, Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], self.output)

        self.assertEqual(attempts, ["https://cdn/a.flv"])
        self.assertEqual(resolves, ["123"])
        self.assertEqual(job.stats.status, "done")
        self.assertEqual(tag_timestamps(self.final.read_bytes()), [0, 40])

    def test_stall_while_still_live_rotates_to_next_cdn(self):
        clock = [1000.0]
        attempts, resolves = [], []

        class Api:
            def resolve_stream(self, room_id, user=None):
                resolves.append(room_id)
                return True, {}, []

            def download_live_stream(self, url):
                attempts.append(url)
                if url.endswith("a.flv"):
                    # Below the usable-capture threshold, so a still-live stall
                    # must rotate to b.flv rather than finish on a.flv.
                    yield flv_header() + flv_tag(0, b"x" * 16)
                    clock[0] += 60
                    yield flv_tag(40, b"x" * 16)
                else:
                    yield flv_header() + flv_tag(100000) + flv_tag(100040)

        job = self._job()
        with patch.object(rs, "time", SimpleNamespace(time=lambda: clock[0])):
            run_bounded(job, Api(), ["https://cdn/a.flv", "https://cdn/b.flv"], self.output)

        self.assertEqual(attempts, ["https://cdn/a.flv", "https://cdn/b.flv"])
        self.assertEqual(resolves, ["123"])
        self.assertEqual(job.stats.status, "done")
        self.assertEqual(tag_timestamps(self.final.read_bytes()), [0, 40, 80])


class CliRotationTests(unittest.TestCase):
    def test_cli_rotation_appends_to_the_same_capture(self):
        import tempfile

        noop = lambda *args, **kwargs: None
        silent = SimpleNamespace(info=noop, warning=noop, error=noop, debug=noop)

        class Api:
            def resolve_stream(self, room_id, user=None):
                return True, {}, []

            def download_live_stream(self, url):
                if url.endswith("a.flv"):
                    yield flv_header() + flv_tag(0, b"x" * 16)
                else:
                    yield flv_header() + flv_tag(100000) + flv_tag(100040)
                    # The CLI recorder reconnects the same CDN after a clean
                    # EOF by design; end this fake stream like Ctrl+C would.
                    raise KeyboardInterrupt

        converted = []
        with tempfile.TemporaryDirectory() as folder:
            recorder = cr.TikTokRecorder.__new__(cr.TikTokRecorder)
            recorder.tiktok = Api()
            recorder.duration = None
            recorder.mode = cr.Mode.MANUAL
            recorder.bitrate = None
            recorder.ffmpeg_path = None
            recorder.use_telegram = False
            recorder.output = folder

            def fake_convert(path, *args, **kwargs):
                converted.append(Path(path).read_bytes())

            with patch.object(cr, "logger", silent), \
                 patch.object(cr.VideoManagement, "convert_flv_to_mp4", side_effect=fake_convert):
                recorder.start_recording(
                    "creator", "123",
                    live_urls=[{"url": "https://cdn/a.flv"}, {"url": "https://cdn/b.flv"}],
                )

            self.assertEqual(len(converted), 1)
            raw = converted[0]
            self.assertEqual(raw.count(b"FLV\x01"), 1)
            # The tiny first segment is preserved and the second spliced on.
            self.assertEqual(tag_timestamps(raw), [0, 40, 80])


class _FakeResponse:
    status_code = 200

    def __init__(self, chunks):
        self.chunks = list(chunks)

    def raise_for_status(self):
        return None

    def iter_content(self, chunk_size):
        yield from self.chunks

    def close(self):
        return None


class _SequenceSession:
    def __init__(self, responses):
        self.responses = list(responses)
        self.headers = {}
        self.gets = 0

    def get(self, *args, **kwargs):
        self.gets += 1
        chunks = self.responses.pop(0) if self.responses else []
        return _FakeResponse(chunks)

    def close(self):
        return None


class PreviewReconnectTests(unittest.TestCase):
    def test_healthy_eof_reconnects_without_a_long_pause(self):
        def tag(ts):
            data = b"abc"
            size = len(data)
            return bytes([
                18, 0, 0, size,
                (ts >> 16) & 0xFF, (ts >> 8) & 0xFF, ts & 0xFF, (ts >> 24) & 0xFF,
                0, 0, 0,
            ]) + data + (11 + size).to_bytes(4, "big")

        first = flv_header() + tag(1000) + tag(1040)
        second = flv_header() + tag(2000000) + tag(2000040)
        session = _SequenceSession([[first], [second], [b""], [b""]])
        written, delays = [], []

        def fake_wait(_should_stop, delay):
            delays.append(delay)
            return True

        with patch.object(stream_mod, "_session", return_value=session), \
             patch.object(stream_mod, "_wait_for_retry", side_effect=fake_wait):
            stream_mod.pipe_flv(
                "https://cdn.example/live.flv",
                write=written.append,
                reconnect=True,
                max_failures=2,
                # retry_delay intentionally omitted: the default must be fast.
            )

        self.assertGreaterEqual(len(delays), 1)
        self.assertAlmostEqual(delays[0], 0.1)
        raw = b"".join(written)
        self.assertEqual(raw.count(b"FLV\x01"), 1)
        self.assertEqual(tag_timestamps(raw), [1000, 1040, 1080, 1120])


class ScrubProxyQualityTests(unittest.TestCase):
    """Scrub previews must stay readable when zoomed, without losing the
    all-intra property that makes per-frame seeking instant."""

    def test_settings_are_near_native_and_versioned(self):
        self.assertEqual(state_mod.SCRUB_PROXY_SUFFIX, ".scrub-v2.mp4")
        self.assertEqual(state_mod.LEGACY_SCRUB_PROXY_SUFFIX, ".scrub.mp4")
        self.assertEqual(state_mod.SCRUB_PROXY_PORTRAIT_WIDTH, 720)
        self.assertEqual(state_mod.SCRUB_PROXY_LANDSCAPE_WIDTH, 1280)
        self.assertLessEqual(state_mod.SCRUB_PROXY_CRF, 24)
        self.assertEqual(state_mod.SCRUB_PROXY_PRESET, "veryfast")
        video = Path("TK_creator_x.mp4")
        proxy = state_mod.scrub_proxy_path(video)
        self.assertEqual(proxy.name, "TK_creator_x.scrub-v2.mp4")
        self.assertEqual(state_mod.scrub_proxy_source(proxy), video)

    def test_build_uses_all_intra_high_quality_command(self):
        import tempfile

        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        folder = Path(tmp.name)
        video = folder / "TK_creator_x.mp4"
        video.write_bytes(b"x" * 8192)
        legacy = video.with_name(video.stem + ".scrub.mp4")
        legacy.write_bytes(b"old-blurry-proxy")

        old_output_dir = STATE.settings.get("output_dir", "")
        STATE.settings["output_dir"] = str(folder)
        self.addCleanup(STATE.settings.__setitem__, "output_dir", old_output_dir)

        captured = {}

        def fake_run(cmd, *args, **kwargs):
            captured["cmd"] = list(cmd)
            Path(cmd[-1]).write_bytes(b"y" * 4096)
            return SimpleNamespace(returncode=0, stderr=b"")

        with patch.object(state_mod.subprocess, "run", side_effect=fake_run):
            self.assertTrue(STATE.build_scrub_proxy(str(video)))

        cmd = captured["cmd"]
        joined = " ".join(cmd)
        self.assertIn("min(1280,iw)", joined)
        self.assertIn("min(720,iw)", joined)
        self.assertIn("flags=lanczos", joined)
        self.assertEqual(cmd[cmd.index("-preset") + 1], "veryfast")
        self.assertEqual(cmd[cmd.index("-crf") + 1], "24")
        # Every frame remains a keyframe: per-frame seeks stay instant.
        self.assertEqual(cmd[cmd.index("-g") + 1], "1")
        self.assertTrue(state_mod.scrub_proxy_path(video).exists())
        self.assertTrue(state_mod.scrub_proxy_ready(video))
        # The superseded blurry proxy is reclaimed during the build's prune.
        self.assertFalse(legacy.exists())


class HumanRequestTests(unittest.TestCase):
    """Requests should look like one browser session having a visit, not a
    metronome of fresh connections with root referers."""

    def _api(self):
        from core.tiktok_api import TikTokAPI

        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        self.addCleanup(api.close)
        return api

    def test_room_info_uses_live_page_referer(self):
        api = self._api()
        seen = {}
        payload = {
            "status_code": 0,
            "data": {
                "status": "2",
                "stream_url": {"flv_pull_url": {"SD": "https://cdn.example/x.flv"}},
            },
        }

        def fake_get(url, kind=None, *args, **kwargs):
            seen["url"] = url
            seen["referer"] = kwargs.get("referer")
            return SimpleNamespace(status_code=200, headers={}, json=lambda: payload)

        api._get_browser = fake_get
        alive, _payload, _streams = api.resolve_stream("123", user="Creator")
        self.assertTrue(alive)
        self.assertIn("webcast/room/info", seen["url"])
        self.assertEqual(seen["referer"], "https://www.tiktok.com/@Creator/live")

    def test_room_lookup_uses_profile_referer(self):
        api = self._api()
        seen = {}

        def fake_get(url, kind=None, *args, **kwargs):
            seen["referer"] = kwargs.get("referer")
            return SimpleNamespace(
                status_code=200, headers={},
                json=lambda: {"room": {"room_id": "456"}},
            )

        api._get_browser = fake_get
        self.assertEqual(api._get_room_id_from_tiktok_api("Creator"), "456")
        self.assertEqual(seen["referer"], "https://www.tiktok.com/@Creator")

    def test_live_api_pool_reuses_until_discarded(self):
        state_mod.close_live_api_pool()
        self.addCleanup(state_mod.close_live_api_pool)
        made = []

        class FakeApi:
            def __init__(self):
                self.closed = False
                made.append(self)

            def close(self):
                self.closed = True

        key = ("proxy", "dev", (("sessionid", "x"),), True, 1, 2, 15.0)
        first = state_mod._live_api_checkout(key, FakeApi)
        state_mod._live_api_release(first)
        again = state_mod._live_api_checkout(key, FakeApi)
        self.assertIs(again, first)
        self.assertEqual(len(made), 1)
        state_mod._live_api_release(again, discard=True)
        self.assertTrue(first.closed)
        fresh = state_mod._live_api_checkout(key, FakeApi)
        self.assertIsNot(fresh, first)
        other = state_mod._live_api_checkout(("other-key",), FakeApi)
        self.assertIsNot(other, fresh)
        state_mod._live_api_release(fresh)
        state_mod._live_api_release(other)

    def test_new_live_api_session_warms_up_with_navigation(self):
        from http_utils.fingerprint import KIND_NAV

        warm_calls = []

        class FakeTikTokAPI:
            BASE_URL = "https://www.tiktok.com"

            def __init__(self, **kwargs):
                pass

            def _get_browser(self, url, kind=None, *args, **kwargs):
                warm_calls.append((url, kind))
                return SimpleNamespace(close=lambda: None)

        fetcher = state_mod._PacedLiveInfoFetcher(cookies={}, device_id="d")
        with patch("core.tiktok_api.TikTokAPI", FakeTikTokAPI):
            api = fetcher._create_api()
        self.assertIsInstance(api, FakeTikTokAPI)
        self.assertEqual(warm_calls, [("https://www.tiktok.com/foryou", KIND_NAV)])


class MediaSessionPoolTests(unittest.TestCase):
    def setUp(self):
        stream_mod.close_sessions()

    def tearDown(self):
        stream_mod.close_sessions()

    def test_discarded_session_is_not_reused(self):
        first = stream_mod._session({"sessionid": "abc"}, device_id="device")
        stream_mod._release_session(first, discard=True)
        second = stream_mod._session({"sessionid": "abc"}, device_id="device")
        self.assertIsNot(second, first)
        stream_mod._release_session(second)

    def test_released_session_is_reused_for_the_same_config(self):
        first = stream_mod._session({"sessionid": "abc"}, device_id="device")
        stream_mod._release_session(first)
        second = stream_mod._session({"sessionid": "abc"}, device_id="device")
        self.assertIs(second, first)
        stream_mod._release_session(second)


class PlayerBufferConfigTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.js = (Path(ROOT) / "src" / "gui" / "webapp" / "web" / "app.js").read_text(
            encoding="utf-8"
        )

    def test_flv_player_keeps_a_buffer_reserve(self):
        self.assertIn("enableStashBuffer: true", self.js)
        self.assertIn("stashInitialSize: 128 * 1024", self.js)
        self.assertIn("liveBufferLatencyMinRemain: 1.5", self.js)
        self.assertIn("liveBufferLatencyMaxLatency: 5.0", self.js)

    def test_hls_player_absorbs_gaps_and_retries_fragments(self):
        self.assertIn("maxBufferLength: 12", self.js)
        self.assertIn("fragLoadingMaxRetry: 4", self.js)

    def test_preview_recovery_starts_fast(self):
        self.assertIn("Math.min(8000, 400 * Math.pow(1.6, retries))", self.js)


class DownloadDefaultsTests(unittest.TestCase):
    def test_stream_download_reads_and_retries_fast(self):
        self.assertEqual(api_mod._DOWNLOAD_CHUNK_SIZE, 16 * 1024)
        self.assertLessEqual(api_mod._DOWNLOAD_RETRY_BASE_S, 0.1)
        self.assertLessEqual(api_mod._DOWNLOAD_RETRY_MAX_S, 0.5)


if __name__ == "__main__":
    unittest.main()
