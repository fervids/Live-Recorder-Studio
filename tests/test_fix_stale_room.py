"""Regression: a stale cached room_id must not hide a new live session.

Room ids are per-live-session. If the cached room answers affirmative
offline (previous live ended) the fetcher must re-resolve the room by
username once and use the fresh room when it differs.
"""
import unittest

from tests._path import *  # noqa: F401,F403
from gui.live_info import LiveInfoFetcher

OLD_ROOM = "7718807701517503284"
NEW_ROOM = "7718811537510501128"


class _FakeApi:
    def __init__(self, fresh_room=NEW_ROOM, fresh_raises=False):
        self.calls = []
        self._fresh_room = fresh_room
        self._fresh_raises = fresh_raises

    def resolve_stream(self, room_id, user=None):
        self.calls.append(("resolve_stream", room_id))
        if room_id == NEW_ROOM:
            return True, {"data": {"status": "2", "user_count": 254}}, [
                {"url": "https://cdn.example/new.flv", "format": "flv"}
            ]
        return False, {"data": {"status": "4"}}, []

    def get_room_id_from_user(self, user):
        self.calls.append(("get_room_id_from_user", user))
        if self._fresh_raises:
            raise RuntimeError("Error extracting RoomID")
        return self._fresh_room

    def get_user_from_room_id(self, room_id):
        return "itx.saneeeee_"

    def close(self):
        pass


class _Fetcher(LiveInfoFetcher):
    def __init__(self, api):
        super().__init__(cookies={"sessionid": "SENTINEL"})
        self._fake = api

    def _api(self):
        return self._fake


class StaleRoomTests(unittest.TestCase):
    def test_dead_cached_room_reresolves_by_username(self):
        api = _FakeApi()
        info = _Fetcher(api).fetch(username="itx.saneeeee_", room_id=OLD_ROOM)
        self.assertTrue(info.is_live)
        self.assertEqual(info.room_id, NEW_ROOM)
        self.assertEqual(info.raw_status, "2")

    def test_same_room_returned_means_no_second_resolve(self):
        api = _FakeApi(fresh_room=OLD_ROOM)
        info = _Fetcher(api).fetch(username="itx.saneeeee_", room_id=OLD_ROOM)
        self.assertFalse(info.is_live)
        resolves = [c for c in api.calls if c[0] == "resolve_stream"]
        self.assertEqual(len(resolves), 1)

    def test_reresolve_failure_keeps_affirmative_offline(self):
        api = _FakeApi(fresh_raises=True)
        info = _Fetcher(api).fetch(username="itx.saneeeee_", room_id=OLD_ROOM)
        self.assertFalse(info.is_live)
        self.assertFalse(info.is_unknown)


if __name__ == "__main__":
    unittest.main()
