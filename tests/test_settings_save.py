"""Regression checks for the Settings save button getting stuck on 'Saving…'."""
import unittest
from pathlib import Path

from tests._path import ROOT  # noqa: F401

JS = (Path(ROOT) / "src" / "gui" / "webapp" / "web" / "app.js").read_text(encoding="utf-8")


class SettingsSaveTests(unittest.TestCase):
    def save_function(self):
        start = JS.index("async function saveSettings(")
        return JS[start:JS.index("\nfunction ", start + 10)]

    def test_permission_prompt_is_not_awaited_before_saving(self):
        body = self.save_function()
        self.assertNotIn("await Notification.requestPermission()", body)
        self.assertIn("Promise.resolve(Notification.requestPermission()).catch", body)

    def test_save_button_has_a_timeout_recovery(self):
        body = self.save_function()
        self.assertIn('setTimeout(() => {', body)
        self.assertIn('saveBtn.textContent = "Save changes"', body)
        self.assertIn("clearTimeout(guard)", body)
        self.assertIn("15000", body)

    def test_save_still_sends_the_settings_request(self):
        body = self.save_function()
        self.assertIn('api("/api/settings", {', body)
        self.assertIn('method: "PUT"', body)
        self.assertIn("signal:", body)  # stale/concurrent saves abort each other
        self.assertIn("finally", body)


if __name__ == "__main__":
    unittest.main()
