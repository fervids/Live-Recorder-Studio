"""Regression checks for fix batch R5 (app.js only).

Bugs covered: cookie-profile 0 treated as unassigned, multiview pause
signature mismatch, frozen Stats storage total, settings reset missing
telemetry/liquid-glass, optimize claiming success for an async job, and
manual update-check failures being invisible.  Static/regex checks follow
the style of tests/test_player_ui.py; where the JS logic itself is the
contract (profile-0 predicate, grid slotting, storage sum) the relevant
expression is extracted from app.js and exercised under Node when present.
"""
import re
import shutil
import subprocess
import unittest
from pathlib import Path

from tests._path import ROOT  # noqa: F401

WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"
NODE = shutil.which("node")


def _read(name):
    return (WEB / name).read_text(encoding="utf-8")


def _function_source(js, name):
    start = js.index("function " + name + "(")
    nxt = js.find("\nfunction ", start + 10)
    return js[start:nxt if nxt != -1 else len(js)]


def _run_node(script):
    return subprocess.run(
        [NODE, "-e", script], capture_output=True, text=True, timeout=30,
    )


class CookieProfileZeroTests(unittest.TestCase):
    """Profile index 0 is a real profile (accounts mirror stores it as 0)."""

    def setUp(self):
        self.js = _read("app.js")

    def test_unassigned_means_null_not_falsy(self):
        body = _function_source(self.js, "cookieWarningNeeded")
        self.assertIn("!profiles.length", body)
        self.assertIn("accounts.some((a) => a.cookie_profile == null)", body)
        self.assertNotIn("accounts.some((a) => !a.cookie_profile)", body)

    @unittest.skipUnless(NODE, "node not available for logic extraction")
    def test_profile_zero_needs_no_warning_under_node(self):
        match = re.search(r"accounts\.some\(\(a\) => ([^)]+)\)", self.js)
        self.assertIsNotNone(match)
        predicate = match.group(1)
        script = (
            f"const needed = (profiles, accounts) => "
            f"!profiles.length || accounts.some((a) => {predicate});\n"
            "const cases = [\n"
            "  [[{index: 0}], [{cookie_profile: 0}], false],\n"
            "  [[{index: 0}], [{cookie_profile: 1}], false],\n"
            "  [[{index: 0}], [{cookie_profile: null}], true],\n"
            "  [[{index: 0}], [{}], true],\n"
            "  [[], [], true],\n"
            "];\n"
            "let bad = 0;\n"
            "for (const [p, a, want] of cases) {\n"
            "  const got = needed(p, a);\n"
            "  if (got !== want) { console.log('FAIL', JSON.stringify(p),"
            " JSON.stringify(a), 'got', got, 'want', want); bad++; }\n"
            "}\n"
            "if (bad) process.exit(1);\n"
            "console.log('OK');\n"
        )
        result = _run_node(script)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)


