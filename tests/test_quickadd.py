"""Contract tests for one-click account quick-add (backend + shipped UI).

Backend tests start a real local server on an ephemeral port but replace every
TikTok-facing collaborator with a mock, so the suite never touches the network.
Frontend tests read the shipped assets as text, like ``test_player_ui.py``.
"""
from __future__ import annotations

import copy
import http.client
import json
import queue
import re
import shutil
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

from tests._path import ROOT  # noqa: F401

from gui.live_info import LiveInfo
from gui.webapp import server as server_mod
from gui.webapp import state as state_mod
from gui.webapp.paths import avatar_cache_dir

WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"
QUICK_ADD = "/api/accounts/quick-add"


def _request(port, method, target, body=None, headers=None, timeout=5):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    conn.request(method, target, body=body, headers=headers or {})
    res = conn.getresponse()
    payload = res.read()
    conn.close()
    return res.status, payload


def _read(name):
    return (WEB / name).read_text(encoding="utf-8")


def _css_rules(css):
    """Yield (selector, body) pairs from a stylesheet, ignoring @-wrappers."""
    for match in re.finditer(r"([^{}]+)\{([^{}]*)\}", css):
        yield match.group(1).strip(), match.group(2)


def _strip_head(html):
    """The markup between ``.strip-head`` and the strip it titles."""
    start = html.find('class="strip-head"')
    if start < 0:
        return ""
    # The head contains a .strip-actions div, so match the strip's own id and
    # rewind to the opening tag instead of searching for 'class="strip"'.
    strip = html.find('id="strip"', start)
    end = html.rfind("<div", start, strip) if strip >= 0 else -1
    return html[start:end if end >= 0 else start + 4000]


class _QuickAddCase(unittest.TestCase):
    def setUp(self):
        state = server_mod.STATE
        self.tmp = tempfile.TemporaryDirectory()
        self._old_output = state.settings["output_dir"]
        state.settings["output_dir"] = self.tmp.name
        # Each case starts with an empty avatar cache so download counts are
        # deterministic regardless of earlier test runs.
        cache_dir = avatar_cache_dir()
        if cache_dir.exists():
            shutil.rmtree(cache_dir, ignore_errors=True)
        avatar_cache_dir()

        # STATE is a module singleton: restore everything a request may touch.
        self._accounts = copy.deepcopy(state.accounts)
        self._order = list(state.order)
        self._stats = copy.deepcopy(state.stats)
        self._next_check = dict(state._next_check)
        self._check_backoff = dict(state._check_backoff)
        self._manual_stop = set(state._manual_stop)
        self._log_count = len(state.logs)

        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)

        self.fetcher = MagicMock()
        self.fetcher.fetch.return_value = self._live_info()
        # Keep the real add/check logic (state shape, broadcasts, fresh data)
        # but observe calls and make the network layer fully synthetic.
        self.add_mock = MagicMock(wraps=state.add_account)
        self.check_mock = MagicMock(wraps=state.check_account)
        self.patchers = [
            patch.object(state, "save"),
            patch.object(state, "_live_fetcher", return_value=self.fetcher),
            patch.object(
                state_mod, "_cookie_profile",
                return_value={"cookies": {}, "device_id": "test-device"},
            ),
            patch.object(state, "_notify"),
            patch.object(state, "add_account", self.add_mock),
            patch.object(state, "check_account", self.check_mock),
        ]
        for patcher in self.patchers:
            patcher.start()
        self.addCleanup(self._cleanup)

    @staticmethod
    def _live_info(**overrides):
        values = dict(
            is_live=True,
            username=None,  # leave the resolved name alone
            nickname="Quick Nick",
            title="Quick title",
            viewers=321,
            likes=7,
            cover_url="https://cdn.example/cover.jpg",
            avatar_url="https://cdn.example/avatar.jpg",
            room_id="ROOM-1",
            streams=["stream"],
            error=None,
        )
        values.update(overrides)
        return LiveInfo(**values)

    def _cleanup(self):
        for patcher in reversed(self.patchers):
            patcher.stop()
        self.httpd.shutdown()
        self.httpd.server_close()
        server_mod.STATE.settings["output_dir"] = self._old_output
        server_mod.STATE.accounts.clear()
        server_mod.STATE.accounts.update(self._accounts)
        server_mod.STATE.order[:] = self._order
        server_mod.STATE.stats.clear()
        server_mod.STATE.stats.update(self._stats)
        server_mod.STATE._next_check.clear()
        server_mod.STATE._next_check.update(self._next_check)
        server_mod.STATE._check_backoff.clear()
        server_mod.STATE._check_backoff.update(self._check_backoff)
        server_mod.STATE._manual_stop.clear()
        server_mod.STATE._manual_stop.update(self._manual_stop)
        while len(server_mod.STATE.logs) > self._log_count:
            server_mod.STATE.logs.pop()
        self.tmp.cleanup()

    def _post(self, payload, headers=None, target=QUICK_ADD):
        request_headers = {"Content-Type": "application/json"}
        request_headers.update(headers or {})
        return _request(self.port, "POST", target,
                        body=json.dumps(payload), headers=request_headers)

    @staticmethod
    def _drain(events, timeout=2.0):
        collected = []
        deadline = time.monotonic() + timeout
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            try:
                collected.append(events.get(timeout=remaining))
            except queue.Empty:
                break
        return collected


