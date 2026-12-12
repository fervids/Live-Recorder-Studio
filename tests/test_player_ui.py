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


class RecordingPlaybackSmoothnessTests(unittest.TestCase):
    """The hidden filmstrip decoder must never compete with playback.

    A second <video> preloading the same multi-GB recording and seeking across
    it while the visible player runs was the main source of playback stutter on
    medium/large files.  The strip is now built lazily while paused, cached per
    file version, and its decoder is released afterwards.
    """

    def setUp(self):
        self.html = _read("index.html")
        self.js = _read("app.js")

    def test_filmstrip_video_is_not_preloaded(self):
        self.assertIn('id="scrubVideo" muted playsinline preload="none"', self.html)
        open_body = self.js[
            self.js.index("async function openRecordingPlayer"):
            self.js.index("function closeRecordingPlayer")
        ]
        # Opening the player must not start a second download of the file.
        self.assertNotIn("scrubVideo.src", open_body)

    def test_filmstrip_build_is_deferred_until_paused(self):
        self.assertIn("function scheduleFilmstrip()", self.js)
        self.assertIn("function abortFilmstrip()", self.js)
        self.assertIn(
            'if (!$("#recordingPlayer").paused || state.scrubbing) return;',
            self.js,
        )
        play_handler = self.js[self.js.index('$("#recordingPlayer").addEventListener("play"'):]
        self.assertLess(play_handler.index("abortFilmstrip();"), play_handler.index("updatePlayToggle();"))

    def test_hidden_decoder_is_released_after_the_strip_is_built(self):
        self.assertIn("function unloadScrubVideo()", self.js)
        self.assertIn('v.removeAttribute("src");', self.js)
        self.assertIn("if (epoch === state.filmstripEpoch) unloadScrubVideo();", self.js)

    def test_filmstrip_is_cached_per_file_version(self):
        self.assertIn("filmstripCache: new Map()", self.js)
        self.assertIn("function filmstripKey(rec)", self.js)
        self.assertIn("function rememberFilmstrip(rec, dataUrl)", self.js)
        self.assertIn("applyCachedFilmstrip(rec);", self.js)

    def test_rapid_seeks_are_coalesced(self):
        self.assertIn("pendingSeek: null", self.js)
        self.assertIn("seekInFlight: null", self.js)
        self.assertIn("function pumpPlayerSeek()", self.js)
        self.assertIn("function finishPlayerSeek()", self.js)
        seek_body = self.js[
            self.js.index("function seekTo(t, precise = false)"):
            self.js.index("function pumpPlayerSeek()")
        ]
        # seekTo only queues a target; one seek may be in flight at a time.
        self.assertNotIn("currentTime", seek_body)
        self.assertIn("pumpPlayerSeek();", seek_body)

    def test_held_arrow_keys_accumulate_from_the_pending_frame(self):
        self.assertIn("function playerStepBase()", self.js)
        step_body = self.js[
            self.js.index("function stepFrames(delta)"):
            self.js.index("function stepSeconds(delta)")
        ]
        self.assertIn("playerStepBase()", step_body)
        self.assertNotIn("v.currentTime", step_body)
        self.assertIn('addEventListener("seeked", finishPlayerSeek);', self.js)

    def test_filmstrip_waits_for_step_activity_to_settle(self):
        self.assertIn("function playerSeekIdle()", self.js)
        self.assertIn("playerSeekIdle()", self.js[self.js.index("function scheduleFilmstrip()"):])
        self.assertIn("lastSeekAt = performance.now();", self.js)

    def test_stepping_and_dragging_abort_filmstrip_work(self):
        step_body = self.js[
            self.js.index("function stepFrames(delta)"):
            self.js.index("function stepSeconds(delta)")
        ]
        self.assertIn("abortFilmstrip();", step_body)
        self.assertIn("scheduleFilmstrip();", step_body)
        seconds_body = self.js[
            self.js.index("function stepSeconds(delta)"):
            self.js.index("function updatePlayToggle()")
        ]
        self.assertIn("abortFilmstrip();", seconds_body)
        self.assertIn("scheduleFilmstrip();", seconds_body)
        pointer_body = self.js[
            self.js.index('scrubTrack.addEventListener("pointerdown"'):
            self.js.index('scrubTrack.addEventListener("pointermove"')
        ]
        self.assertIn("abortFilmstrip();", pointer_body)