class GridPauseSignatureTests(unittest.TestCase):
    """pauseGridTile must sign the grid with renderGrid's budget slotting.

    Verified mismatch: order B,A,C,D,E, playing={a}, paused={b}, cap=4 gave
    pause signature a|c|d against render a|c|d|e, so the next SSE tick tore
    down and rebuilt every tile.  renderGrid's own budget loop is pinned by
    tests/test_grid_tile_cap.py, so computeGridSlots mirrors it exactly and
    these tests pin the equivalence.
    """

    def setUp(self):
        self.js = _read("app.js")

    def test_pause_signature_uses_budget_helper(self):
        body = _function_source(self.js, "pauseGridTile")
        self.assertIn("computeGridSlots(", body)
        self.assertIn("state.gridPlaying", body)
        self.assertIn("state.gridPaused", body)
        self.assertNotIn("i < _cap", body)

    def test_rendergrid_budget_loop_stays_the_reference(self):
        body = _function_source(self.js, "renderGrid")
        self.assertIn("playerCap - state.gridPlaying.size", body)
        self.assertIn("autoBudget > 0 && !state.gridPaused.has(key)", body)
        self.assertEqual(
            len(re.findall(r"autoBudget > 0 && !state\.gridPaused\.has\(key\)", self.js)), 1)

    @unittest.skipUnless(NODE, "node not available for logic extraction")
    def test_helper_matches_render_budget_slotting(self):
        self.assertIn("function computeGridSlots(", self.js)
        user_key = re.search(r"const userKey = .*;", self.js).group(0)
        start = self.js.index("function computeGridSlots(")
        helper = self.js[start:self.js.index("\n}\n", start) + 3]
        # Independent reimplementation of renderGrid's post-eviction budget
        # fill (live list is viewer-sorted in both callers).
        render = (
            "function renderSlots(live, cap, playing, paused) {\n"
            "  const kept = new Set();\n"
            "  for (const a of live) { const k = a.username;\n"
            "    if (playing.has(k) && kept.size < cap) kept.add(k); }\n"
            "  let autoBudget = Math.max(0, cap - kept.size);\n"
            "  const slots = new Set();\n"
            "  for (const a of live) { const k = a.username;\n"
            "    if (kept.has(k)) slots.add(k);\n"
            "    else if (autoBudget > 0 && !paused.has(k) && !playing.has(k)) {\n"
            "      slots.add(k); autoBudget -= 1; } }\n"
            "  return slots;\n"
            "}\n"
        )
        script = (
            user_key + "\n" + helper + "\n" + render +
            "const cases = [\n"
            # the verified mismatch example
            "  [['b','a','c','d','e'], 4, ['a'], ['b'], ['a','c','d','e']],\n"
            # paused inside the cap frees a slot for the next feed
            "  [['a','b','c'], 2, [], ['a'], ['b','c']],\n"
            # paused outside the cap changes nothing
            "  [['a','b','c','d'], 2, [], ['d'], ['a','b']],\n"
            # an explicit play beyond the cap displaces autoplay entirely
            "  [['a','b','c'], 1, ['c'], [], ['c']],\n"
            # explicit plays over the cap are trimmed weakest-first (order)
            "  [['a','b','c'], 2, ['a','b','c'], [], ['a','b']],\n"
            "  [[], 4, [], [], []],\n"
            "  [['a','b'], 4, [], ['a','b'], []],\n"
            # explicit play plus a paused leader: budget refills from below
            "  [['a','b','c','d'], 3, ['d'], ['a'], ['b','c','d']],\n"
            "];\n"
            "let bad = 0;\n"
            "for (const [live, cap, playing, paused, want] of cases) {\n"
            "  const accs = live.map((u) => ({username: u}));\n"
            "  const sets = [computeGridSlots(accs, cap, new Set(playing),"
            " new Set(paused)),\n"
            "    renderSlots(accs, cap, new Set(playing), new Set(paused))];\n"
            "  for (const got of sets) {\n"
            "    const flat = [...got].sort().join('|');\n"
            "    if (flat !== [...want].sort().join('|')) {\n"
            "      console.log('FAIL', JSON.stringify(live), cap, flat, 'want', want);\n"
            "      bad++;\n"
            "    }\n"
            "  }\n"
            "}\n"
            "if (bad) process.exit(1);\n"
            "console.log('OK');\n"
        )
        result = _run_node(script)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)


class StorageBytesTests(unittest.TestCase):
    """Stats storage must track adds/deletes within the session."""

    def setUp(self):
        self.js = _read("app.js")

    def test_load_recordings_refreshes_storage_total(self):
        body = _function_source(self.js, "loadRecordings")
        self.assertIn("state.storageBytes =", body)
        self.assertIn("state.recordings.reduce", body)

    def test_storage_sum_ignores_non_numeric_sizes(self):
        body = _function_source(self.js, "loadRecordings")
        match = re.search(r"state\.storageBytes = [^;]+;", body)
        self.assertIsNotNone(match)
        script = (
            "const state = {recordings: [{size: 100}, {size: 'x'}, {},"
            " {size: 50}, {size: null}]};\n"
            + match.group(0) + "\n"
            "console.log(state.storageBytes);\n"
        )
        if not NODE:
            self.skipTest("node not available for logic extraction")
        result = _run_node(script)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(result.stdout.strip(), "150")


