"""Discord Rich Presence wiring: activity building, IPC framing, settings.

The transport itself is exercised against the real Discord client during
development (an unregistered Client ID must come back as state
"invalid"); here the framing/activity logic runs against fakes so the
suite stays offline and deterministic.
"""
import asyncio
import http.client
import json
import struct
import tempfile
import time
import types
import unittest
from pathlib import Path

from tests._path import ROOT  # noqa: F401
from gui.webapp import discord_rpc
from gui.webapp import server as server_mod
from gui.webapp.discord_rpc import DiscordRpc

WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"
NOW = 1_700_000_000.0


def _read(name):
    return (WEB / name).read_text(encoding="utf-8")


def _function_source(js, name):
    start = js.index("function " + name + "(")
    nxt = js.find("\nfunction ", start + 10)
    return js[start:nxt if nxt != -1 else len(js)]


class BuildActivityTests(unittest.TestCase):
    def test_recording_single_creator(self):
        activity = discord_rpc.build_activity(
            recordings=[("alice", NOW - 65, "recording")], now=NOW,
        )
        self.assertEqual(activity["details"], "Recording @alice")
        self.assertEqual(activity["state"], "Capturing the stream")
        self.assertEqual(activity["timestamps"], {"start": int((NOW - 65) * 1000)})
        self.assertEqual(activity["assets"]["large_image"], "logo")
        self.assertEqual(activity["assets"]["small_image"], "live")
        self.assertFalse(activity["instance"])
        labels = [b["label"] for b in activity["buttons"]]
        self.assertEqual(labels, ["GitHub repository", "View @alice on TikTok"])
        self.assertEqual(activity["buttons"][0]["url"], discord_rpc.REPO_URL)
        self.assertEqual(
            activity["buttons"][1]["url"], "https://www.tiktok.com/@alice"
        )

    def test_recording_multiple_creators_uses_party(self):
        activity = discord_rpc.build_activity(
            recordings=[
                ("bob", NOW - 10, "recording"),
                ("alice", NOW - 300, "recording"),
            ],
            max_concurrent=9, now=NOW,
        )
        self.assertEqual(activity["details"], "Recording 2 creators")
        self.assertEqual(activity["party"]["size"], [2, 9])
        # Oldest recording anchors the timer; only the GitHub button fits.
        self.assertEqual(activity["timestamps"], {"start": int((NOW - 300) * 1000)})
        self.assertEqual(len(activity["buttons"]), 1)
        self.assertEqual(activity["buttons"][0]["url"], discord_rpc.REPO_URL)

    def test_converting_watching_idle_priority(self):
        converting = discord_rpc.build_activity(
            converting=[("carol", NOW - 30, "converting")], now=NOW,
        )
        self.assertIn("Converting @carol", converting["details"])
        self.assertEqual(converting["assets"]["small_text"], "Converting")

        watching = discord_rpc.build_activity(
            watching=("dave", NOW - 12), now=NOW,
        )
        self.assertEqual(watching["details"], "Watching @dave")
        self.assertEqual(watching["timestamps"], {"start": int((NOW - 12) * 1000)})

        # Recording beats watching when both are happening.
        both = discord_rpc.build_activity(
            recordings=[("alice", NOW, "recording")],
            watching=("dave", NOW), now=NOW,
        )
        self.assertEqual(both["details"], "Recording @alice")

    def test_idle_states(self):
        # Idle card is just the app name (set by Discord from the portal
        # registration) plus the state line: no repeated details line
        # and no elapsed timer.
        idle = discord_rpc.build_activity(boot_at=NOW - 3600, now=NOW)
        self.assertNotIn("details", idle)
        self.assertNotIn("details_url", idle)
        self.assertNotIn("timestamps", idle)
        self.assertEqual(idle["state"], "Browsing the Studio")
        self.assertEqual(idle["status_display_type"], 1)
        self.assertEqual(idle["buttons"][0]["url"], discord_rpc.REPO_URL)
        self.assertEqual(idle["assets"]["large_text"], "Live Recorder Studio")

        one_live = discord_rpc.build_activity(live_count=1, boot_at=NOW, now=NOW)
        self.assertEqual(one_live["state"], "1 creator live now")
        three_live = discord_rpc.build_activity(live_count=3, boot_at=NOW, now=NOW)
        self.assertEqual(three_live["state"], "3 creators live now")

    def test_long_values_are_truncated_to_discord_limits(self):
        activity = discord_rpc.build_activity(
            recordings=[("x" * 200, NOW, "recording")], now=NOW,
        )
        self.assertLessEqual(len(activity["details"].encode("utf-8")), 128)
        for button in activity["buttons"]:
            self.assertLessEqual(len(button["label"].encode("utf-8")), 32)

    def test_clickable_fields_and_type_are_set(self):
        # Buttons never render on the owner's own profile (Discord docs),
        # so the repo link also rides on the documented clickable fields:
        # type/status_display_type explicit, state links to the repo,
        # details links to the creator (or the repo when idle/multi),
        # and the artwork links to the repo.
        repo = discord_rpc.REPO_URL
        cases = [
            ({"recordings": [("alice", NOW, "recording")]},
             "https://www.tiktok.com/@alice"),
            ({"recordings": [("a", NOW, "recording"), ("b", NOW, "recording")]}, repo),
            ({"converting": [("carol", NOW, "converting")]},
             "https://www.tiktok.com/@carol"),
            ({"watching": ("dave", NOW)}, "https://www.tiktok.com/@dave"),
            ({}, None),  # idle: no details line at all
            ({"live_count": 2}, None),
        ]
        for kwargs, expected_details_url in cases:
            activity = discord_rpc.build_activity(now=NOW, **kwargs)
            self.assertEqual(activity["type"], 0, kwargs)
            if expected_details_url is None:
                self.assertNotIn("details_url", activity, kwargs)
                self.assertEqual(activity["status_display_type"], 1, kwargs)
            else:
                self.assertEqual(activity["status_display_type"], 2, kwargs)
                self.assertEqual(activity["details_url"], expected_details_url, kwargs)
            self.assertEqual(activity["state_url"], repo, kwargs)
            self.assertEqual(activity["assets"]["large_url"], repo, kwargs)
            self.assertEqual(activity["buttons"][0]["url"], repo, kwargs)

    def test_github_button_is_always_present(self):
        for kwargs in (
            {},
            {"live_count": 2},
            {"watching": ("erin", NOW)},
            {"converting": [("erin", NOW, "converting")]},
            {"recordings": [("a", NOW, "recording"), ("b", NOW, "recording")]},
        ):
            activity = discord_rpc.build_activity(now=NOW, **kwargs)
            self.assertEqual(activity["buttons"][0]["url"], discord_rpc.REPO_URL)
            self.assertLessEqual(len(activity["buttons"]), 2)