class QuickAddEndpointTests(_QuickAddCase):
    def test_success_returns_full_contract_shape(self):
        status, body = self._post({"username": "quick_creator"})
        self.assertEqual(status, 200, body)
        data = json.loads(body)
        self.assertEqual(set(data), {"account", "added", "live", "error"})
        self.assertIsNone(data["error"])
        self.assertIs(data["added"], True)
        self.assertIsInstance(data["live"], bool)
        self.assertIsInstance(data["account"], dict)
        self.assertEqual(data["account"]["username"], "quick_creator")
        self.assertEqual(data["account"], state_mod.STATE.public_account("quick_creator"))

    def test_returned_account_is_fresh_from_the_check(self):
        self.fetcher.fetch.return_value = self._live_info(
            is_live=True, title="Fresh show", viewers=999, likes=42,
            cover_url="https://cdn.example/fresh-cover.jpg",
            avatar_url="https://cdn.example/fresh-avatar.jpg",
        )
        status, body = self._post({"username": "fresh_creator"})
        self.assertEqual(status, 200, body)
        data = json.loads(body)
        account = data["account"]
        self.assertIs(data["live"], True)
        self.assertIs(account["live"], True)
        self.assertEqual(account["viewers"], 999)
        self.assertEqual(account["likes"], 42)
        self.assertEqual(account["title"], "Fresh show")
        self.assertEqual(account["cover"], "https://cdn.example/fresh-cover.jpg")
        self.assertEqual(account["avatar"], "https://cdn.example/fresh-avatar.jpg")
        self.assertGreater(account["last_checked"], 0)
        self.assertEqual(account, state_mod.STATE.public_account("fresh_creator"))

    def test_existing_account_is_resolved_without_a_duplicate(self):
        first = self._post({"username": "dupe_creator"})
        self.assertEqual(first[0], 200, first[1])
        self.assertIs(json.loads(first[1])["added"], True)

        status, body = self._post({"username": "dupe_creator"})
        self.assertEqual(status, 200, body)
        data = json.loads(body)
        self.assertIs(data["added"], False)
        self.assertIsNone(data["error"])
        self.assertEqual(data["account"]["username"], "dupe_creator")
        self.assertGreaterEqual(self.check_mock.call_count, 2,
                                "an existing account must still be resolved")

        self.assertEqual(len(state_mod.STATE.accounts), len(self._accounts) + 1)
        status, listing = _request(self.port, "GET", "/api/accounts")
        self.assertEqual(status, 200)
        names = [a["username"] for a in json.loads(listing)["accounts"]]
        self.assertEqual(names.count("dupe_creator"), 1)

    def test_resolution_failure_is_a_short_sanitised_error(self):
        self.check_mock.side_effect = RuntimeError(
            "secret /home/alice/cookies.json token=abc123"
        )
        status, body = self._post({"username": "failing_creator"})
        self.assertEqual(status, 200, body)
        data = json.loads(body)
        self.assertEqual(set(data), {"account", "added", "live", "error"})
        self.assertIsInstance(data["account"], dict)
        self.assertIs(data["added"], True)
        self.assertIsInstance(data["error"], str)
        self.assertTrue(data["error"])
        self.assertLess(len(data["error"]), 200)
        for leak in ("secret", "/home/alice", "cookies.json", "abc123", "RuntimeError"):
            self.assertNotIn(leak, data["error"])
            self.assertNotIn(leak, body.decode("utf-8", "replace"))

    def test_accounts_and_account_events_are_broadcast(self):
        events = state_mod.STATE.subscribe()
        try:
            status, body = self._post({"username": "broadcast_creator"})
        finally:
            state_mod.STATE.unsubscribe(events)
        self.assertEqual(status, 200, body)
        received = self._drain(events)
        kinds = [event.get("type") for event in received]
        self.assertIn("accounts", kinds)
        self.assertIn("account", kinds)
        account_events = [e for e in received if e.get("type") == "account"]
        self.assertTrue(
            any((e.get("account") or {}).get("username") == "broadcast_creator"
                for e in account_events),
            kinds,
        )

    def test_empty_and_invalid_usernames_are_rejected(self):
        for payload in (
            {}, {"username": ""}, {"username": "   "}, {"username": None},
            {"username": ["creator"]}, {"username": {"name": "creator"}},
        ):
            status, body = self._post(payload)
            self.assertEqual(status, 400, (payload, body))
            data = json.loads(body)
            self.assertIn("error", data)
            self.assertTrue(data["error"])
            self.assertNotIn("account", data)
        self.add_mock.assert_not_called()
        self.check_mock.assert_not_called()
        self.assertEqual(len(state_mod.STATE.accounts), len(self._accounts))


