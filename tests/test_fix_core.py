"""Focused, network-free regression tests for the core recorder/API fixes."""
import tempfile
import time as _time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch, sentinel

from tests._path import *  # noqa: F401,F403  (adds src/ to sys.path)

# Bind the package now, while src/ is first on sys.path: pytest re-prepends the
# repository root for each test module, where a root-level gui.py would win.
import gui  # noqa: F401

from core.tiktok_api import RateLimitedError, TikTokAPI
from core.tiktok_recorder import TikTokRecorder
from utils.custom_exceptions import ArgsParseError, LiveNotFound, TikTokRecorderError
from utils.enums import Mode


class StopLoop(Exception):
    """Raised from a fake follower fetch to leave the infinite loop."""


class FakeAPI:
    """Minimal API double with the handful of methods the recorder calls."""

    def __init__(self):
        self.closed = 0
        self.resolve_result = (True, {}, [{"url": "https://cdn/a.flv"}])
        self.followers = ["creator"]

    def get_followers_list(self, sec_uid):
        return list(self.followers)

    def get_room_id_from_user(self, user):
        return "42"

    def resolve_stream(self, room_id, user=None):
        return self.resolve_result

    def download_live_stream(self, url):
        return iter([b"x" * 5000])

    def is_room_alive(self, room_id):
        return False

    def close(self):
        self.closed += 1


class Response:
    def __init__(self, status=200, text="", headers=None):
        self.status_code = status
        self.text = text
        self.headers = headers or {}


def fake_time_module(values):
    """Replace only the recorder's `time` reference (logging uses the real one)."""
    return SimpleNamespace(
        time=MagicMock(side_effect=list(values)),
        sleep=MagicMock(),
        strftime=_time.strftime,
        localtime=_time.localtime,
    )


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


class FollowerLoopTests(unittest.TestCase):
    def test_base_and_rate_limit_errors_do_not_kill_followers_loop(self):
        for error in (
            TikTokRecorderError("boom"),
            RateLimitedError("slow down", status=429),
        ):
            with self.subTest(error=type(error).__name__):
                api = FakeAPI()
                api.get_followers_list = MagicMock(
                    side_effect=[error, ["creator"], StopLoop()]
                )
                recorder = bare_recorder(mode=Mode.FOLLOWERS, automatic_interval=1)
                recorder.tiktok = api
                recorder._new_api = MagicMock(return_value=FakeAPI())

                sleeps = []
                with patch("core.tiktok_recorder.Thread"), patch(
                    "core.tiktok_recorder.time.sleep", side_effect=sleeps.append
                ):
                    with self.assertRaises(StopLoop):
                        recorder.followers_mode()

                self.assertEqual(sleeps, [60, 2.5, 60])

    def test_each_follower_thread_gets_isolated_api_that_is_closed(self):
        recorder = bare_recorder(mode=Mode.FOLLOWERS, automatic_interval=1)
        recorder.tiktok = FakeAPI()
        recorder.tiktok.get_followers_list = MagicMock(
            side_effect=[["creator"], StopLoop()]
        )
        thread_api = FakeAPI()
        recorder._new_api = MagicMock(return_value=thread_api)
        recorder._start_recording = MagicMock()

        class ImmediateThread:
            def __init__(self, target, args, kwargs=None, daemon=None):
                self.target, self.args, self.kwargs = target, args, kwargs or {}

            def start(self):
                self.target(*self.args, **self.kwargs)

            def is_alive(self):
                return False

        with patch("core.tiktok_recorder.Thread", ImmediateThread), patch(
            "core.tiktok_recorder.time.sleep"
        ):
            with self.assertRaises(StopLoop):
                recorder.followers_mode()

        recorder._start_recording.assert_called_once_with(
            "creator", "42", [{"url": "https://cdn/a.flv"}], thread_api
        )
        self.assertEqual(thread_api.closed, 1)
        self.assertIsNot(thread_api, recorder.tiktok)

    def test_new_api_inherits_proxy_cookies_and_browser_settings(self):
        recorder = bare_recorder(
            _proxy="http://proxy:8080",
            _cookies={"sessionid": "abc"},
            _api_proxy="http://proxy:8080",
            _profile=sentinel.profile,
            _pacing=sentinel.pacing,
            use_tikrec=False,
        )
        with patch("core.tiktok_recorder.TikTokAPI") as constructor:
            api = recorder._new_api()
        self.assertIs(api, constructor.return_value)
        constructor.assert_called_once_with(
            proxy="http://proxy:8080",
            cookies={"sessionid": "abc"},
            use_tikrec=False,
            profile=sentinel.profile,
            pacing=sentinel.pacing,
            default_timeout=15.0,
        )

    def test_manual_mode_keeps_using_shared_api(self):
        recorder = bare_recorder(mode=Mode.MANUAL)
        recorder.start_recording = MagicMock()
        recorder.manual_mode()
        args, kwargs = recorder.start_recording.call_args
        self.assertEqual(args, ("me", "1"))
        self.assertNotIn("api", kwargs)

    def test_shared_api_is_not_closed_after_manual_recording(self):
        with tempfile.TemporaryDirectory() as folder:
            recorder = bare_recorder(mode=Mode.MANUAL, duration=1, output=folder)
            api = recorder.tiktok
            api.resolve_stream = MagicMock(return_value=(True, {}, []))
            api.download_live_stream = MagicMock(return_value=iter([b"x" * 5000]))
            clock = fake_time_module([0, 2])
            with patch("core.tiktok_recorder.time", clock), patch(
                "core.tiktok_recorder.VideoManagement.convert_flv_to_mp4"
            ):
                recorder.start_recording(
                    "creator", "42", live_urls=[{"url": "https://cdn/a.flv"}]
                )
            api.resolve_stream.assert_any_call("42", user="creator")
            self.assertEqual(api.closed, 0)

    def test_proxy_switch_closes_old_api(self):
        old_api = FakeAPI()
        recorder = bare_recorder(
            mode=Mode.MANUAL, _proxy="http://proxy:8080", tiktok=old_api
        )
        new_api = FakeAPI()
        recorder._new_api = MagicMock(return_value=new_api)
        with patch.object(recorder, "check_country_blacklisted", return_value=False):
            recorder._setup()
        self.assertEqual(old_api.closed, 1)
        self.assertIs(recorder.tiktok, new_api)
        self.assertIsNone(recorder._api_proxy)

    def test_recorder_shutdown_closes_api(self):
        recorder = bare_recorder()
        api = recorder.tiktok
        recorder.shutdown()
        self.assertEqual(api.closed, 1)
        recorder.close()
        self.assertEqual(api.closed, 2)


