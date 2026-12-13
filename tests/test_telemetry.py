"""Tests for anonymous telemetry: privacy allowlist, queue, opt-out, hooks."""
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from tests._path import ROOT, SRC  # noqa: F401

from gui.webapp.telemetry import (
    HEARTBEAT_INTERVAL_S,
    MAX_QUEUE_EVENTS,
    TelemetryClient,
    classify_error,
)
from gui.webapp import state as state_mod


class FakeTransport:
    def __init__(self, ok=True):
        self.ok = ok
        self.calls = []

    def __call__(self, url, payload, timeout):
        self.calls.append((url, payload, timeout))
        return self.ok

    @property
    def events(self):
        out = []
        for _url, payload, _timeout in self.calls:
            out.extend(payload.get("events") or [])
        return out


def make_client(tmp, transport=None, **kwargs):
    kwargs.setdefault("endpoint", "https://collector.example.test")
    kwargs.setdefault("app_version", "7.8.1")
    return TelemetryClient(data_dir=tmp, transport=transport or FakeTransport(), **kwargs)


def _clear_suppression_env(case):
    """These tests construct real clients (fake transport), so undo the
    test-suite/CI telemetry suppression that tests/_path.py and hosted CI
    would otherwise apply."""
    patcher = patch.dict(os.environ)
    patcher.start()
    case.addCleanup(patcher.stop)
    for key in ("TLR_TELEMETRY", "CI", "PYTEST_CURRENT_TEST"):
        os.environ.pop(key, None)