class QuickAddConcurrencyTests(_QuickAddCase):
    """Concurrent quick-adds must not duplicate the add or the full check."""

    @staticmethod
    def _wait_until(predicate, timeout=5.0):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.01)
        return bool(predicate())

    def test_concurrent_same_name_adds_share_one_completed_check(self):
        state = server_mod.STATE
        barrier = threading.Barrier(2)
        fetch_started = threading.Event()
        release_fetch = threading.Event()

        def blocking_fetch(*args, **kwargs):
            fetch_started.set()
            if not release_fetch.wait(5):
                raise AssertionError("the live-status fetch was never released")
            return self._live_info()

        self.fetcher.fetch.side_effect = blocking_fetch
        bump_mock = MagicMock(wraps=state_mod.bump)
        bump_patcher = patch.object(state_mod, "bump", bump_mock)
        bump_patcher.start()
        self.patchers.append(bump_patcher)

        results = {}

        def post(index):
            # Both requests must be in flight before either check can finish.
            barrier.wait(timeout=5)
            try:
                results[index] = self._post({"username": "race_creator"})
            except Exception as exc:  # keep the failure visible to the main thread
                results[index] = exc

        threads = [threading.Thread(target=post, args=(i,)) for i in range(2)]
        for thread in threads:
            thread.start()
        try:
            self.assertTrue(fetch_started.wait(5), "no live-status fetch started")
            self.assertTrue(
                self._wait_until(lambda: self.check_mock.call_count >= 2),
                "both quick-adds should have reached the status check",
            )
        finally:
            release_fetch.set()
        for thread in threads:
            thread.join(10)
            self.assertFalse(thread.is_alive(), "an HTTP worker did not finish")

        self.assertEqual(set(results), {0, 1})
        for value in results.values():
            self.assertIsInstance(value, tuple, value)

        self.assertEqual([results[i][0] for i in range(2)], [200, 200])
        statuses = [json.loads(results[i][1]) for i in range(2)]
        self.assertEqual(
            sorted(data["added"] for data in statuses), [False, True], statuses
        )
        for data in statuses:
            self.assertIsNone(data["error"], data)
            self.assertIs(data["live"], True, data)
            account = data["account"]
            self.assertEqual(account["username"], "race_creator")
            self.assertIs(account["live"], True, account)
            self.assertFalse(account["error"], account)
            self.assertGreater(account["last_checked"], 0)
            self.assertEqual(account, state.public_account("race_creator"))

        status, listing = _request(self.port, "GET", "/api/accounts")
        self.assertEqual(status, 200)
        names = [a["username"] for a in json.loads(listing)["accounts"]]
        self.assertEqual(names.count("race_creator"), 1)

        full_checks = [
            call for call in bump_mock.call_args_list
            if call.args and call.args[0] == "checks_full"
        ]
        self.assertEqual(len(full_checks), 1, bump_mock.call_args_list)

    def test_stuck_check_yields_a_sanitised_error(self):
        release_fetch = threading.Event()

        def stuck_fetch(*args, **kwargs):
            release_fetch.wait(5)
            return self._live_info()

        self.fetcher.fetch.side_effect = stuck_fetch
        # Keep the guard bounded so a hung fetcher cannot stall the test.
        for name, value in (
            ("_QUICK_ADD_CHECK_WAIT_S", 0.2),
            ("_QUICK_ADD_CHECK_TIMEOUT_S", 0.4),
        ):
            patcher = patch.object(state_mod, name, value)
            patcher.start()
            self.patchers.append(patcher)

        try:
            status, body = self._post({"username": "stuck_creator"})
        finally:
            release_fetch.set()

        self.assertEqual(status, 200, body)
        data = json.loads(body)
        self.assertEqual(set(data), {"account", "added", "live", "error"})
        self.assertIs(data["added"], True)
        self.assertFalse(data["live"])
        self.assertEqual(data["error"], state_mod._QUICK_ADD_ERROR)
        account = data["account"]
        self.assertEqual(account["username"], "stuck_creator")
        self.assertEqual(account["error"], state_mod._QUICK_ADD_ERROR)


