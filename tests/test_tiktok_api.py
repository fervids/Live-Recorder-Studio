"""Tests for the consolidated live-resolution path in core.tiktok_api."""
import http.client
import json
import ssl
import unittest
from types import SimpleNamespace
from unittest.mock import patch

import requests
import urllib3.exceptions as urllib3_exceptions

from tests._path import *  # noqa: F401,F403  (adds src/ to sys.path)
from core import tiktok_api as api_mod
from core.tiktok_api import RateLimitedError, TikTokAPI
from http_utils.http_client import is_transient_transport_error
from utils import request_metrics


class FakeResponse:
    def __init__(self, payload=None, text=""):
        self._payload = payload
        self.text = text

    def json(self):
        return self._payload


class FakeClient:
    """Records requested URLs so tests can assert request counts."""

    def __init__(self, payload, alive=True):
        self.calls = []
        self.payload = payload
        self.alive = alive

    def get(self, url, **kwargs):
        self.calls.append(url)
        if "check_alive" in url:
            return FakeResponse({"data": [{"alive": self.alive}]})
        if "room/info" in url:
            return FakeResponse(self.payload)
        return FakeResponse({})


def live_payload():
    return {
        "status_code": 0,
        "data": {
            "status": 2,
            "owner": {"display_id": "creator", "nickname": "Creator"},
            "stats": {"user_count": 1234},
            "stream_url": {
                "flv_pull_url": {"FULL_HD1": "https://cdn.example/flv"},
                "hls_pull_url": "https://cdn.example/hls.m3u8",
            },
        },
    }


class ParseRoomStreamsTests(unittest.TestCase):
    def test_flv_is_ordered_before_hls(self):
        streams = TikTokAPI.parse_room_streams(live_payload())
        self.assertEqual(
            [s["url"] for s in streams],
            ["https://cdn.example/flv", "https://cdn.example/hls.m3u8"],
        )
        self.assertEqual(streams[0]["format"], "flv")

    def test_sdk_streams_beat_legacy_urls(self):
        payload = live_payload()
        payload["data"]["stream_url"]["live_core_sdk_data"] = {
            "pull_data": {
                "stream_data": json.dumps(
                    {"data": {"origin": {"main": {"flv": "https://cdn/orig.flv"}}}}
                ),
                "options": {
                    "qualities": [
                        {"sdk_key": "origin", "level": 3, "name": "Original"}
                    ]
                },
            }
        }
        streams = TikTokAPI.parse_room_streams(payload)
        self.assertEqual(streams[0]["url"], "https://cdn/orig.flv")
        self.assertEqual(streams[0]["label"], "Original")

    def test_bad_payload_returns_empty(self):
        self.assertEqual(TikTokAPI.parse_room_streams({}), [])
        self.assertEqual(TikTokAPI.parse_room_streams(None), [])


class ResolveStreamTests(unittest.TestCase):
    def _api(self, payload, alive=True):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=True)
        client = FakeClient(payload, alive=alive)
        api.http_client = client
        return api, client

    def test_live_uses_one_request(self):
        api, client = self._api(live_payload())
        live, payload, streams = api.resolve_stream("123", user="creator")
        self.assertTrue(live)
        self.assertEqual(len(streams), 2)
        self.assertEqual(len(client.calls), 1)
        self.assertTrue(any("room/info" in u for u in client.calls))
        self.assertFalse(any("check_alive" in u for u in client.calls))

    def test_offline_status_is_rejected(self):
        payload = live_payload()
        payload["data"]["status"] = 4
        api, client = self._api(payload)
        live, _, streams = api.resolve_stream("123", user="creator")
        self.assertFalse(live)
        self.assertEqual(streams, [])
        self.assertEqual(len(client.calls), 1)

    def test_ended_room_with_stale_urls_is_rejected(self):
        payload = live_payload()
        payload["data"]["status"] = 4
        api, client = self._api(payload)
        live, _, streams = api.resolve_stream("123", user="creator")
        self.assertFalse(live)
        self.assertEqual(streams, [])

    def test_no_streams_is_not_live(self):
        payload = live_payload()
        payload["data"]["stream_url"] = {}
        api, client = self._api(payload)
        live, _, streams = api.resolve_stream("123", user="creator")
        self.assertFalse(live)
        self.assertEqual(streams, [])

    def test_is_room_alive_uses_resolver(self):
        api, client = self._api(live_payload())
        self.assertTrue(api.is_room_alive("123"))
        self.assertEqual(len(client.calls), 1)


