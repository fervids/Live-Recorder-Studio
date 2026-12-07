"""Regression checks for the recording player UI assets.

The play/pause icons used to show both at once because the generic SVG rule
out-ranked the toggle rules. The player now also ships a zoom toolbar.
"""
import re
import unittest
from pathlib import Path

from tests._path import ROOT  # noqa: F401

WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"


def _read(name):
    return (WEB / name).read_text(encoding="utf-8")


class PlayerUiTests(unittest.TestCase):
    def test_play_pause_toggle_out_ranks_generic_svg_rule(self):
        css = _read("styles.css")
        generic = css.index(".player-buttons .mini-btn svg")
        toggles = [
            css.index(".player-buttons .play-btn .ico-pause"),
            css.index('.player-buttons .play-btn[data-playing="true"] .ico-play'),
            css.index('.player-buttons .play-btn[data-playing="true"] .ico-pause'),
        ]
        self.assertLess(generic, min(toggles))
        self.assertIn(".ico-pause { display: none; }", css)
        self.assertIn(".ico-pause { display: block; }", css)

    def test_zoom_controls_are_present_and_wired(self):
        html = _read("index.html")
        js = _read("app.js")
        for element_id in (
            "playerStage", "zoomBadge", "zoomOut", "zoomReset", "zoomIn", "zoomFill",
        ):
            self.assertIn(f'id="{element_id}"', html)
        for hook in (
            "function applyZoom(", "function setZoom(", "function zoomToFill(",
            "initPlayerZoom()", 'addEventListener("wheel"',
            'addEventListener("pointermove"', 'e.key === "+"',
        ):
            self.assertIn(hook, js)


class MultiviewPaneTests(unittest.TestCase):
    """Multiview pause must stick; the accounts list must not flash on stat ticks."""

    def setUp(self):
        self.js = _read("app.js")

    def test_user_paused_tile_stays_paused_inside_the_autoplay_cap(self):
        # pauseGridTile records the pause, membership excludes paused tiles
        # from autoplay slotting, and play clears it again.
        self.assertIn("gridPaused: new Set()", self.js)
        self.assertIn("state.gridPaused.add(userKey(acc.username));", self.js)
        self.assertIn("state.gridPaused.delete(userKey(acc.username));  // an explicit pause is over", self.js)
        self.assertIn("function isGridPaused(", self.js)
        membership = [
            m for m in re.finditer(r"autoBudget > 0 && !state\.gridPaused\.has\(key\)", self.js)
        ]
        self.assertEqual(len(membership), 1)
        # an evicted tile lands in the same explicitly-paused state
        self.assertIn("state.gridPaused.add(userKey(asc[0].username));", self.js)

    def test_offline_tiles_free_paused_slots(self):
        self.assertIn("for (const name of [...state.gridPaused])", self.js)

    def test_account_rows_update_in_place_instead_of_flashing(self):
        self.assertIn("function accountRowDeltaKey(acc) {", self.js)
        self.assertIn("function buildAccountRow(acc, idx) {", self.js)
        self.assertIn("function renderAccountsChanged(prev, next) {", self.js)
        # SSE: "accounts" streams replace the whole list view, "account" one row.
        self.assertIn("renderAccountsChanged(prevList, state.accounts);", self.js)
        self.assertIn("if (state.page === \"accounts\") replaceAccountRow(acc);", self.js)

    def test_sessions_refresh_counters_in_place(self):
        self.assertIn("el.dataset.skey = status;", self.js)
        self.assertIn("row.dataset.skey !== status", self.js)
        self.assertIn("meta[0].textContent = fmtDur(job.elapsed ?? acc.elapsed ?? 0);", self.js)
        self.assertIn("meta[1].textContent = fmtBytes(job.bytes_written ?? acc.bytes ?? 0);", self.js)


if __name__ == "__main__":
    unittest.main()
