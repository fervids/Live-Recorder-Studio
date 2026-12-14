"""Window-material (flat / Liquid Glass / Mica) wiring checks.

Mica ships the same way Liquid Glass did: an opt-in stylesheet attached
by app.js only while the material is selected, over the flat theme from
7.9.3. These checks pin the setting plumbing (state defaults + legacy
liquid_glass migration, server validation/static allowlist) and the UI
contract (one select, one stylesheet slot, reset-to-defaults), plus the
material invariants of mica.css itself: scoped under
body[data-mica="on"], differing light colours, and none of Liquid
Glass's specular/pointer machinery.
"""
import http.client
import json
import tempfile
import unittest
from pathlib import Path

from tests._path import ROOT  # noqa: F401
from gui.webapp import server as server_mod

WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"


def _read(name):
    return (WEB / name).read_text(encoding="utf-8")


def _function_source(js, name):
    start = js.index("function " + name + "(")
    nxt = js.find("\nfunction ", start + 10)
    return js[start:nxt if nxt != -1 else len(js)]


class WindowMaterialSettingsTests(unittest.TestCase):
    """The setting is one enum, with liquid_glass as a synced mirror."""

    def test_defaults_are_flat_with_glass_mirror_off(self):
        from gui.webapp.state import DEFAULT_SETTINGS

        self.assertEqual(DEFAULT_SETTINGS["window_material"], "flat")
        self.assertIs(DEFAULT_SETTINGS["liquid_glass"], False)

    def test_normalise_keeps_valid_material_and_syncs_mirror(self):
        from gui.webapp.state import normalise_window_material

        mica = normalise_window_material({"window_material": "mica", "liquid_glass": True})
        self.assertEqual(mica["window_material"], "mica")
        self.assertIs(mica["liquid_glass"], False)

        glass = normalise_window_material({"window_material": "liquid_glass"})
        self.assertEqual(glass["window_material"], "liquid_glass")
        self.assertIs(glass["liquid_glass"], True)

    def test_normalise_derives_from_legacy_flag(self):
        from gui.webapp.state import normalise_window_material

        # Pre-material settings/backup: no window_material key at all.
        legacy = normalise_window_material({"liquid_glass": True})
        self.assertEqual(legacy["window_material"], "liquid_glass")

        legacy_off = normalise_window_material({"liquid_glass": False})
        self.assertEqual(legacy_off["window_material"], "flat")

    def test_normalise_sanitises_bogus_values(self):
        from gui.webapp.state import normalise_window_material

        bogus = normalise_window_material(
            {"window_material": "rainbow", "liquid_glass": True}
        )
        self.assertEqual(bogus["window_material"], "liquid_glass")
        self.assertIs(bogus["liquid_glass"], True)

        bogus_off = normalise_window_material({"window_material": 42})
        self.assertEqual(bogus_off["window_material"], "flat")
        self.assertIs(bogus_off["liquid_glass"], False)

    def test_load_path_derives_material_from_legacy_settings(self):
        # A stored payload without window_material must not be shadowed
        # by the seeded "flat" default in self.settings.
        state_py = _read("../state.py")
        self.assertIn('self.settings.pop("window_material", None)', state_py)
        self.assertIn("normalise_window_material(self.settings)", state_py)


class WindowMaterialServerTests(unittest.TestCase):
    def test_mica_css_is_served(self):
        server_py = _read("../server.py")
        self.assertIn('"/mica.css"', server_py)

    def test_window_material_is_a_validated_string_setting(self):
        server_py = _read("../server.py")
        self.assertIn('"window_material"', server_py)
        self.assertIn("normalise_window_material(merged)", server_py)

    def test_mica_css_file_exists_and_is_scoped(self):
        css = _read("mica.css")
        self.assertIn('body[data-mica="on"]', css)
        # Both themes get their own material colours.
        self.assertIn('body[data-mica="on"][data-theme="light"]', css)
        # The grain tile and the transparent chrome are the material.
        self.assertIn("feTurbulence", css)
        self.assertIn(".sidebar", css)
        self.assertIn(".topbar", css)
        # No Liquid Glass machinery: no pointer highlight, no drift.
        self.assertNotIn("--mx", css)
        self.assertNotIn("@keyframes", css)
        self.assertNotIn("saturate(1.4)", css)

    def test_glass_and_mica_are_mutually_exclusive_in_css(self):
        # glass.css is only attached for liquid_glass and mica.css only
        # for mica (see app.js); neither file may style the other's flag.
        self.assertNotIn("data-mica", _read("glass.css"))
        self.assertNotIn("data-glass", _read("mica.css"))