class TikrecOptionalTests(unittest.TestCase):
    def test_disabled_signer_never_calls_tikrec(self):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        with patch.object(api, "_get_room_id_from_tiktok_api", return_value=None), patch.object(
            api, "_legacy_room_id", return_value="999"
        ) as legacy, patch.object(api, "_tikrec_get_room_id_signed_url") as signer:
            room = api.get_room_id_from_user("creator")
        self.assertEqual(room, "999")
        signer.assert_not_called()
        legacy.assert_called_once_with("creator")

    def test_enabled_signer_is_used(self):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=True)
        with patch.object(api, "_get_room_id_from_tiktok_api", return_value=None), patch.object(
            api, "_tikrec_get_room_id_signed_url", return_value="https://signed"
        ) as signer, patch.object(
            api.http_client,
            "get",
            return_value=FakeResponse(
                {"data": {"user": {"roomId": "42"}}},
                text='{"data":{"user":{"roomId":"42"}}}',
            ),
        ):
            room = api.get_room_id_from_user("creator")
        self.assertEqual(room, "42")
        signer.assert_called_once_with("creator")


class _StubStream:
    def raise_for_status(self):
        pass

    def iter_content(self, chunk_size):
        return iter([b"chunk"])

    def close(self):
        pass


class CapturingHttpClient:
    """Offline HttpClient double that records constructor kwargs and GETs."""

    instances = []

    def __init__(self, *args, **kwargs):
        self.kwargs = kwargs
        self.req = SimpleNamespace()
        self.req_stream = self
        self.req_third_party = SimpleNamespace()
        self.headers = {}
        self.profile = None
        self.pacer = None
        self.calls = []
        self.__class__.instances.append(self)

    def get(self, url, **kwargs):
        self.calls.append(kwargs)
        return _StubStream()

    def close(self):
        pass


class ConfigurableTimeoutTests(unittest.TestCase):
    def setUp(self):
        CapturingHttpClient.instances.clear()
        request_metrics.reset()
        self.addCleanup(request_metrics.reset)

    def _api(self, timeout):
        with patch.object(api_mod, "HttpClient", CapturingHttpClient):
            api = TikTokAPI(
                proxy=None, cookies=None, use_tikrec=False, default_timeout=timeout
            )
        return api, CapturingHttpClient.instances[-1]

    def test_configured_timeout_reaches_http_client(self):
        api, client = self._api((2.0, 7.0))
        self.assertEqual(client.kwargs["default_timeout"], (2.0, 7.0))
        self.assertEqual(api.default_timeout, (2.0, 7.0))

    def test_download_keeps_generous_streaming_timeout_floors(self):
        api, client = self._api((2.0, 7.0))
        self.assertEqual(api.stream_timeout, (10.0, 30.0))
        self.assertEqual(list(api.download_live_stream("https://cdn.example/flv")), [b"chunk"])
        self.assertEqual(client.calls[0]["timeout"], (10.0, 30.0))

    def test_larger_configured_timeout_is_used_for_streaming(self):
        api, client = self._api(45)
        self.assertEqual(api.default_timeout, (45.0, 45.0))
        self.assertEqual(api.stream_timeout, (45.0, 45.0))
        list(api.download_live_stream("https://cdn.example/flv"))
        self.assertEqual(client.calls[0]["timeout"], (45.0, 45.0))

    def test_invalid_timeout_falls_back_to_safe_defaults(self):
        api, client = self._api((0, -5))
        self.assertEqual(client.kwargs["default_timeout"], (10.0, 30.0))
        self.assertEqual(api.stream_timeout, (10.0, 30.0))


def _ssl_error():
    return ssl.SSLError(
        "[SSL: DECRYPTION_FAILED_OR_BAD_RECORD_MAC] "
        "decryption failed or bad record mac (_ssl.c:2580)"
    )


def _wrapped_protocol_error():
    """urllib3 protocol error chained from an SSL record failure."""
    try:
        raise _ssl_error()
    except ssl.SSLError as cause:
        error = urllib3_exceptions.ProtocolError("connection broken mid-stream")
        error.__cause__ = cause
        return error


class TransportClassifierTests(unittest.TestCase):
    def test_classifies_tls_transport_errors_and_chained_causes(self):
        cases = (
            _ssl_error(),
            urllib3_exceptions.ProtocolError("bad"),
            urllib3_exceptions.ReadTimeoutError(None, "/flv", "timeout"),
            urllib3_exceptions.MaxRetryError(None, "/flv", "too many"),
            http.client.RemoteDisconnected(),
            requests.exceptions.ConnectionError("reset"),
        )
        for error in cases:
            with self.subTest(error=type(error).__name__):
                self.assertTrue(is_transient_transport_error(error))
        self.assertTrue(is_transient_transport_error(_wrapped_protocol_error()))

    def test_does_not_classify_disk_or_configuration_errors(self):
        cases = (OSError("disk full"), ValueError("bad"), requests.exceptions.InvalidURL("nope"), None)
        for error in cases:
            with self.subTest(error=error):
                self.assertFalse(is_transient_transport_error(error))


