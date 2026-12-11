"""Test builds must announce themselves explicitly in the app."""
import http.client
import json
import os
import tempfile
import unittest
from pathlib import Path

from tests._path import *  # noqa: F401,F403
from gui.webapp import launcher as launcher_mod
from gui.webapp import server as server_mod


def _json_request(port, target):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    conn.request("GET", target)
    res = conn.getresponse()
    body = json.loads(res.read())
    conn.close()
    return res.status, body


class TestBuildFlagTests(unittest.TestCase):
    """server.test_build(): env var or baked-in marker file."""

    def _set_env(self, value):
        old = os.environ.get("TLR_TEST_BUILD")
        if value is None:
            os.environ.pop("TLR_TEST_BUILD", None)
        else:
            os.environ["TLR_TEST_BUILD"] = value

        def restore():
            if old is None:
                os.environ.pop("TLR_TEST_BUILD", None)
            else:
                os.environ["TLR_TEST_BUILD"] = old

        self.addCleanup(restore)

    def test_env_var_marks_test_build(self):
        for value in ("1", "true", "yes", "on", " ON "):
            self._set_env(value)
            self.assertTrue(server_mod.test_build())

    def test_env_var_clears_test_build(self):
        for value in ("0", "false", "no", "off", ""):
            self._set_env(value)
            self.assertFalse(server_mod.test_build())

    def test_marker_file_marks_test_build(self):
        # builders set TLR_TEST_BUILD in the env on the testing branch; clear it
        # so the marker-file check is exercised on its own.
        self._set_env(None)
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "test_build"
            self.assertFalse(server_mod.test_build(marker=marker))
            marker.write_text("test build", encoding="utf-8")
            self.assertTrue(server_mod.test_build(marker=marker))
            marker.unlink()
            self.assertFalse(server_mod.test_build(marker=marker))

    def test_bootstrap_exposes_the_flag(self):
        self._set_env(None)
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)
        self.addCleanup(self.httpd.server_close)
        self.addCleanup(self.httpd.shutdown)
        _, data = _json_request(self.port, "/api/bootstrap")
        self.assertFalse(data["test_build"])
        self.assertNotIn("TEST BUILD", launcher_mod.WINDOW_TITLE)
        self._set_env("1")
        _, data = _json_request(self.port, "/api/bootstrap")
        self.assertTrue(data["test_build"])
        code, data = _json_request(self.port, "/api/health")
        self.assertEqual(code, 200)
        self.assertTrue(data["test_build"])


class TestBuildUiTests(unittest.TestCase):
    """The notice has to exist in the markup and be wired in the JS."""

    def test_banner_and_sidebar_tag_exist(self):
        html = (server_mod.WEB_DIR / "index.html").read_text(encoding="utf-8")
        self.assertIn('id="testBuildBanner"', html)
        self.assertIn('id="testBuildTag"', html)
        self.assertIn("TEST BUILD", html)
        css = (server_mod.WEB_DIR / "styles.css").read_text(encoding="utf-8")
        self.assertIn(".test-tag", css)
        self.assertIn(".test-tag[hidden] { display: none; }", css)

    def test_app_js_applies_bootstrap_flag(self):
        js = (server_mod.WEB_DIR / "app.js").read_text(encoding="utf-8")
        self.assertIn("function applyTestBuild(", js)
        self.assertIn("document.title = isTest ? TEST_BUILD_TITLE : RELEASE_TITLE;", js)
        # Called from bootstrap() right after the update status is applied.
        self.assertTrue(
            "applyUpdateStatus(data.update);\n    applyTestBuild(data.test_build);"
            in js
            or "applyTestBuild(data.test_build);" in js,
        )
        self.assertIn("TEST_BUILD_TITLE", js)

    def test_boot_page_bakes_the_notice(self):
        # Ambient TLR_TEST_BUILD (build.bat sets it on the testing branch) cannot
        # leak into "unflagged" expectations.
        old = os.environ.get("TLR_TEST_BUILD")
        os.environ.pop("TLR_TEST_BUILD", None)

        def restore_old():
            if old is None:
                os.environ.pop("TLR_TEST_BUILD", None)
            else:
                os.environ["TLR_TEST_BUILD"] = old

        self.addCleanup(restore_old)
        boot_template = (server_mod.WEB_DIR / "loading.html").read_text(
            encoding="utf-8"
        )
        self.assertIn("__BOOT_TEST__", boot_template)
        self.assertIn("__BOOT_TEST_NOTE__", boot_template)
        boot, boot_file = launcher_mod._boot_url(f"http://127.0.0.1:{os.getpid()}/")
        self.addCleanup(boot_file.unlink, missing_ok=True)
        baked = boot_file.read_text(encoding="utf-8")
        self.assertNotIn("__BOOT_TEST__", baked)
        self.assertNotIn("__BOOT_TEST_NOTE__", baked)
        self.assertNotIn("TEST BUILD", baked)
        self.assertTrue(launcher_mod._boot_url.__doc__ is not None)

    def test_boot_page_says_test_build_when_flagged(self):
        old = os.environ.get("TLR_TEST_BUILD")
        os.environ["TLR_TEST_BUILD"] = "1"
        try:
            boot, boot_file = launcher_mod._boot_url(f"http://127.0.0.1:{os.getpid()}/")
        finally:
            if old is None:
                os.environ.pop("TLR_TEST_BUILD", None)
            else:
                os.environ["TLR_TEST_BUILD"] = old
        self.addCleanup(boot_file.unlink, missing_ok=True)
        baked = boot_file.read_text(encoding="utf-8")
        self.assertIn("— TEST BUILD", baked)
        self.assertIn("boot-test", baked)

    def test_launcher_marks_the_window_title(self):
        launcher = Path(launcher_mod.__file__).read_text(encoding="utf-8")
        self.assertIn("TEST_BUILD_SUFFIX", launcher)
        self.assertIn("window_title", launcher)
        self.assertIn("_open_native_window(start_url, window_title)", launcher)

    def test_build_script_marks_the_testing_branch(self):
        bat = (Path(ROOT) / "scripts" / "build.bat").read_text(encoding="utf-8")
        self.assertIn("rev-parse --abbrev-ref HEAD", bat)
        self.assertIn("TLR_TEST_BUILD", bat)
        self.assertIn("testing", bat)

    def test_build_spec_bakes_the_marker(self):
        spec = (Path(ROOT) / "build.spec").read_text(encoding="utf-8")
        self.assertIn("TLR_TEST_BUILD", spec)
        self.assertIn("datas.append((marker,", spec)
        # The filename the spec embeds and the one the server looks for agree.
        self.assertIn(f'TEST_BUILD_MARKER = "{server_mod.TEST_BUILD_MARKER}"', spec)


