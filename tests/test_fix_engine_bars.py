"""Regression: sidebar engine bars must keep updating off the Studio page.

The sidebar is visible on every page, but renderEngine() was only reached
through renderStudioLive(), which early-returns when the Studio page is
not active. SSE ticks on other pages updated state without ever moving
the bars.
"""
import shutil
import subprocess
import textwrap
import unittest
from pathlib import Path

from tests._path import *  # noqa: F401,F403

APP_JS = Path(__file__).resolve().parent.parent / "src" / "gui" / "webapp" / "web" / "app.js"
NODE = shutil.which("node")


@unittest.skipUnless(NODE, "node not available for logic extraction")
class EngineBarsOffStudioTests(unittest.TestCase):
    def _heights_change_off_studio(self):
        src = APP_JS.read_text(encoding="utf-8")
        start = src.index("const engineHistory")
        end = src.index("function handleEvent")
        code = src[start:end]
        script = textwrap.dedent("""
            const bars = Array.from({length: 8}, () => ({style: {}}));
            const els = {
              "#engineLabel": {textContent: ""},
              "#engineMeta": {textContent: ""},
              "#engineDot": {className: ""},
            };
            const engineCard = {classList: {toggle() {}}};
            globalThis.$ = (s) => (s === ".engine-card" ? engineCard : els[s]);
            globalThis.$$ = () => bars;
            globalThis.state = {page: "accounts",
              accounts: [{live: true, viewers: 120, recording: false}]};
            globalThis.isRecording = (a) => !!a.recording;
            globalThis.renderStrip = () => {};
            globalThis.renderWatchlist = () => {};
            globalThis.renderSessions = () => {};
            globalThis.renderHero = () => {};
            globalThis.bars = bars;
        """) + code + textwrap.dedent("""
            const heights = () => bars.map((b) => b.style.height).join(",");
            state.page = "accounts";
            renderStudioLive(); const c = heights();
            renderStudioLive(); const d = heights();
            state.page = "studio";
            renderStudioLive(); const a = heights();
            renderStudioLive(); const b = heights();
            console.log(JSON.stringify({off_changed: c !== d, studio_changed: a !== b,
              label: $("#engineLabel").textContent}));
        """)
        out = subprocess.run(
            [NODE, "-e", script], capture_output=True, text=True, timeout=30,
            check=True,
        )
        import json
        return json.loads(out.stdout.strip().splitlines()[-1])

    def test_engine_bars_update_off_studio_page(self):
        result = self._heights_change_off_studio()
        self.assertTrue(result["studio_changed"],
                        "control: bars must move on the studio page")
        self.assertTrue(result["off_changed"],
                        "bars froze on a non-studio page")
        self.assertEqual(result["label"], "Watching live")


if __name__ == "__main__":
    unittest.main()