class _TlsTestStream:
    def __init__(self, chunks=(), failure=None, fail_after=0):
        self.chunks = list(chunks)
        self.failure = failure
        self.fail_after = fail_after
        self.closed = False

    def raise_for_status(self):
        pass

    def iter_content(self, chunk_size):
        for index, chunk in enumerate(self.chunks):
            if self.failure is not None and index == self.fail_after:
                raise self.failure
            yield chunk
        if self.failure is not None and self.fail_after >= len(self.chunks):
            raise self.failure

    def close(self):
        self.closed = True


class _TlsTestClient:
    def __init__(self, failures, stream):
        self.failures = list(failures)
        self.stream = stream
        self.calls = []

    def get(self, url, **kwargs):
        self.calls.append(kwargs)
        if self.failures:
            raise self.failures.pop(0)
        return self.stream


class _SharedClientStub:
    def __init__(self, stream_client):
        self.req = SimpleNamespace()
        self.req_stream = stream_client
        self.req_third_party = SimpleNamespace()
        self.headers = {}
        self.invalidate_calls = 0

    def invalidate_sessions(self):
        self.invalidate_calls += 1


class DownloadTlsRecoveryTests(unittest.TestCase):
    def _api(self, failures, stream=None):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        real_client = api._shared_client
        self.addCleanup(real_client.close)
        stream = stream if stream is not None else _TlsTestStream([b"a", b"b"])
        client = _TlsTestClient(failures, stream)
        shared = _SharedClientStub(client)
        api._shared_client = shared
        api._http_client_stream = client
        sleeps = []
        api._sleep = sleeps.append
        return api, client, shared, sleeps, stream

    def test_tls_failure_before_first_byte_is_retried_without_duplication(self):
        api, client, shared, sleeps, stream = self._api(
            [_ssl_error(), _wrapped_protocol_error()]
        )
        self.assertEqual(
            list(api.download_live_stream("https://cdn.example/flv")),
            [b"a", b"b"],
        )
        self.assertEqual(len(client.calls), 3)
        self.assertEqual(shared.invalidate_calls, 2)
        self.assertEqual(len(sleeps), 2)
        self.assertTrue(all(0.1 <= delay <= 0.35 for delay in sleeps), sleeps)
        self.assertTrue(stream.closed)

    def test_clean_reraise_after_cap_without_extra_requests(self):
        api, client, shared, sleeps, _stream = self._api([_ssl_error()] * 5)
        with self.assertRaises(ssl.SSLError):
            list(api.download_live_stream("https://cdn.example/flv"))
        self.assertEqual(len(client.calls), 3)  # cap = 2 retries
        self.assertEqual(shared.invalidate_calls, 2)
        self.assertEqual(len(sleeps), 2)

    def test_mid_stream_failure_is_not_retried(self):
        stream = _TlsTestStream([b"a"], failure=_ssl_error(), fail_after=1)
        api, client, shared, sleeps, _ = self._api([], stream)
        generator = api.download_live_stream("https://cdn.example/flv")
        self.assertEqual(next(generator), b"a")
        with self.assertRaises(ssl.SSLError):
            next(generator)
        self.assertEqual(len(client.calls), 1)
        self.assertEqual(sleeps, [])

    def test_consumer_disk_error_is_not_swallowed(self):
        api, client, shared, sleeps, _ = self._api([])
        generator = api.download_live_stream("https://cdn.example/flv")
        self.assertEqual(next(generator), b"a")
        with self.assertRaisesRegex(OSError, "disk"):
            generator.throw(OSError("disk full"))
        self.assertEqual(len(client.calls), 1)
        self.assertEqual(sleeps, [])

    def test_first_party_tls_error_refreshes_session_without_extra_request(self):
        api, _client, shared, _sleeps, _ = self._api([])
        api._wait_for_gap = lambda context="api": None
        request_urls = []

        class FailingClient:
            def get(self, url, **kwargs):
                request_urls.append(url)
                raise _wrapped_protocol_error()

        api.http_client = FailingClient()
        with self.assertRaises(urllib3_exceptions.ProtocolError):
            api._get_browser("https://www.tiktok.com/api/test")
        self.assertEqual(len(request_urls), 1)  # no retry on the API path
        self.assertEqual(shared.invalidate_calls, 1)

        # Retry-After behaviour is unchanged by TLS recovery wiring.
        responses = iter(
            [
                SimpleNamespace(status_code=429, headers={"Retry-After": "5"}, text=""),
                SimpleNamespace(status_code=200, headers={}, text="ok"),
            ]
        )
        api.http_client = SimpleNamespace(get=lambda url, **kw: next(responses))
        api.pacer = SimpleNamespace(
            retry_delay=lambda status, headers, attempt: 5.0,
            record_outcome=lambda *args, **kwargs: None,
        )
        delays = []
        api._sleep = delays.append
        result = api._get_browser("https://www.tiktok.com/api/rate-limited")
        self.assertEqual(result.status_code, 200)
        self.assertEqual(delays, [5.0])

    def test_persistent_403_becomes_rate_limited_error_not_data(self):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        api._wait_for_gap = lambda context="api": None
        responses = iter(
            [
                SimpleNamespace(status_code=403, headers={}, text="<html>waf</html>"),
                SimpleNamespace(status_code=403, headers={}, text="<html>waf</html>"),
            ]
        )
        calls = []
        api.http_client = SimpleNamespace(
            get=lambda url, **kw: (calls.append(url), next(responses))[1]
        )
        api.pacer = SimpleNamespace(
            retry_delay=lambda status, headers, attempt: 0.0,
            record_outcome=lambda *args, **kwargs: None,
        )
        with self.assertRaises(RateLimitedError) as ctx:
            api._get_browser("https://www.tiktok.com/api/rate-limited")
        self.assertEqual(ctx.exception.status, 403)
        self.assertEqual(len(calls), 2)  # one bounded retry, then the raise

    def test_retry_disabled_callers_still_receive_the_raw_response(self):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        api._wait_for_gap = lambda context="api": None
        api.http_client = SimpleNamespace(
            get=lambda url, **kw: SimpleNamespace(
                status_code=403, headers={}, text="gate"
            )
        )
        api.pacer = SimpleNamespace(
            retry_delay=lambda status, headers, attempt: 0.0,
            record_outcome=lambda *args, **kwargs: None,
        )
        result = api._get_browser(
            "https://www.tiktok.com/@user/live", retry=False
        )
        self.assertEqual(result.status_code, 403)  # raw page/response returned

    def test_resolve_stream_spreads_a_persistent_limit_as_blocked(self):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        api._wait_for_gap = lambda context="api": None
        blocked = RateLimitedError("waf", status=403)
        with patch.object(api, "_room_info_payload", side_effect=blocked):
            with self.assertRaises(RateLimitedError):
                api.resolve_stream("123", user="creator")
        # A *transient* transport error is still treated as "not reachable",
        # not as live data.
        with patch.object(api, "_room_info_payload", side_effect=OSError("reset")):
            live, _, streams = api.resolve_stream("123", user="creator")
        self.assertEqual(live, False)