class QuickAddGuardTests(_QuickAddCase):
    def test_cross_origin_is_rejected_before_any_account_work(self):
        status, body = self._post(
            {"username": "guarded"}, headers={"Origin": "https://evil.example"}
        )
        self.assertEqual(status, 403, body)
        self.add_mock.assert_not_called()

    def test_wrong_loopback_port_is_rejected(self):
        status, _ = self._post(
            {"username": "guarded"},
            headers={"Origin": f"http://127.0.0.1:{self.port + 1}"},
        )
        self.assertEqual(status, 403)
        self.add_mock.assert_not_called()

    def test_same_origin_is_accepted(self):
        for origin in (f"http://127.0.0.1:{self.port}",
                       f"http://localhost:{self.port}"):
            status, body = self._post(
                {"username": "same_origin"}, headers={"Origin": origin}
            )
            self.assertEqual(status, 200, (origin, body))

    def test_non_json_content_type_is_415(self):
        status, body = _request(
            self.port, "POST", QUICK_ADD,
            body=json.dumps({"username": "wrong-type"}),
            headers={"Content-Type": "text/plain"},
        )
        self.assertEqual(status, 415)
        self.assertIn(b"Unsupported Media Type", body)
        self.add_mock.assert_not_called()


class LegacyAccountsPostTests(_QuickAddCase):
    def test_existing_accounts_post_behavior_is_unchanged(self):
        status, body = _request(
            self.port, "POST", "/api/accounts",
            body=json.dumps({"username": "legacy_creator"}),
            headers={"Content-Type": "application/json"},
        )
        self.assertEqual(status, 200, body)
        data = json.loads(body)
        self.assertEqual(set(data), {"account"})
        self.assertEqual(data["account"]["username"], "legacy_creator")

        status, body = _request(
            self.port, "POST", "/api/accounts", body="{}",
            headers={"Content-Type": "application/json"},
        )
        self.assertEqual(status, 400)
        self.assertEqual(json.loads(body), {"error": "Invalid username"})