class RecordingTests(unittest.TestCase):
    def test_duration_is_not_extended_by_cdn_reconnects(self):
        with tempfile.TemporaryDirectory() as folder:
            recorder = bare_recorder(duration=3, output=folder, mode=Mode.MANUAL)
            api = FakeAPI()
            downloads = []

            def chunks(_url):
                downloads.append(_url)
                yield b"x" * 5000
                raise ConnectionError("flaky CDN")

            api.download_live_stream = chunks

            fake_time = fake_time_module([0, 1, 1.5, 2, 2.5, 3, 4, 5, 6])
            with patch("core.tiktok_recorder.time", fake_time), patch(
                "core.tiktok_recorder.VideoManagement.convert_flv_to_mp4"
            ):
                recorder.start_recording(
                    "creator", "42", live_urls=[{"url": "https://cdn/a.flv"}], api=api
                )

            # One start_time + one check per chunk; a reset per reconnect would
            # consume extra time.time() calls and let the flaky CDN run longer.
            self.assertEqual(len(downloads), 5)
            self.assertEqual(fake_time.time.call_count, 6)

    def test_output_path_rejects_traversal_and_filters_username(self):
        recorder = bare_recorder()
        name = recorder._build_output_path("the.whimsy_house")
        self.addCleanup(lambda: Path(name).unlink(missing_ok=True))
        self.assertTrue(name.startswith("TK_the.whimsy_house_"))
        self.assertTrue(name.endswith("_flv.mp4"))
        self.assertEqual(Path(name).name, name)

        filtered = recorder._build_output_path("bad user!")
        self.addCleanup(lambda: Path(filtered).unlink(missing_ok=True))
        self.assertTrue(Path(filtered).name.startswith("TK_baduser_"))

        for bad in ("../evil", "a/b", "a\\b", "..", ".", "", "x/../y"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                recorder._build_output_path(bad)


class ApiFixTests(unittest.TestCase):
    def api(self):
        return TikTokAPI(proxy=None, cookies=None, use_tikrec=False)

    def test_restricted_room_recovers_url_from_public_live_page(self):
        api = self.api()
        payload = {
            "status_code": 4003110,
            "data": {"owner": {"display_id": "creator"}, "stream_url": {}},
        }
        with patch.object(api, "_room_info_payload", return_value=payload), patch.object(
            api, "_has_playable_stream_from_page", return_value=False
        ), patch.object(
            api, "_get_stream_url_from_page", return_value="https://cdn/page.flv"
        ) as fallback:
            live, _payload, streams = api.resolve_stream("123", user="creator")

        self.assertTrue(live)
        self.assertEqual([s["url"] for s in streams], ["https://cdn/page.flv"])
        fallback.assert_called_once_with("creator")

    def test_restricted_room_without_page_user_is_not_live(self):
        api = self.api()
        payload = {"status_code": 4003110, "data": {"stream_url": {}}}
        with patch.object(api, "_room_info_payload", return_value=payload), patch.object(
            api, "_has_playable_stream_from_page", return_value=False
        ), patch.object(api, "_get_stream_url_from_page") as fallback, patch.object(
            api, "_get_room_id_from_live_page"
        ):
            live, _payload, streams = api.resolve_stream("123")
        self.assertFalse(live)
        self.assertEqual(streams, [])
        fallback.assert_not_called()

    def test_parse_room_streams_uses_every_flv_key_and_rtmp(self):
        payload = {
            "data": {
                "stream_url": {
                    "flv_pull_url": {
                        "FULL_HD1": "https://cdn/a.flv",
                        "CUSTOM_4K": "https://cdn/b.flv",
                    },
                    "rtmp_pull_url": {"RTMP": "rtmp://cdn/live"},
                }
            }
        }
        urls = [s["url"] for s in TikTokAPI.parse_room_streams(payload)]
        self.assertEqual(urls[:2], ["https://cdn/a.flv", "https://cdn/b.flv"])
        self.assertIn("rtmp://cdn/live", urls)

    def test_all_3xx_redirects_are_followed_and_relative_locations_resolve(self):
        api = self.api()
        requested = []

        class Client:
            def get(self, url, **kwargs):
                requested.append(url)
                if len(requested) == 1:
                    return Response(307, headers={"Location": "/@creator/live?x=1"})
                return Response(200, text="https://www.tiktok.com/@creator/live")

        api.http_client = Client()
        with patch.object(api, "get_room_id_from_user", return_value="9") as lookup:
            user, room_id = api.get_room_and_user_from_url(
                "https://vm.tiktok.com/abc123"
            )
        self.assertEqual((user, room_id), ("creator", "9"))
        self.assertEqual(
            requested[1], "https://vm.tiktok.com/@creator/live?x=1"
        )
        lookup.assert_called_once_with("creator")

    def test_redirect_loop_and_unusable_locations_raise(self):
        api = self.api()
        api.http_client = SimpleNamespace(
            get=lambda url, **kw: Response(302, headers={"Location": "/loop"})
        )
        with self.assertRaises(LiveNotFound):
            api.get_room_and_user_from_url("https://vm.tiktok.com/abc")

        api.http_client = SimpleNamespace(
            get=lambda url, **kw: Response(301, headers={})
        )
        with self.assertRaises((LiveNotFound, ArgsParseError)):
            api.get_room_and_user_from_url("https://vm.tiktok.com/abc")

        api.http_client = SimpleNamespace(
            get=lambda url, **kw: Response(303, headers={"Location": "ftp://elsewhere"})
        )
        with self.assertRaises(ArgsParseError):
            api.get_room_and_user_from_url("https://vm.tiktok.com/abc")

    def test_benign_3xx_is_not_a_country_block(self):
        api = self.api()
        # A bare 3xx without a gate Location (including the 301/307/308
        # normalisations TikTok uses) must never abort a recording run.
        for status in (200, 301, 302, 303, 307, 308):
            with self.subTest(status=status):
                api.http_client = SimpleNamespace(
                    get=lambda url, **kw: Response(status)
                )
                self.assertFalse(api.is_country_blacklisted())

    def test_same_host_normalization_redirect_is_followed_not_flagged(self):
        api = self.api()
        requested = []

        class Client:
            def get(self, url, **kwargs):
                requested.append(url)
                if len(requested) == 1:
                    return Response(308, headers={"Location": "/live/"})
                return Response(200, text="live page")

        api.http_client = Client()
        self.assertFalse(api.is_country_blacklisted())
        self.assertEqual(
            requested,
            ["https://www.tiktok.com/live", "https://www.tiktok.com/live/"],
        )

    def test_login_and_challenge_redirects_are_country_blocks(self):
        api = self.api()
        for location in (
            "/login",
            "/live/?challenge=1",
            "https://www.tiktok.com/login?redirect_url=%2Flive",
            "https://passport.tiktok.com/challenge",
        ):
            with self.subTest(location=location):
                api.http_client = SimpleNamespace(
                    get=lambda url, **kw: Response(302, headers={"Location": location})
                )
                self.assertTrue(api.is_country_blacklisted())

    def test_offsite_or_looping_redirect_is_not_a_country_block(self):
        api = self.api()
        for location in ("https://example.com/live", "/live", "/live/"):
            with self.subTest(location=location):
                api.http_client = SimpleNamespace(
                    get=lambda url, **kw: Response(301, headers={"Location": location})
                )
                self.assertFalse(api.is_country_blacklisted())

    def test_wait_for_gap_commits_reserved_slot_after_sleep(self):
        api = self.api()
        events = []

        def record(label):
            def spy(*args):
                events.append((label, args))
            return spy

        with patch.object(api._shared_client, "pause", return_value=0.25), patch.object(
            api._shared_client, "commit", side_effect=record("commit")
        ), patch.object(api, "_sleep", side_effect=record("sleep")):
            api._wait_for_gap("api")

        self.assertEqual([label for label, _ in events], ["sleep", "commit"])
        self.assertEqual(events[0][1], (0.25,))
        self.assertEqual(events[1][1], ("api",))

    def test_wait_for_gap_reanchors_a_real_pacer_to_the_send_time(self):
        from http_utils.pacing import PacingPolicy, RequestPacer

        now = [1000.0]
        pacer = RequestPacer(
            PacingPolicy(min_gap_ms=100, gap_jitter_ms=0), clock=lambda: now[0]
        )
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False, pacing=pacer)
        # The sleep overshoots the reserved slot; commit must anchor the pacer
        # to the real send time rather than the earlier decision time.
        api._sleep = lambda seconds: now.__setitem__(
            0, now[0] + (seconds or 0) + 0.3
        )

        api._wait_for_gap("api")
        self.assertAlmostEqual(pacer._last_call["api"], 1000.3)

    def test_wait_for_gap_tolerates_injected_clients_and_pacers(self):
        api = self.api()
        api._shared_client = SimpleNamespace(pause=lambda context: 0.0)
        with patch.object(api, "_sleep"):
            api._wait_for_gap("api")  # client without commit() must not raise

        api._shared_client = SimpleNamespace(
            pause=MagicMock(side_effect=RuntimeError("no pause"))
        )
        api.pacer = SimpleNamespace(next_gap=lambda context: 0.0)
        with patch.object(api, "_sleep"):
            api._wait_for_gap("api")  # legacy next_gap path must still work

    def test_close_shuts_down_and_closes_http_client(self):
        api = self.api()
        client = SimpleNamespace(close=MagicMock())
        api._shared_client = client
        api.close()
        self.assertTrue(api._shutdown_event.is_set())
        client.close.assert_called_once_with()

        for missing in (object(), SimpleNamespace(close=MagicMock(side_effect=RuntimeError))):
            other = self.api()
            other._shared_client = missing
            other.close()  # must never raise