class RecordingScrubProxyTests(unittest.TestCase):
    """Frame-by-frame scrubbing uses a cached all-intra preview.

    Exact seeks on the full-quality multi-GB file take hundreds of ms each, so
    held arrows and drags stutter.  The proxy is shown only while paused and is
    replaced by the real frame once interaction settles.
    """

    def setUp(self):
        self.html = _read("index.html")
        self.js = _read("app.js")
        self.css = _read("styles.css")

    def test_proxy_preview_element_is_hidden_and_not_preloaded(self):
        self.assertIn('id="scrubPreview" muted playsinline preload="none"', self.html)
        self.assertIn("video#scrubPreview", self.css)
        self.assertIn(".player-stage.scrub-preview video#scrubPreview", self.css)
        self.assertIn(".player-stage.scrub-preview video#recordingPlayer", self.css)

    def test_proxy_is_generated_lazily_in_the_background(self):
        open_body = self.js[
            self.js.index("async function openRecordingPlayer"):
            self.js.index("function closeRecordingPlayer")
        ]
        self.assertIn("prepareScrubProxy(rec, token, 700);", open_body)
        self.assertIn("function prepareScrubProxy(", self.js)
        self.assertIn("function pollScrubProxy(", self.js)
        self.assertIn("/api/recordings/scrub-proxy", self.js)
        self.assertIn("state.proxy.ready = true;", self.js)
        # Closing the player must invalidate in-flight generation/polling.
        self.assertIn("resetScrubProxy();", self.js)

    def test_dragging_uses_the_proxy_and_falls_back_to_exact_seeks(self):
        pointer_body = self.js[
            self.js.index('scrubTrack.addEventListener("pointerdown"'):
            self.js.index('scrubTrack.addEventListener("pointermove"')
        ]
        move_body = self.js[
            self.js.index('scrubTrack.addEventListener("pointermove"'):
            self.js.index("const endScrub =")
        ]
        self.assertIn("state.scrubPreviewMode = seekProxyTo(target);", pointer_body)
        self.assertIn("seekTo(target, true)", pointer_body)
        self.assertIn("seekProxyTo(target)", move_body)
        self.assertIn("seekTo(target, true)", move_body)
        # The fallback must never use fastSeek: it lands on keyframes.
        self.assertNotIn("fastSeek", move_body)

    def test_single_frame_steps_use_the_proxy(self):
        step_body = self.js[
            self.js.index("function stepFrames(delta)"):
            self.js.index("function stepSeconds(delta)")
        ]
        self.assertIn("seekProxyTo(target)", step_body)
        self.assertIn("scheduleProxySettle();", step_body)
        self.assertIn("seekTo(target, true)", step_body)

    def test_proxy_settles_back_to_full_quality_only_while_paused(self):
        settle_body = self.js[
            self.js.index("function settleProxyPreview()"):
            self.js.index("function finishProxySettle()")
        ]
        self.assertIn('!$("#recordingPlayer").paused || state.scrubbing', settle_body)
        self.assertIn("seekTo(target, true);", settle_body)
        finish_body = self.js[
            self.js.index("function finishPlayerSeek()"):
            self.js.index("function playerStepBase()")
        ]
        self.assertIn("if (state.proxy.settling) finishProxySettle();", finish_body)

    def test_playback_resumes_from_the_preview_frame_without_the_overlay(self):
        toggle_body = self.js[
            self.js.index("function togglePlay()"):
            self.js.index("function updateScrubber()")
        ]
        self.assertIn("v.currentTime = state.proxy.time", toggle_body)
        self.assertIn("clearScrubPreview();", toggle_body)
        play_handler = self.js[
            self.js.index('$("#recordingPlayer").addEventListener("play"'):
            self.js.index('$("#recordingPlayer").addEventListener("pause"')
        ]
        self.assertIn("clearScrubPreview();", play_handler)

    def test_filmstrip_prefers_the_proxy_when_available(self):
        build_body = self.js[
            self.js.index("async function buildFilmstrip("):
            self.js.index("async function openRecordingPlayer")
        ]
        self.assertIn("state.proxy.ready && state.proxy.key === filmstripKey(rec)", build_body)
        self.assertIn("scrubProxyUrl(rec)", build_body)

    def test_zoom_transform_is_shared_with_the_preview(self):
        zoom_body = self.js[
            self.js.index("function applyZoom()"):
            self.js.index("function showZoomBadge()")
        ]
        self.assertIn("preview.style.transform = transform;", zoom_body)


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
            m for m in re.finditer(
                r"isGridPlaying\(a\.username\) \|\| \(i < gridPlayerLimit\(\) && !isGridPaused\(a\.username\)\)",
                self.js,
            )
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