class FramingTests(unittest.TestCase):
    def test_frame_layout(self):
        body = b'{"v":1}'
        framed = discord_rpc._frame_bytes(0, body)
        opcode, length = struct.unpack_from("<II", framed, 0)
        self.assertEqual((opcode, length), (0, len(body)))
        self.assertEqual(framed[8:], body)

    def test_set_activity_payload_shape(self):
        payload = discord_rpc._set_activity_payload({"details": "x"})
        self.assertEqual(payload["cmd"], "SET_ACTIVITY")
        self.assertEqual(payload["args"]["activity"], {"details": "x"})
        self.assertIsInstance(payload["args"]["pid"], int)
        self.assertTrue(payload["nonce"])
        clear = discord_rpc._set_activity_payload(None)
        self.assertIsNone(clear["args"]["activity"])


class _FakeTransport:
    def __init__(self):
        self.written = bytearray()
        self.closed = False

    def write(self, data):
        self.written += data

    def close(self):
        self.closed = True

    def is_closing(self):
        return self.closed


class ProtocolTests(unittest.TestCase):
    def test_ping_gets_pong_and_ready_resolves_split_frames(self):
        async def run():
            client = DiscordRpc()
            loop = asyncio.get_running_loop()
            conn = {
                "transport": None,
                "ready": loop.create_future(),
                "lost": loop.create_future(),
                "close": None,
            }
            proto = discord_rpc._Protocol(client, conn)
            transport = _FakeTransport()
            proto.connection_made(transport)

            ping_body = json.dumps({"nonce": "n1"}).encode()
            proto.data_received(discord_rpc._frame_bytes(3, ping_body))
            opcode, length = struct.unpack_from("<II", bytes(transport.written), 0)
            self.assertEqual(opcode, 4)
            self.assertEqual(bytes(transport.written[8:8 + length]), ping_body)

            ready = discord_rpc._frame_bytes(
                1, json.dumps({"cmd": "DISPATCH", "evt": "READY"}).encode()
            )
            proto.data_received(ready[:5])   # split mid-header
            self.assertFalse(conn["ready"].done())
            proto.data_received(ready[5:])
            self.assertTrue(conn["ready"].result())

            proto.data_received(
                discord_rpc._frame_bytes(2, b'{"code": 4000, "message": "Client ID is Invalid"}')
            )
            self.assertTrue(conn["lost"].done())
            self.assertEqual(conn["close"]["code"], 4000)

        asyncio.run(run())