class DownloadHeaderTests(unittest.TestCase):
    def test_download_carries_the_browser_media_header_set(self):
        api = TikTokAPI(proxy=None, cookies=None, use_tikrec=False)
        api._wait_for_gap = lambda context="api": None
        real_client = api._shared_client
        self.addCleanup(real_client.close)
        requests_called = []

        class Stream:
            def raise_for_status(self):
                pass

            def iter_content(self, chunk_size):
                return iter([b"chunk"])

            def close(self):
                pass

        class StreamClient:
            def get(self, url, **kwargs):
                requests_called.append(kwargs)
                return Stream()

        api._http_client_stream = StreamClient()
        chunks = list(api.download_live_stream("https://cdn.example/x.flv"))
        self.assertEqual(chunks, [b"chunk"])
        headers = {str(k).lower(): str(v) for k, v in requests_called[0]["headers"].items()}
        self.assertNotIn("python-requests", headers.get("user-agent", ""))
        self.assertIn("chrome", headers.get("user-agent", "").lower())
        # The media fetch metadata the old path simply never sent.
        self.assertEqual(headers.get("sec-fetch-dest"), "video", headers)
        self.assertEqual(headers.get("sec-fetch-mode"), "no-cors", headers)
        self.assertIn(headers.get("sec-fetch-site"), ("cross-site", "same-site"))
        self.assertEqual(headers.get("referer"), "https://www.tiktok.com/", headers)


if __name__ == "__main__":
    unittest.main()
