"""Batch r6 regressions: referer corruption, stream labelling, closed
responses, curl_cffi version-aware majors, and live-page status checks.

Offline only: every transport is faked.
"""
import json
import unittest
from types import SimpleNamespace
from unittest.mock import patch

from tests._path import *  # noqa: F401,F403  (adds src/ to sys.path)

from core.tiktok_api import TikTokAPI
from gui.webapp import stream as stream_mod
from http_utils import fingerprint as fp


def _api():
    api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
    return api


class RefererCorruptionTests(unittest.TestCase):
    def test_second_endpoint_referer_uses_original_username(self):
        api = _api()
        self.addCleanup(api.close)
        referers = []
        payloads = [
            # First endpoint: room payload carries a user dict but no room id,
            # so resolution falls through to the second endpoint.
            {"room": {"user": {"uniqueId": "creator"}}},
            {"room": {"room_id": "456"}},
        ]

        def fake_get(url, kind=None, *args, **kwargs):
            referers.append(kwargs.get("referer"))
            payload = payloads[len(referers) - 1]
            return SimpleNamespace(
                status_code=200, headers={}, json=lambda: payload
            )

        api._get_browser = fake_get
        self.assertEqual(api._get_room_id_from_tiktok_api("creator"), "456")
        self.assertEqual(
            referers,
            [
                "https://www.tiktok.com/@creator",
                "https://www.tiktok.com/@creator",
            ],
        )


class RtmpPullUrlLabelTests(unittest.TestCase):
    def test_https_flv_rtmp_pull_url_is_labelled_flv(self):
        for rtmp_value in (
            "https://cdn.example/x.flv?token=abc",
            {"RTMP": "https://cdn.example/x.flv?token=abc"},
        ):
            with self.subTest(rtmp_pull_url=rtmp_value):
                payload = {
                    "data": {
                        "stream_url": {
                            "flv_pull_url": {"FULL_HD1": "https://cdn/a.flv"},
                            "rtmp_pull_url": rtmp_value,
                        }
                    }
                }
                streams = TikTokAPI.parse_room_streams(payload)
                by_url = {s["url"]: s for s in streams}
                self.assertEqual(
                    by_url["https://cdn.example/x.flv?token=abc"]["format"],
                    "flv",
                )

    def test_true_rtmp_url_keeps_rtmp_label(self):
        payload = {
            "data": {
                "stream_url": {
                    "rtmp_pull_url": {"RTMP": "rtmp://cdn.example/live"},
                }
            }
        }
        streams = TikTokAPI.parse_room_streams(payload)
        self.assertEqual(streams[0]["format"], "rtmp")


class AudioOnlyRenditionTests(unittest.TestCase):
    def test_ao_only_audio_flv_not_a_recording_candidate(self):
        ao_url = "https://cdn.example/ao.flv?only_audio=1&token=x"
        payload = {
            "data": {
                "stream_url": {
                    "live_core_sdk_data": {
                        "pull_data": {
                            "stream_data": json.dumps(
                                {
                                    "data": {
                                        "origin": {
                                            "main": {
                                                "flv": "https://cdn.example/orig.flv"
                                            }
                                        },
                                        "ao": {"main": {"flv": ao_url}},
                                    }
                                }
                            ),
                            "options": {
                                "qualities": [
                                    {
                                        "sdk_key": "origin",
                                        "level": 10,
                                        "name": "Original",
                                    }
                                ]
                            },
                        }
                    }
                }
            }
        }
        streams = TikTokAPI.parse_room_streams(payload)
        urls = [s["url"] for s in streams]
        self.assertIn("https://cdn.example/orig.flv", urls)
        self.assertNotIn(ao_url, urls)
        # The core recorder's flv_only extraction must not see the ao URL.
        flv_candidates = [s["url"] for s in streams if s["format"] == "flv"]
        self.assertNotIn(ao_url, flv_candidates)


class SafeGetClosedResponseTests(unittest.TestCase):
    def test_3xx_without_location_returns_unclosed_response(self):
        class Resp:
            status_code = 302
            headers = {}
            closed = False

            def close(self):
                self.closed = True

        resp = Resp()

        class Session:
            def get(self, url, **kwargs):
                return resp

        result = stream_mod._safe_get(
            Session(), "https://pull.tiktokcdn.com/x.flv"
        )
        self.assertIs(result, resp)
        self.assertFalse(resp.closed)

    def test_redirect_with_location_still_closes_intermediate(self):
        class Resp:
            def __init__(self, status_code, headers=None):
                self.status_code = status_code
                self.headers = headers or {}
                self.closed = False

            def close(self):
                self.closed = True

        first = Resp(302, {"Location": "/y.flv"})
        second = Resp(200)
        responses = [first, second]

        class Session:
            def get(self, url, **kwargs):
                return responses.pop(0)

        result = stream_mod._safe_get(
            Session(), "https://pull.tiktokcdn.com/x.flv"
        )
        self.assertIs(result, second)
        self.assertTrue(first.closed)
        self.assertFalse(second.closed)


class CurlCffiVersionFilterTests(unittest.TestCase):
    def test_offered_majors_follow_installed_curl_cffi_version(self):
        try:
            import curl_cffi
        except Exception as exc:  # pragma: no cover - env without curl_cffi
            self.skipTest(f"curl_cffi unavailable: {exc}")
        cases = (
            ("0.13.0", ("136",)),
            ("0.14.0", ("136", "142")),
            ("0.15.0", ("136", "142", "145", "146")),
            ("0.16.1", ("136", "142", "145", "146", "150")),
            ("0.17.1", ("136", "142", "145", "146", "150", "151", "152")),
            ("garbage", ("136",)),
        )
        for version, expected in cases:
            with self.subTest(version=version):
                with patch.object(curl_cffi, "__version__", version):
                    self.assertEqual(
                        fp.BrowserProfile.supported_versions(), expected
                    )
                    profile = fp.BrowserProfile(version="152")
                    self.assertEqual(
                        profile.version, expected[-1] if "152" in expected else "136"
                    )


class LivePageStatusTests(unittest.TestCase):
    def test_non_200_live_page_flv_is_not_scraped(self):
        api = _api()
        self.addCleanup(api.close)

        def fake_get(url, kind=None, *args, **kwargs):
            return SimpleNamespace(
                status_code=403,
                text='blocked <a href="https://cdn.example/old.flv">',
            )

        api._get_browser = fake_get
        self.assertIsNone(api._get_stream_url_from_page("creator"))

    def test_200_live_page_flv_is_scraped(self):
        api = _api()
        self.addCleanup(api.close)

        def fake_get(url, kind=None, *args, **kwargs):
            return SimpleNamespace(
                status_code=200,
                text='live "https://cdn.example/live_or4.flv?token=x"',
            )

        api._get_browser = fake_get
        self.assertEqual(
            api._get_stream_url_from_page("creator"),
            "https://cdn.example/live_or4.flv?token=x",
        )


if __name__ == "__main__":
    unittest.main()