class FollowersSignatureTests(unittest.TestCase):
    class _Jar:
        def __init__(self, token=None):
            self._token = token

        def get(self, key, default=None):
            return self._token if key.lower() == "mstoken" else default

    def _api(self, cookies=None):
        api = TikTokAPI(proxy=None, cookies=cookies, use_tikrec=False)
        api._wait_for_gap = lambda context="api": None
        return api

    def _page(self, users, has_more=False, cursor=0, token=None):
        payload = {"userList": [{"user": {"uniqueId": u}} for u in users]}
        if has_more:
            payload["hasMore"] = True
            payload["maxCursor"] = cursor
        return SimpleNamespace(
            status_code=200,
            headers={},
            content=b"x",
            cookies=self._Jar(token),
            json=lambda: payload,
            close=lambda: None,
        )

    def test_followers_query_is_built_from_live_identity(self):
        api = self._api(cookies={"sessionid": "abc", "__ac_verifyfp": "verify_me_too"})
        identity = api.browser_identity()
        url = api._followers_url(
            identity, ms_token="tok", max_cursor=7, sec_uid="SECKUID"
        )
        self.assertNotIn("it-IT", url)
        self.assertNotIn("Europe%2FRome", url, url)  # no frozen Italian profile
        self.assertNotIn("odinId=7246312836442604570", url)
        self.assertNotIn("WebIdLastTime=1747672102", url)
        self.assertNotIn("X-Bogus", url)
        self.assertNotIn("X-Gnarly", url)
        # Per-instance signature material.
        self.assertIn("odinId=" + api._odin_id(), url)
        self.assertEqual(api._odin_id(), api._odin_id(), "odinId must be stable")
        self.assertIn("verifyFp=verify_me_too", url, url)
        self.assertIn("secUid=SECKUID", url)
        # Identity-in-query agreement.
        self.assertIn("app_language=" + identity["locale"], url)
        self.assertIn("region=" + identity["region"], url)
        self.assertIn("device_id=" + api.device_id, url)
        self.assertIn("browser_version=Mozilla%2F5.0", url)
        self.assertIn("Chrome%2F136.0.7103.92", url)
        # The placeholder verifyFp is only the anonymous fallback.
        anonymous = self._api()
        anonymous_url = anonymous._followers_url(
            anonymous.browser_identity(), max_cursor=0
        )
        self.assertIn(
            "verifyFp=" + anonymous._DEFAULT_VERIFY_FP, anonymous_url
        )
        self.assertNotIn("verify_fp=verify_me_too", anonymous_url)
        # WebIdLastTime is minted at request time, not frozen to May 2025.
        import re
        match = re.search(r"WebIdLastTime=(\d+)", url)
        self.assertIsNotNone(match)
        self.assertLess(abs(int(match.group(1)) - _time.time()), 5)

    def test_ms_token_is_refreshed_from_each_page(self):
        api = self._api()
        requested = []
        pages = [
            self._page([], token="seed-token"),  # seed response
            self._page(["a"], has_more=True, cursor=5, token="page1-token"),
            self._page(["b"], token="page2-token"),
        ]

        def fake_get(url, kind=None, referer=None, **kwargs):
            requested.append(url)
            return pages.pop(0)

        api._get_browser = fake_get
        followers = api.get_followers_list("SEC")
        self.assertEqual(followers, ["a", "b"])
        seed_url, page1_url, page2_url = requested
        self.assertIn("msToken=", seed_url)  # nothing harvested yet
        self.assertIn("msToken=seed-token", page1_url)
        # The token rotates per page: page 2 rides the page-1 token until its
        # own response arrives, so the crawl never stalls on a stale one.
        self.assertIn("msToken=page1-token", page2_url)

    def test_missing_seed_token_warns_but_still_paginates(self):
        api = self._api()
        requested = []
        pages = [
            self._page([], token=None),  # no msToken cookie/header at all
            self._page(["a"], token="later-token"),
        ]

        def fake_get(url, kind=None, referer=None, **kwargs):
            requested.append(url)
            return pages.pop(0)

        api._get_browser = fake_get
        followers = api.get_followers_list("SEC")
        self.assertEqual(followers, ["a"])
        self.assertIn("msToken=", requested[1])

    def test_followers_pagination_stops_on_empty_advance(self):
        api = self._api()
        # hasMore=True with an unchanged cursor must terminate the loop.
        pages = [
            self._page([], token="t"),  # seed
            self._page(["a"], has_more=True, cursor=0, token="t"),
        ]

        def fake_get(url, kind=None, referer=None, **kwargs):
            return pages.pop(0)

        api._get_browser = fake_get
        self.assertEqual(api.get_followers_list("SEC"), ["a"])


if __name__ == "__main__":
    unittest.main()