class BuildScriptReleaseContractTests(unittest.TestCase):
    """scripts/build.bat must never let the tag reach an official build.

    Official main/tag builds stage under the release name and bake no
    marker; only testing-branch builds (or an explicit
    TLR_TEST_BUILD=1/true/yes/on) produce a labeled test package under a
    name that can never be mistaken for a release.
    """

    @staticmethod
    def _build_script() -> str:
        return (Path(ROOT) / "scripts" / "build.bat").read_text(encoding="utf-8")

    def test_env_var_follows_the_same_truthy_contract_as_the_app(self):
        bat = self._build_script()
        # Snapshot first, default to OFF: a stray value a previous
        # test run left exported in the shell must not flag main builds.
        self.assertIn('set "TLR_REQUEST=%TLR_TEST_BUILD%"', bat)
        self.assertIn('set "TLR_TEST_BUILD=0"', bat)
        # Truthy exactly like build.spec / server.test_build().
        self.assertIn("for %%V in (1 true yes on) do", bat)

    def test_junk_env_value_cannot_flag_an_official_build(self):
        bat = self._build_script()
        # No "anything unrecognized becomes 1" coercion remains.
        self.assertNotIn('if /I not "%TLR_TEST_BUILD%"=="1"', bat)

    def test_testing_branch_still_defaults_to_a_test_build(self):
        bat = self._build_script()
        # No explicit request -> the testing branch announces itself.
        self.assertIn(
            'if not defined TLR_REQUEST if /I "%TLR_BUILD_BRANCH%"=="testing" set '
            '"TLR_TEST_BUILD=1"',
            bat,
        )

    def test_test_build_stages_a_distinct_folder_name(self):
        bat = self._build_script()
        # A testing output must never look like the official release folder.
        self.assertIn("dist\\TikTokLiveRecorder-TESTING-v%APP_VERSION%-win64", bat)
        self.assertIn(
            'set "STAGE=dist\\TikTokLiveRecorder-v%APP_VERSION%-win64"',
            bat,
        )

    def test_build_verifies_the_marker_before_packaging(self):
        bat = self._build_script()
        # Fail the build instead of shipping an official build wearing the tag.
        self.assertIn("_internal\\gui\\webapp\\test_build", bat)
        self.assertIn("refusing to ship", bat)

    def test_preflight_judges_the_unittest_verdict_line(self):
        # Some Windows Pythons close a stdio fd during interpreter teardown on
        # CI, so the process exits 1 even when unittest printed "OK". The
        # build gates on the verdict line in that case.
        bat = self._build_script()
        self.assertIn('findstr /B /C:"FAILED ("', bat)
        self.assertIn('findstr /B /C:"OK ("', bat)
        self.assertIn("set \"UNITTEST_RC=%ERRORLEVEL%\"", bat)


if __name__ == "__main__":
    unittest.main()
