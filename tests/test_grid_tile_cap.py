"""Multiview autoplay cap: consecutive live tiles must never exceed it.

6 simultaneous decoded tiles reliably crashed some machines' renderer (and
with it the whole window, since the app stops the API when the UI closes).
The cap keeps extra live feeds as click-to-play placeholders instead.
"""
import os
import tempfile
import unittest
from pathlib import Path

from tests._path import ROOT  # noqa: F401 — pins src/ ahead of the gui.py launcher

APP_JS = (Path(ROOT) / "src" / "gui" / "webapp" / "web" / "app.js").read_text(encoding="utf-8")
INDEX_HTML = (Path(ROOT) / "src" / "gui" / "webapp" / "web" / "index.html").read_text(encoding="utf-8")
SERVER_PY = (Path(ROOT) / "src" / "gui" / "webapp" / "server.py").read_text(encoding="utf-8")


def function_source(name, src=APP_JS):
    start = src.index("function " + name + "(")
    nxt = src.find("\nfunction ", start + 10)
    return src[start:nxt if nxt != -1 else len(src)]


class UiTileCapTests(unittest.TestCase):
    def test_cap_defaults_to_four_within_safe_bounds(self):
        body = function_source("gridPlayerLimit")
        self.assertIn("grid_max_tiles", body)
        self.assertIn("Math.max(1, Math.min(9", body)

    def test_grid_membership_honours_the_cap_and_clicked_tiles(self):
        body = function_source("renderGrid")
        # Autoplay fills only up to the cap, explicit players are preserved,
        # paused tiles are not promoted, and active players are trimmed first.
        self.assertIn("playerCap - state.gridPlaying.size", body)
        self.assertIn("state.gridPlaying.has(key)", body)
        self.assertIn("autoBudget", body)
        self.assertIn("state.gridPaused.has(key)", body)
        self.assertIn("slice(0, playerCap)", body)

    def test_user_paused_tiles_stay_paused_until_clicked(self):
        body = function_source("renderGrid")
        # A tile the user paused is dropped from both slotting sets once the
        # account leaves the live list (offline/removed), so a future stream
        # does not resurrect the pause.
        self.assertIn("[...state.gridPaused]", body)

    def test_paused_state_is_initialized(self):
        self.assertIn("gridPaused: new Set()", APP_JS)

    def test_play_clears_paused_state(self):
        body = function_source("playGridTile")
        self.assertIn("state.gridPaused.delete(userKey(acc.username))", body)

    def test_pause_records_paused_state(self):
        self.assertIn("state.gridPaused.add(userKey(acc.username));", APP_JS)

    def test_is_grid_paused_helper_exists(self):
        self.assertIn("function isGridPaused(name)", APP_JS)

    def test_clicked_tile_caps_autoplayed_players(self):
        body = function_source("evictPausedPlayer")
        # Over the cap: drop weakest *other* player(s), never the tile clicked.
        self.assertIn("state.gridPlaying.size > gridPlayerLimit()", body)
        self.assertIn("while", body)
        self.assertIn("!== skip", body)
        # The evicted tile is marked paused so it cannot immediately re-autoplay.
        self.assertIn("state.gridPaused.add(userKey(asc[0].username))", body)

    def test_settings_save_and_fill_round_trip_the_value(self):
        self.assertIn('setGridMax").value = s.grid_max_tiles', function_source("fillSettings"))
        self.assertIn("grid_max_tiles: Math.max(1, Math.min(9,", function_source("saveSettings"))

    def test_settings_page_exposes_the_control(self):
        self.assertIn('id="setGridMax"', INDEX_HTML)
        self.assertIn("Max autoplay tiles", INDEX_HTML)


class BackendTileCapTests(unittest.TestCase):
    def test_default_setting_is_present_and_bounded(self):
        from gui.webapp.state import DEFAULT_SETTINGS
        value = DEFAULT_SETTINGS.get("grid_max_tiles")
        self.assertIsInstance(value, int)
        self.assertGreaterEqual(value, 1)
        self.assertLessEqual(value, 9)

    def test_server_validates_grid_max_tiles(self):
        self.assertIn('("grid_max_tiles", 4, 1, 9, True)', SERVER_PY)

    def test_out_of_range_setting_clamps_in_ui_helpers(self):
        # The UI coerces before the server validates; the two layers agree on
        # [1, 9], so an old buggy cache cannot persist an unclamped value.
        self.assertIn(
            'grid_max_tiles: Math.max(1, Math.min(9, Number($("#setGridMax").value) || 4))',
            function_source("saveSettings"),
        )


if __name__ == "__main__":
    unittest.main()