class QuickAddUiTests(unittest.TestCase):
    def test_strip_head_has_the_multiview_add_control(self):
        head = _strip_head(_read("index.html"))
        self.assertTrue(head, "no .strip-head markup found")
        self.assertRegex(head, r'<input\b[^>]*\bid="mvAddInput"')
        self.assertRegex(head, r'<button\b[^>]*\bid="mvAddBtn"')

    def test_app_defines_quick_add_and_calls_the_endpoint(self):
        js = _read("app.js")
        self.assertTrue(
            re.search(r"\b(?:async\s+)?function\s+quickAdd\s*\(", js)
            or re.search(r"\b(?:const|let|var)\s+quickAdd\s*=", js),
            "quickAdd() must be defined in app.js",
        )
        self.assertTrue(
            re.search(r"['\"`]/api/accounts/quick-add['\"`]", js),
            "quickAdd() must call /api/accounts/quick-add",
        )
        self.assertIn("mvAddInput", js)
        self.assertIn("mvAddBtn", js)
        self.assertTrue(
            re.search(r"mvAddBtn[\s\S]{0,250}quickAdd|quickAdd[\s\S]{0,250}mvAddBtn", js),
            "the add button must be wired to quickAdd()",
        )

    def test_pending_adds_render_queued_offline_tiles_without_players(self):
        js = _read("app.js")
        self.assertTrue(
            re.search(r"\bpending[A-Z]\w*|\bqueued[A-Z]\w*|\baddsPending\b", js),
            "pending quick-adds must be tracked",
        )
        self.assertIn("queued", js.lower(), "queued tiles must be rendered")
        self.assertRegex(js, r"['\"`]offline['\"`]|tile offline|\.offline",
                         "offline tiles must be rendered")
        self.assertIn("startTilePlayer", js)
        starts = list(re.finditer(r"startTilePlayer\s*\(", js))
        self.assertTrue(starts)
        function = re.search(r"function\s+startTilePlayer\s*\(", js)
        guarded = any(
            re.search(r"\blive\b", js[max(0, m.start() - 400):m.start() + 200])
            for m in starts
        ) or (bool(function) and re.search(
            r"\blive\b", js[function.start():function.start() + 600]
        ))
        self.assertTrue(guarded, "tile players must only start for live accounts")

    def test_css_does_not_hide_the_multiview_add_control(self):
        css = _read("styles.css")
        rules = list(_css_rules(css))

        def targets_add(selector):
            return ("mvAdd" in selector or ".mv-add" in selector
                    or "quick-add" in selector and "mv" in selector)

        hidden = [
            selector for selector, body in rules
            if targets_add(selector) and re.search(r"display\s*:\s*none", body)
        ]
        if hidden:
            # Hiding it by default is fine only if multiview explicitly shows it.
            self.assertTrue(
                any(
                    targets_add(selector)
                    and re.search(r"display\s*:\s*(?!none)", body)
                    and ("body.mv" in selector or ".multiview" in selector)
                    for selector, body in rules
                ),
                f"multiview add control is hidden by: {hidden}",
            )