class ResetSettingsTests(unittest.TestCase):
    """Reset-to-defaults must include telemetry and the window material."""

    def setUp(self):
        self.js = _read("app.js")
        self.reset_body = self.js[
            self.js.index('$("#resetSettings").addEventListener'):
            self.js.index('$("#checkUpdateBtn")')
        ]

    def test_reset_sets_telemetry_and_liquid_glass(self):
        self.assertIn('$("#setTelemetry").checked = true;', self.reset_body)
        self.assertIn('$("#setWindowMaterial").value = "flat";', self.reset_body)

    def test_reset_clears_telemetry_endpoint_via_state(self):
        # There is no endpoint DOM field; saveSettings carries the endpoint
        # from state.settings, so the reset must clear it there.
        save_body = _function_source(self.js, "saveSettings")
        self.assertIn("state.settings && state.settings.telemetry_endpoint", save_body)
        self.assertIn('state.settings.telemetry_endpoint = "";', self.reset_body)

    def test_reset_values_match_server_defaults(self):
        from gui.webapp.state import DEFAULT_SETTINGS

        self.assertIs(DEFAULT_SETTINGS["telemetry_enabled"], True)
        self.assertIs(DEFAULT_SETTINGS["liquid_glass"], False)
        self.assertEqual(DEFAULT_SETTINGS["window_material"], "flat")
        self.assertEqual(DEFAULT_SETTINGS["telemetry_endpoint"], "")


class OptimizeJobTests(unittest.TestCase):
    """Optimize is an async heavy job (202); success only after it finishes."""

    def setUp(self):
        self.js = _read("app.js")
        start = self.js.index('const optimize = row.querySelector("[data-optimize]");')
        self.optimize_body = self.js[
            start:self.js.index('row.querySelector("[data-edit]")', start)
        ]

    def test_optimize_toasts_started_then_polls_then_success(self):
        self.assertIn('toast("Optimize started', self.optimize_body)
        self.assertIn("pollOptimizeJob(", self.optimize_body)
        self.assertLess(
            self.optimize_body.index("pollOptimizeJob("),
            self.optimize_body.index('toast("Optimized'),
        )
        self.assertIn('toast("Optimized — seeking should work now", "success")',
                      self.optimize_body)

    def test_poll_helper_checks_heavy_job_ok_flag(self):
        self.assertIn("function pollOptimizeJob(", self.js)
        body = _function_source(self.js, "pollOptimizeJob")
        self.assertIn("/api/heavy-job?id=", body)
        self.assertIn('job.status === "done"', body)
        self.assertIn("job.ok === false", body)
        self.assertIn("deadline", body)

    def test_optimize_all_uses_the_same_poll(self):
        body = self.js[self.js.index('$("#recOptimizeAll")'):]
        body = body[:body.index('$("#exportRecs")')]
        self.assertIn("pollOptimizeJob(", body)


class UpdateCheckVisibilityTests(unittest.TestCase):
    """A manual update check must surface failure, not hide it silently."""

    def setUp(self):
        self.js = _read("app.js")

    def test_manual_check_marks_request_and_toasts_checking(self):
        body = _function_source(self.js, "checkForUpdates")
        self.assertIn("updateCheckRequested = true", body)
        self.assertIn("Checking for updates", body)

    def test_error_state_toasts_only_for_manual_check(self):
        body = _function_source(self.js, "applyUpdateStatus")
        self.assertIn('update.state === "error"', body)
        self.assertIn("updateCheckRequested", body)
        self.assertIn('toast(', body)
        # Terminal non-error states clear the flag so a later background
        # failure is not misattributed to the manual click.
        self.assertIn("up_to_date", body)


if __name__ == "__main__":
    unittest.main()