class TelemetryClientTests(unittest.TestCase):
    def setUp(self):
        _clear_suppression_env(self)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def test_install_id_is_persistent_across_instances(self):
        first = make_client(self.tmp.name)
        second = make_client(self.tmp.name)
        self.assertEqual(first.install_id, second.install_id)
        self.assertEqual(len(first.install_id), 36)

    def test_corrupt_state_file_regenerates_id_and_empty_queue(self):
        broken = Path(self.tmp.name) / "telemetry_state.json"
        broken.write_text("{not json", encoding="utf-8")
        client = make_client(self.tmp.name)
        self.assertTrue(client.install_id)
        self.assertEqual(client.queued, 0)

    def test_events_are_allowlisted_and_never_carry_user_data(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        # Tracked creator usernames are collected (handles only); every other
        # sensitive field is dropped even if a caller mistakenly passes it.
        client.track(
            "recording_started",
            username="@Alice_Secret",
            url="https://www.tiktok.com/@alice_secret/live",
            filename="alice_secret-2024.mp4",
            cookie="sessionid=abc",
            automatic=True,
            account_count=3,
        )
        client.track("app_error", error_kind="network", error_stage="recording", message="alice_secret failed")
        self.assertEqual(client.flush_sync(), 2)
        blob = json.dumps(transport.events)
        for forbidden in ("tiktok.com", ".mp4", "sessionid"):
            self.assertNotIn(forbidden, blob)
        started = transport.events[0]
        self.assertEqual(started["username"], "alice_secret")
        self.assertEqual(
            set(started),
            {
                "event_id", "install_id", "session_id", "type", "ts",
                "app_version", "os", "arch", "automatic", "account_count", "username",
            },
        )
        # Free-text messages are never sent on error events either.
        self.assertNotIn("message", transport.events[1])

    def test_snapshot_tracked_usernames_filtered_and_deduped(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        client.heartbeat(snapshot={
            "tracked_usernames": ["@Alice", "bob_1", "bad name!", "alice", "x" * 80],
            "poll_interval_sec": 90,
            "proxy": "http://user:pass@host:8080",
            "accounts_tracked": 2,
        })
        client.flush_sync()
        snap = transport.events[0]["snapshot"]
        self.assertEqual(snap["tracked_usernames"], ["alice", "bob_1"])
        self.assertEqual(snap["poll_interval_sec"], 90)
        self.assertNotIn("proxy", snap)
        self.assertNotIn("pass@host", json.dumps(snap))

    def test_snapshot_hardware_fields_sanitized_and_bounded(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        client.heartbeat(snapshot={
            "cpu_model": "Intel(R) Core(TM) i7-12700K",
            "gpu_model": "NVIDIA GeForce RTX 4070",
            "cpu_logical_cores": 16,
            "ram_total_gb": 31.7,
            "ram_available_gb": 12.25,
            "ram_used_pct": 61.5,
            "gpu_count": 1,
            "gpu_vram_mb": 12288,
            "os_version": "10.0.22631",
            "tz_offset_minutes": 330,
            "system_uptime_sec": 86400,
        })
        client.flush_sync()
        snap = transport.events[0]["snapshot"]
        self.assertEqual(snap["cpu_model"], "Intel Core i7-12700K")
        self.assertEqual(snap["gpu_model"], "NVIDIA GeForce RTX 4070")
        self.assertEqual(snap["ram_total_gb"], 31.7)
        self.assertEqual(snap["cpu_logical_cores"], 16)
        self.assertEqual(snap["os_version"], "10.0.22631")
        self.assertEqual(snap["tz_offset_minutes"], 330)

    def test_snapshot_hardware_text_rejects_paths_and_junk(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        client.heartbeat(snapshot={
            # Path/identity-shaped strings must never pass through as models.
            "cpu_model": "C:\\Users\\alice_secret\\cpu",
            "gpu_model": "https://example.test/@alice_secret",
            "os_version": "not-a-version",
            "ram_used_pct": 150,  # clamped to the 0..100 bound
            "hostname": "alice-pc",
            "local_ip": "192.168.1.50",
        })
        client.flush_sync()
        snap = transport.events[0]["snapshot"]
        self.assertNotIn("cpu_model", snap)
        self.assertNotIn("gpu_model", snap)
        self.assertNotIn("os_version", snap)
        self.assertNotIn("hostname", snap)
        self.assertNotIn("local_ip", snap)
        self.assertEqual(snap["ram_used_pct"], 100)
        blob = json.dumps(snap)
        self.assertNotIn("alice_secret", blob)
        self.assertNotIn("192.168", blob)

    def test_collect_system_info_reports_this_machine_coarsely(self):
        from gui.webapp.telemetry import collect_system_info

        info = collect_system_info()  # must never raise, on any platform
        self.assertIsInstance(info, dict)
        self.assertGreaterEqual(info.get("cpu_logical_cores", 0), 1)
        self.assertGreater(info.get("ram_total_gb", 0), 0)

    def test_heartbeat_interval_is_five_minutes(self):
        self.assertEqual(HEARTBEAT_INTERVAL_S, 300.0)

    def test_error_classification_returns_coarse_kind_only(self):
        kind, stage, _detail = classify_error(
            "ffmpeg was not found while saving alice-2024-01-01.mp4", "recording"
        )
        self.assertEqual((kind, stage), ("ffmpeg_missing", "recording"))
        kind, _stage, _detail = classify_error("Connection reset by peer for @alice", "app")
        self.assertEqual(kind, "network")
        kind, _stage, _detail = classify_error("something entirely unexpected", "app")
        self.assertEqual(kind, "other")

    def test_error_classification_carries_a_safe_detail_code(self):
        # The dashboard used to show only "other · app/recording" for all of
        # these. Each must now classify to a specific kind + code detail —
        # and the detail must never contain message fragments (names/paths).
        from gui.webapp.telemetry import ERROR_DETAIL_RE

        cases = [
            ("Stream ended with no data.", "recording", "stream_stalled", "stream_ended_no_data"),
            (
                "Write/disk error: [WinError 32] The process cannot access the file "
                "TK_secret_2024.mp4 because it is being used by another process",
                "recording", "file_in_use", "winerror_32",
            ),
            ("403 Client Error: Forbidden for url: https://example.test/@alice_secret", "app", "blocked_or_challenge", "http_403"),
            ("429 Client Error: Too Many Requests for url: https://example.test/x", "app", "rate_limited", "http_429"),
            ("[Errno 13] Permission denied: '/home/alice/secret/state.json'", "storage", "permission_denied", "errno_13"),
            ("Could not optimize TK_secret_2024.mp4: ffmpeg failed with returncode: 1", "app", "conversion_failed", "exit_1"),
            ("Failed to perform, curl: (28) Connection timed out after 30s for @alice_secret", "recording", "timeout", "curl_28"),
            ("curl: (6) Could not resolve hostname: stream.example.test", "app", "live_detection_failed", "curl_6"),
            ("Connection reset by peer for @alice_secret", "app", "network", "connection_reset"),
            ("Timed out after 30s waiting for @alice_secret", "recording", "timeout", "timed_out"),
            ("UnexpectedTokenXYZError: boom for @alice_secret", "app", "other", "unexpectedtokenxyzerror"),
        ]
        for message, stage, want_kind, want_detail in cases:
            with self.subTest(message=message):
                kind, got_stage, detail = classify_error(message, stage)
                self.assertEqual(kind, want_kind)
                self.assertEqual(got_stage, stage)
                self.assertEqual(detail, want_detail)
                self.assertRegex(detail, ERROR_DETAIL_RE)
                self.assertNotIn("alice", detail)
                self.assertNotIn("secret", detail)
                self.assertNotIn("/", detail)

    def test_error_detail_flows_into_events_and_bad_details_are_dropped(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        self.assertTrue(client.recording_failed(
            error_kind="file_in_use", error_stage="recording", error_detail="winerror_32",
        ))
        self.assertTrue(client.app_error(
            error_kind="network", error_stage="app", error_detail="Alice Secret Path",
        ))
        self.assertEqual(client.flush_sync(), 2)
        by_type = {e["type"]: e for e in transport.events}
        self.assertEqual(by_type["recording_failed"]["error_detail"], "winerror_32")
        self.assertEqual(by_type["recording_failed"]["error_kind"], "file_in_use")
        # A detail that is not a bare slug (raw message fragments) is dropped,
        # never transmitted.
        self.assertNotIn("error_detail", by_type["app_error"])
        self.assertNotIn("Alice", json.dumps(by_type["app_error"]))

    def test_offline_queue_persists_and_retries_later(self):
        failing = FakeTransport(ok=False)
        client = make_client(self.tmp.name, failing)
        client.app_started()
        client.recording_completed(duration_sec=12.5, size_bytes=1024 * 1024)
        self.assertEqual(client.flush_sync(), 0)
        self.assertEqual(client.queued, 2)
        # A fresh client (next launch when back online) reloads the queue.
        transport = FakeTransport()
        retry = make_client(self.tmp.name, transport)
        self.assertEqual(retry.install_id, client.install_id)
        self.assertEqual(retry.queued, 2)
        self.assertEqual(retry.flush_sync(), 2)
        self.assertEqual(
            [e["type"] for e in transport.events],
            ["app_started", "recording_completed"],
        )
        self.assertEqual(transport.events[1]["file_size_mb"], 1.0)

    def test_queue_is_bounded_oldest_dropped(self):
        client = make_client(self.tmp.name)
        for _ in range(MAX_QUEUE_EVENTS + 25):
            client.track("heartbeat")
        self.assertEqual(client.queued, MAX_QUEUE_EVENTS)

    def test_disabled_client_drops_events_and_clears_queue(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        client.app_started()
        self.assertEqual(client.queued, 1)
        client.set_enabled(False)
        self.assertEqual(client.queued, 0)
        self.assertFalse(client.enabled)
        self.assertFalse(client.track("heartbeat"))
        self.assertEqual(client.flush_sync(), 0)

    def test_empty_endpoint_falls_back_to_default_collector(self):
        # Regression: the telemetry_endpoint setting defaults to "", which
        # must mean "built-in collector", not "send nowhere".
        from gui.webapp.telemetry import DEFAULT_ENDPOINT

        client = TelemetryClient(
            data_dir=self.tmp.name,
            endpoint="",
            enabled=True,
            transport=FakeTransport(),
        )
        self.assertEqual(client.endpoint, DEFAULT_ENDPOINT)
        self.assertTrue(client.enabled)
        self.assertTrue(client.track("heartbeat"))

    def test_ci_env_disables_telemetry(self):
        # GitHub Actions (and most CI) set CI=true. Test suites run via
        # build.bat's preflight must never phone the production collector.
        with patch.dict(os.environ, {"CI": "true"}):
            client = make_client(self.tmp.name)
            self.assertFalse(client.enabled)
            self.assertFalse(client.track("heartbeat"))

    def test_pytest_env_disables_telemetry(self):
        with patch.dict(os.environ, {"PYTEST_CURRENT_TEST": "tests/x.py::t (setup)"}):
            client = make_client(self.tmp.name)
            self.assertFalse(client.enabled)

    def test_ci_false_does_not_disable_telemetry(self):
        with patch.dict(os.environ, {"CI": "false"}):
            client = make_client(self.tmp.name)
            self.assertTrue(client.enabled)

    def test_env_var_disables_regardless_of_setting(self):
        with patch.dict(os.environ, {"TLR_TELEMETRY": "0"}):
            client = TelemetryClient(
                data_dir=self.tmp.name,
                endpoint="https://collector.example.test",
                enabled=True,
                transport=FakeTransport(),
            )
            self.assertFalse(client.enabled)
            self.assertFalse(client.track("heartbeat"))

    def test_app_error_is_deduped_per_kind_and_stage(self):
        client = make_client(self.tmp.name)
        self.assertTrue(client.app_error(error_kind="network", error_stage="app"))
        self.assertFalse(client.app_error(error_kind="network", error_stage="app"))
        self.assertTrue(client.app_error(error_kind="network", error_stage="recording"))
        self.assertEqual(client.queued, 2)

    def test_unknown_event_types_are_rejected(self):
        client = make_client(self.tmp.name)
        self.assertFalse(client.track("user_viewed_creator"))
        self.assertEqual(client.queued, 0)

    def test_shutdown_event_carries_session_duration(self):
        now = [1000.0]
        transport = FakeTransport()
        client = TelemetryClient(
            data_dir=self.tmp.name,
            endpoint="https://collector.example.test",
            transport=transport,
            clock=lambda: now[0],
        )
        client.app_started()
        now[0] = 1090.0
        client.app_shutdown()
        self.assertEqual(client.flush_sync(), 2)
        shutdown = [e for e in transport.events if e["type"] == "app_shutdown"][0]
        self.assertEqual(shutdown["duration_sec"], 90.0)


class TelemetryStateIntegrationTests(unittest.TestCase):
    """AppState hooks send events but can never raise into app code."""

    def setUp(self):
        _clear_suppression_env(self)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.db_patcher = patch.object(
            state_mod, "STATE_DB_PATH", Path(self.tmp.name) / "gui_state.sqlite3"
        )
        self.db_patcher.start()
        self.addCleanup(self.db_patcher.stop)
        self.app = state_mod.AppState()
        self.addCleanup(self.app.shutdown)

    def test_snapshot_includes_tracked_usernames_and_no_secrets(self):
        self.app.add_account("alice")
        self.app.add_account("bob_1")
        self.app.settings["proxy"] = "http://user:hunter2@proxy.example:8080"
        self.app.settings["webhook_url"] = "https://discord.example/secret-webhook"
        snap = self.app._telemetry_snapshot()
        self.assertEqual(sorted(snap["tracked_usernames"]), ["alice", "bob_1"])
        # Hardware snapshot is merged in (values depend on the test machine,
        # but the fields must be present and secret-free).
        self.assertGreaterEqual(snap.get("cpu_logical_cores", 0), 1)
        self.assertGreater(snap.get("ram_total_gb", 0), 0)
        blob = json.dumps(snap)
        self.assertNotIn("hunter2", blob)
        self.assertNotIn("secret-webhook", blob)
        self.assertNotIn("proxy", snap)
        self.assertNotIn("webhook_url", snap)

    def test_defaults_include_telemetry_opt_out(self):
        self.assertIn("telemetry_enabled", state_mod.DEFAULT_SETTINGS)
        self.assertIn("telemetry_enabled", self.app.settings)

    def test_start_and_shutdown_report_lifecycle(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        self.app._telemetry_client = client
        self.assertTrue(self.app.start())
        self.app.shutdown()
        types = [e["type"] for e in transport.events]
        self.assertIn("app_started", types)
        self.assertIn("app_shutdown", types)
        self.assertIsNone(self.app._telemetry_client)

    def test_error_log_reports_coarse_error_only(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        self.app._telemetry_client = client
        # move clock far forward per call is unnecessary: first error counts
        self.app.log("error", "ffmpeg was not found for @alice_secret stream")
        self.assertEqual(client.flush_sync(), 1)
        event = transport.events[0]
        self.assertEqual(event["type"], "app_error")
        self.assertEqual(event["error_kind"], "ffmpeg_missing")
        self.assertEqual(event["error_detail"], "ffmpeg_missing")
        self.assertNotIn("alice_secret", json.dumps(event))

    def test_disabling_via_settings_clears_queue(self):
        transport = FakeTransport()
        client = make_client(self.tmp.name, transport)
        self.app._telemetry_client = client
        self.app._track_telemetry("recording_started", automatic=False, account_count=1)
        self.assertEqual(client.queued, 1)
        self.app.settings["telemetry_enabled"] = False
        self.app.refresh_telemetry()
        self.assertEqual(client.queued, 0)
        self.assertFalse(client.enabled)

    def test_telemetry_failure_never_raises(self):
        def boom(*args, **kwargs):
            raise RuntimeError("network exploded")

        client = make_client(self.tmp.name, boom)
        self.app._telemetry_client = client
        self.app._track_telemetry("heartbeat")  # enqueue only; must not raise
        self.app.log("error", "boom")  # must not raise
        client.flush_sync()  # transport raising is contained
        self.app.shutdown()


class TelemetryUiAndServerWiringTests(unittest.TestCase):
    def test_settings_ui_discloses_telemetry(self):
        html = (Path(ROOT) / "src" / "gui" / "webapp" / "web" / "index.html").read_text(encoding="utf-8")
        js = (Path(ROOT) / "src" / "gui" / "webapp" / "web" / "app.js").read_text(encoding="utf-8")
        self.assertIn('id="setTelemetry"', html)
        self.assertIn("Never", html)
        self.assertIn("stream URLs", html)
        self.assertIn("telemetry_enabled", js)
        server = (Path(ROOT) / "src" / "gui" / "webapp" / "server.py").read_text(encoding="utf-8")
        self.assertIn('"telemetry_enabled"', server)
        self.assertIn("refresh_telemetry", server)
        self.assertIn("/api/telemetry/status", server)


if __name__ == "__main__":
    unittest.main()