class AvatarCacheTests(_QuickAddCase):
    """Avatar images are cached base64 so accounts render without a remote fetch."""

    def setUp(self):
        super().setUp()
        self.downloads = MagicMock(return_value="QkFTRTY1")
        patcher = patch.object(state_mod, "_download_avatar_bytes", self.downloads)
        patcher.start()
        self.patchers.append(patcher)

    def _add(self, username, **overrides):
        self.fetcher.fetch.return_value = self._live_info(**overrides)
        _status, body = self._post({"username": username})
        return json.loads(body)["account"]

    def test_check_stores_cached_avatar(self):
        account = self._add("cached_creator")
        self.assertEqual(account["avatar"], "https://cdn.example/avatar.jpg")
        self.assertEqual(account["avatar_cached"], "QkFTRTY1")
        self.assertEqual(self.downloads.call_count, 1)
        self.assertEqual(
            self.downloads.call_args.args[0], "https://cdn.example/avatar.jpg"
        )

    def test_same_url_within_a_day_skips_download(self):
        first = self._add("repeat_creator")
        dupe = self._add("repeat_creator")
        self.assertEqual(first["avatar_cached"], "QkFTRTY1")
        self.assertEqual(dupe["avatar_cached"], "QkFTRTY1")
        self.assertEqual(self.downloads.call_count, 1)

    def test_signed_url_rotation_does_not_refetch(self):
        # TikTok re-signs avatar URLs on every response (rotating expiry /
        # signature query params, sometimes another CDN host). That is the
        # same picture, not a new one: checks must not re-pull it.
        self._add(
            "rotating_creator",
            avatar_url="https://cdn.example/avatar.jpg?x-expires=111&x-signature=AAA",
        )
        updated = self._add(
            "rotating_creator",
            avatar_url="https://p16.other.example/avatar.jpg?x-expires=999&x-signature=BBB",
        )
        self.assertEqual(self.downloads.call_count, 1)
        self.assertEqual(updated["avatar_cached"], "QkFTRTY1")

    def test_cached_avatar_adopted_from_disk_without_network(self):
        self._add("adopted_creator")
        self.assertEqual(self.downloads.call_count, 1)
        internal = state_mod.STATE.accounts["adopted_creator"]
        # Simulate a restart: in-memory avatar state is never persisted.
        for key in ("_avatar_cache", "_avatar_cache_at", "_avatar_cache_source"):
            internal.pop(key, None)
        public = state_mod.STATE.public_account("adopted_creator")
        self.assertEqual(public["avatar_cached"], "QkFTRTY1")
        self.assertEqual(self.downloads.call_count, 1)

    def test_disk_cache_is_keyed_by_username(self):
        state_mod._store_cached_avatar(
            "KeyedCreator", "https://cdn.example/a.jpg?sig=1", "QkFTRTY1"
        )
        self.assertEqual(
            state_mod._load_cached_avatar(
                "keyedcreator", "https://other.example/zz.jpg?sig=2"
            ),
            "QkFTRTY1",
        )
        entry = state_mod._load_cached_avatar_entry("KEYEDCREATOR")
        self.assertIsNotNone(entry)
        self.assertAlmostEqual(entry[1], time.time(), delta=5)
        self.assertEqual(
            state_mod._avatar_identity("https://a.example/x/y.jpg?s=1"),
            state_mod._avatar_identity("https://b.example/x/y.jpg?s=2"),
        )
        self.assertNotEqual(
            state_mod._avatar_identity("https://a.example/x/y.jpg"),
            state_mod._avatar_identity("https://a.example/x/z.jpg"),
        )

    def test_changed_avatar_url_refetches(self):
        self._add("changed_creator")
        updated = self._add(
            "changed_creator",
            avatar_url="https://cdn.example/new-avatar.jpg",
        )
        self.assertEqual(self.downloads.call_count, 2)
        self.assertEqual(updated["avatar_cached"], "QkFTRTY1")

    def test_failed_download_preserves_previous_cache(self):
        self._add("keep_creator")
        self.assertEqual(self.downloads.call_count, 1)
        self.downloads.return_value = None
        updated = self._add(
            "keep_creator",
            avatar_url="https://cdn.example/new-avatar.jpg",
        )
        self.assertEqual(self.downloads.call_count, 2)
        self.assertEqual(updated["avatar_cached"], "QkFTRTY1")
        # The failed attempt must not hammer the CDN: checks within the
        # cooldown window must not download at all.
        internal = state_mod.STATE.accounts["keep_creator"]
        self.assertGreater(internal["_avatar_cache_retry_at"], time.time())
        cool = self._add("keep_creator")
        self.assertEqual(self.downloads.call_count, 2, "cooldown must suppress retries")
        self.assertEqual(cool["avatar_cached"], "QkFTRTY1")

    def test_account_without_avatar_url_has_null_cache(self):
        account = self._add("no_avatar_creator", avatar_url=None)
        self.assertIsNone(account["avatar_cached"])
        self.assertEqual(account["avatar"], "")
        self.downloads.assert_not_called()


if __name__ == "__main__":
    unittest.main()