class ClientStateTests(unittest.TestCase):
    def test_off_by_default_and_no_id_state(self):
        rpc = DiscordRpc()
        self.assertEqual(rpc.status()["state"], "off")
        rpc.configure(True, "")
        self.assertEqual(rpc.status()["state"], "no-id")
        self.assertIsNone(rpc._thread)  # nothing to connect to yet

    def test_update_dedupes_identical_activity(self):
        rpc = DiscordRpc()
        activity = {"details": "Recording @alice"}
        rpc.update(activity)
        first = rpc._desired
        rpc.update(dict(activity))  # equal but a different object
        self.assertIs(rpc._desired, first)
        rpc.update({"details": "Watching @bob"})
        self.assertIsNot(rpc._desired, first)
        rpc.update(None)
        self.assertIsNone(rpc._desired)

    def test_enable_with_id_spawns_thread_and_shutdown_stops_it(self):
        rpc = DiscordRpc()
        rpc.configure(True, "123456789012345678")
        self.assertIsNotNone(rpc._thread)
        rpc.shutdown()
        self.assertFalse(rpc._thread.is_alive() if rpc._thread else False)
        self.assertEqual(rpc.status()["state"], "off")


class StateActivityTests(unittest.TestCase):
    """STATE._discord_activity against fake jobs/accounts/preview."""

    def setUp(self):
        self.state = server_mod.STATE
        self._saved_settings = {
            k: self.state.settings.get(k)
            for k in ("discord_presence", "discord_client_id", "max_concurrent")
        }
        self._saved_jobs = dict(self.state.jobs)
        self._saved_accounts = dict(self.state.accounts)
        self._saved_preview = self.state._preview_activity
        self._saved_boot = self.state._boot_at
        self.state.jobs.clear()
        self.state.accounts.clear()
        self.state._preview_activity = None
        self.state._boot_at = NOW - 10

    def tearDown(self):
        self.state.settings.update(self._saved_settings)
        self.state.jobs.clear()
        self.state.jobs.update(self._saved_jobs)
        self.state.accounts.clear()
        self.state.accounts.update(self._saved_accounts)
        self.state._preview_activity = self._saved_preview
        self.state._boot_at = self._saved_boot

    def _job(self, status, started, running=True):
        return types.SimpleNamespace(
            is_running=lambda: running,
            stats=types.SimpleNamespace(status=status, started_at=started),
        )

    def test_disabled_returns_none(self):
        self.state.settings["discord_presence"] = False
        self.assertIsNone(self.state._discord_activity())

    def test_recording_then_idle_from_jobs(self):
        self.state.settings["discord_presence"] = True
        self.state.accounts["alice"] = {"username": "alice", "live": True}
        self.state.jobs["alice"] = self._job("recording", NOW - 42)
        activity = self.state._discord_activity()
        self.assertEqual(activity["details"], "Recording @alice")
        self.assertEqual(activity["timestamps"], {"start": int((NOW - 42) * 1000)})

        self.state.jobs["alice"] = self._job("recording", NOW - 42, running=False)
        activity = self.state._discord_activity()
        self.assertEqual(activity["state"], "1 creator live now")

    def test_preview_watching_and_expiry(self):
        self.state.settings["discord_presence"] = True
        self.state.accounts["bob"] = {"username": "bob", "live": True}
        self.state.note_preview("bob")
        activity = self.state._discord_activity()
        self.assertEqual(activity["details"], "Watching @bob")

        self.state._preview_activity["seen"] = time.time() - 3600
        activity = self.state._discord_activity()
        self.assertNotEqual(activity.get("details"), "Watching @bob")


class EffectiveClientIdTests(unittest.TestCase):
    """Blank Settings id falls back to the built-in shared app id."""

    def setUp(self):
        self.state = server_mod.STATE
        self._saved_id = self.state.settings.get("discord_client_id")
        self._saved_shared = discord_rpc.SHARED_CLIENT_ID

    def tearDown(self):
        self.state.settings["discord_client_id"] = self._saved_id
        discord_rpc.SHARED_CLIENT_ID = self._saved_shared

    def test_blank_uses_shared_builtin(self):
        discord_rpc.SHARED_CLIENT_ID = "111111111111111111"
        self.state.settings["discord_client_id"] = ""
        self.assertEqual(
            self.state._effective_discord_client_id(), "111111111111111111"
        )

    def test_user_override_wins_over_shared(self):
        discord_rpc.SHARED_CLIENT_ID = "111111111111111111"
        self.state.settings["discord_client_id"] = "222222222222222222"
        self.assertEqual(
            self.state._effective_discord_client_id(), "222222222222222222"
        )

    def test_none_configured_anywhere(self):
        discord_rpc.SHARED_CLIENT_ID = ""
        self.state.settings["discord_client_id"] = "  "
        self.assertEqual(self.state._effective_discord_client_id(), "")


