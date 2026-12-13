"""Regression checks for the cookie tutorial, warning banner and first-run gate."""
import unittest
from pathlib import Path

from tests._path import ROOT  # noqa: F401

WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"


def _read(name):
    return (WEB / name).read_text(encoding="utf-8")


class CookieSetupUiTests(unittest.TestCase):
    def setUp(self):
        self.html = _read("index.html")
        self.js = _read("app.js")
        self.css = _read("styles.css")

    def test_warning_banner_is_present_and_wired(self):
        for element_id in ("cookieBanner", "cookieBannerSetup", "cookieBannerLater"):
            self.assertIn(f'id="{element_id}"', self.html)
        self.assertIn("function applyCookieWarning()", self.js)
        self.assertIn("function cookieWarningNeeded()", self.js)
        self.assertIn('$("#cookieBannerSetup").addEventListener', self.js)
        self.assertIn('$("#cookieBannerLater").addEventListener', self.js)
        self.assertIn(".update-banner.is-warn", self.css)

    def test_warning_explains_live_streams_may_be_unavailable(self):
        self.assertIn("some live streams may be unavailable", self.html)
        self.assertIn("live checks", self.html.lower())
        self.assertIn("offline", self.html.lower())
        self.assertIn("some live streams may be unavailable", self.js)

    def test_cookie_page_has_a_tutorial(self):
        self.assertIn("Already have cookies? Paste them here", self.html)
        self.assertIn("Cookie-Editor", self.html)
        self.assertIn("Export", self.html)
        self.assertIn("JSON", self.html)
        self.assertIn("cookie-tutorial", self.css)

    def test_automatic_helper_is_present_and_simple(self):
        for element_id in ("cookieHelper", "cookieHelperStart", "cookieHelperStatus",
                           "cookieHelperSave", "cookieHelperCancel"):
            self.assertIn(f'id="{element_id}"', self.html)
        for hook in (
            "async function openCookieHelper()", "function pollCookieHelper()",
            "function onCookieHelperReady(", "/api/cookie-import/start",
            "/api/cookie-import/status", "/api/cookie-import/finish",
            "/api/cookie-import/cancel", "function ackCookieGateForHelper()",
        ):
            self.assertIn(hook, self.js)
        self.assertIn("Easiest way: get cookies automatically", self.html)
        self.assertIn("No extension, no copying, no technical steps", self.html)
        self.assertIn("I'm logged in", self.html)
        self.assertIn("cookie-helper-steps", self.css)

    def test_backend_never_exposes_cookie_values(self):
        module = (Path(ROOT) / "src" / "gui" / "webapp" / "cookie_import.py").read_text(encoding="utf-8")
        self.assertIn("TIKTOK_DOMAINS", module)
        self.assertIn("Network.getAllCookies", module)
        self.assertIn('cookies[cookie["name"]] = value', module)
        self.assertIn('"logged_in": bool(cookies.get(COOKIE_NAME))', module)
        server = (Path(ROOT) / "src" / "gui" / "webapp" / "server.py").read_text(encoding="utf-8")
        for endpoint in (
            "/api/cookie-import/start", "/api/cookie-import/status",
            "/api/cookie-import/finish", "/api/cookie-import/cancel",
        ):
            self.assertIn(endpoint, server)
        self.assertIn("_COOKIE_IMPORT_LOCK", server)

    def test_assignment_to_all_accounts_is_supported(self):
        state = (Path(ROOT) / "src" / "gui" / "webapp" / "state.py").read_text(encoding="utf-8")
        self.assertIn("def assign_cookie_profile_to_all(", state)
        self.assertIn('if "cookie_profile" in data:', state)

    def test_first_run_gate_is_present_and_dismissible(self):
        for element_id in ("cookieGate", "cookieGateSetup", "cookieGateContinue"):
            self.assertIn(f'id="{element_id}"', self.html)
        for hook in (
            "async function maybeShowCookieGate()", "function openCookieGate()",
            "function closeCookieGate()", "function ackCookieGate(",
            "maybeShowCookieGate();",
        ):
            self.assertIn(hook, self.js)
        self.assertIn("cookie-gate-dialog", self.css)

    def test_gate_uses_persistent_app_state_not_browser_storage(self):
        self.assertIn("async function maybeShowCookieGate()", self.js)
        self.assertIn('api("/api/cookie-gate")', self.js)
        self.assertIn('api("/api/cookie-gate/ack"', self.js)
        self.assertNotIn("tlr_cookie_gate_ack", self.js)
        self.assertNotIn("localStorage.getItem(COOKIE_GATE_KEY)", self.js)
        server = (Path(ROOT) / "src" / "gui" / "webapp" / "server.py").read_text(encoding="utf-8")
        self.assertIn("def cookie_gate_needed()", server)
        self.assertIn("def ack_cookie_gate()", server)
        self.assertIn('path == "/api/cookie-gate"', server)
        self.assertIn('path == "/api/cookie-gate/ack"', server)
        state = (Path(ROOT) / "src" / "gui" / "webapp" / "state.py").read_text(encoding="utf-8")
        self.assertIn('"cookie_gate_ack": False', state)

    def test_gate_is_skipped_when_cookies_are_configured(self):
        server = (Path(ROOT) / "src" / "gui" / "webapp" / "server.py").read_text(encoding="utf-8")
        self.assertIn('if STATE.settings.get("cookie_gate_ack") is True:', server)
        self.assertIn("if not profiles:\n        return True", server)
        self.assertIn('return any(a.get("cookie_profile") is None for a in accounts)', server)

    def test_step_number_css_does_not_style_inline_bold_text(self):
        self.assertIn(".cookie-steps > div > b {", self.css)
        self.assertNotIn(".cookie-steps b {", self.css)

    def test_banner_tracks_profiles_and_account_assignment(self):
        self.assertIn("state.cookieProfiles = data.profiles || []", self.js)
        # Profile index 0 is assigned: the unassigned test must be a
        # null/undefined check, never a falsiness check on cookie_profile.
        self.assertNotIn("!a.cookie_profile", self.js)
        self.assertTrue(any(
            form in self.js
            for form in (
                "a.cookie_profile == null",
                "a.cookie_profile === null",
                "a.cookie_profile === undefined",
                "a.cookie_profile == undefined",
            )
        ))
        self.assertIn("applyCookieWarning();", self.js)

    def test_server_exposes_bootstrap_data_needed_for_warning(self):
        server = (Path(ROOT) / "src" / "gui" / "webapp" / "server.py").read_text(encoding="utf-8")
        self.assertIn('"accounts": STATE.accounts_public()', server)
        self.assertIn('"cookie_profile": a.get("cookie_profile")',
                      (Path(ROOT) / "src" / "gui" / "webapp" / "state.py").read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