class WindowMaterialUiTests(unittest.TestCase):
    def setUp(self):
        self.js = _read("app.js")
        self.html = _read("index.html")

    def test_settings_offer_one_material_select(self):
        self.assertIn('id="setWindowMaterial"', self.html)
        for value in ("flat", "liquid_glass", "mica"):
            self.assertIn(f'value="{value}"', self.html)
        self.assertNotIn('id="setLiquidGlass"', self.html)

    def test_apply_window_material_attaches_one_stylesheet(self):
        body = _function_source(self.js, "applyWindowMaterial")
        self.assertIn('dataset.glass = material === "liquid_glass"', body)
        self.assertIn('dataset.mica = material === "mica"', body)
        self.assertIn('"/glass.css"', self.js)
        self.assertIn('"/mica.css"', self.js)
        self.assertIn('getElementById("windowMaterialCss")', body)

    def test_fill_settings_reads_material_with_legacy_fallback(self):
        body = _function_source(self.js, "materialFromSettings")
        self.assertIn("s.window_material", body)
        self.assertIn("s.liquid_glass", body)
        fill = _function_source(self.js, "fillSettings")
        self.assertIn("materialFromSettings(s)", fill)
        self.assertIn('$("#setWindowMaterial").value = windowMaterial;', fill)
        self.assertIn("applyWindowMaterial(windowMaterial)", fill)

    def test_save_payload_sends_material_and_mirror(self):
        save = _function_source(self.js, "saveSettings")
        self.assertIn('window_material: $("#setWindowMaterial").value', save)
        self.assertIn(
            'liquid_glass: $("#setWindowMaterial").value === "liquid_glass"', save
        )

    def test_only_one_material_stylesheet_link_id_exists(self):
        # Switching materials repoints a single <link>; the old per-material
        # link ids must be gone so the two sheets can never stack.
        self.assertNotIn("liquidGlassCss", self.js)
        self.assertEqual(self.js.count('id = "windowMaterialCss"'), 1)


class WindowMaterialCssSanityTests(unittest.TestCase):
    def test_braces_are_balanced(self):
        css = _read("mica.css")
        self.assertEqual(css.count("{"), css.count("}"))
        self.assertGreater(css.count("{"), 20)

    def test_no_important_overrides_needed(self):
        # The material wins by scope + load order, not by !important.
        self.assertNotIn("!important", _read("mica.css"))

    def test_video_tiles_keep_opaque_stage(self):
        css = _read("mica.css")
        # Video tiles are excluded from the layered fill (only
        # :not(.video) tiles are restyled), keeping streams opaque.
        self.assertIn(".tile:not(.video)", css)
        self.assertNotIn(".tile.video {", css)


def _request(port, method, target, body=None, headers=None, timeout=5):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    conn.request(method, target, body=body, headers=headers or {})
    res = conn.getresponse()
    payload = res.read()
    conn.close()
    return res.status, payload


class WindowMaterialServerLiveTests(unittest.TestCase):
    """End-to-end over HTTP: PUT a material, read it back, fetch the CSS."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self._saved = {
            key: server_mod.STATE.settings.get(key)
            for key in ("window_material", "liquid_glass", "output_dir")
        }
        server_mod.STATE.settings["output_dir"] = self.tmp.name
        server_mod.STATE.settings["window_material"] = "flat"
        server_mod.STATE.settings["liquid_glass"] = False
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)

    def tearDown(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        server_mod.STATE.settings.update(self._saved)
        try:
            server_mod.STATE.save()
        except Exception:
            pass
        self.tmp.cleanup()

    def _put_settings(self, payload):
        status, body = _request(
            self.port, "PUT", "/api/settings",
            body=json.dumps(payload),
            headers={"Content-Type": "application/json"},
        )
        return status, json.loads(body) if body else {}

    def test_put_mica_material_and_fetch_css(self):
        status, data = self._put_settings(
            {"window_material": "mica", "liquid_glass": False}
        )
        self.assertEqual(status, 200, data)
        self.assertEqual(data["settings"]["window_material"], "mica")
        self.assertIs(data["settings"]["liquid_glass"], False)

        status, body = _request(self.port, "GET", "/mica.css")
        self.assertEqual(status, 200)
        self.assertIn(b'data-mica="on"', body)

    def test_put_legacy_liquid_glass_flag_derives_material(self):
        status, data = self._put_settings({"liquid_glass": True})
        self.assertEqual(status, 200, data)
        self.assertEqual(data["settings"]["window_material"], "liquid_glass")
        self.assertIs(data["settings"]["liquid_glass"], True)

    def test_put_bogus_material_clamps_to_flat(self):
        status, data = self._put_settings({"window_material": "rainbow"})
        self.assertEqual(status, 200, data)
        self.assertEqual(data["settings"]["window_material"], "flat")
        self.assertIs(data["settings"]["liquid_glass"], False)

    def test_put_non_string_material_is_rejected(self):
        status, _data = self._put_settings({"window_material": 42})
        self.assertEqual(status, 400)


if __name__ == "__main__":
    unittest.main()