class DefaultsTests(unittest.TestCase):
    def test_presence_off_by_default(self):
        from gui.webapp.state import DEFAULT_SETTINGS

        self.assertIs(DEFAULT_SETTINGS["discord_presence"], False)
        self.assertEqual(DEFAULT_SETTINGS["discord_client_id"], "")


def _request(port, method, target, body=None, headers=None, timeout=5):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    conn.request(method, target, body=body, headers=headers or {})
    res = conn.getresponse()
    payload = res.read()
    conn.close()
    return res.status, payload


class DiscordSettingsLiveTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self._saved = {
            k: server_mod.STATE.settings.get(k)
            for k in ("discord_presence", "discord_client_id", "output_dir")
        }
        server_mod.STATE.settings["output_dir"] = self.tmp.name
        server_mod.STATE.settings["discord_presence"] = False
        server_mod.STATE.settings["discord_client_id"] = ""
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)

    def tearDown(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        server_mod.STATE.settings.update(self._saved)
        client = getattr(server_mod.STATE, "_discord_client", None)
        if client is not None:
            client.shutdown()
            server_mod.STATE._discord_client = None
        try:
            server_mod.STATE.save()
        except Exception:
            pass
        self.tmp.cleanup()

    def _put(self, payload):
        status, body = _request(
            self.port, "PUT", "/api/settings", body=json.dumps(payload),
            headers={"Content-Type": "application/json"},
        )
        return status, json.loads(body) if body else {}

    def test_valid_client_id_accepted_while_off(self):
        status, data = self._put({"discord_client_id": "123456789012345678"})
        self.assertEqual(status, 200, data)
        self.assertEqual(data["settings"]["discord_client_id"], "123456789012345678")
        self.assertIs(data["settings"]["discord_presence"], False)
        # Presence off: no client/thread may be spawned by the save.
        self.assertIsNone(
            getattr(server_mod.STATE, "_discord_client", None)
        )

    def test_malformed_client_id_rejected(self):
        for bad in ("abc", "12345", "12345678901234567890x", "12 34"):
            status, data = self._put({"discord_client_id": bad})
            self.assertEqual(status, 400, (bad, data))

    def test_non_string_client_id_rejected(self):
        status, _data = self._put({"discord_client_id": 123456789012345678})
        self.assertEqual(status, 400)

    def test_bootstrap_reports_discord_status(self):
        status, body = _request(self.port, "GET", "/api/bootstrap")
        self.assertEqual(status, 200)
        data = json.loads(body)
        self.assertIn("discord", data)
        self.assertIs(data["discord"]["enabled"], False)


class DiscordUiTests(unittest.TestCase):
    def setUp(self):
        self.js = _read("app.js")
        self.html = _read("index.html")

    def test_settings_fields_exist(self):
        self.assertIn('id="setDiscordPresence"', self.html)
        self.assertIn('id="setDiscordClientId"', self.html)
        self.assertIn('id="discordStatus"', self.html)

    def test_fill_save_reset_wiring(self):
        fill = _function_source(self.js, "fillSettings")
        self.assertIn('$("#setDiscordPresence").checked = !!s.discord_presence;', fill)
        self.assertIn('$("#setDiscordClientId").value = s.discord_client_id || "";', fill)
        save = _function_source(self.js, "saveSettings")
        self.assertIn("discord_presence: $(\"#setDiscordPresence\").checked,", save)
        self.assertIn(
            'discord_client_id: ($("#setDiscordClientId").value || "").trim(),', save
        )
        reset = self.js[
            self.js.index('$("#resetSettings").addEventListener'):
            self.js.index('$("#checkUpdateBtn")')
        ]
        self.assertIn('$("#setDiscordPresence").checked = false;', reset)
        self.assertIn('$("#setDiscordClientId").value = "";', reset)

    def test_status_renderer_covers_states(self):
        body = _function_source(self.js, "renderDiscordStatus")
        for state in ("connected", "invalid", "no-id"):
            self.assertIn(f'"{state}"', body)


if __name__ == "__main__":
    unittest.main()
