"""The portable build should look small, tidy and self-explanatory."""
from pathlib import Path
import unittest

from tests._path import ROOT


class BundleLayoutTests(unittest.TestCase):
    """build.spec should not drag development-only files into _internal."""

    @classmethod
    def setUpClass(cls):
        cls.spec = (Path(ROOT) / "build.spec").read_text(encoding="utf-8")

    def test_unused_runtime_packages_are_excluded(self):
        # Telethon only needs Pillow for sending photos; packaging/importlib
        # helpers are build-time tools, not frozen-app requirements.
        self.assertIn('"PIL", "Pillow"', self.spec)
        self.assertIn('"setuptools", "pkg_resources"', self.spec)

    def test_unused_webview_backends_are_excluded(self):
        for backend in ("android", "cef", "cocoa", "gtk", "qt"):
            self.assertIn(f'"webview.platforms.{backend}"', self.spec)

    def test_no_loose_logo_files_in_the_bundle(self):
        self.assertIn('icon_asset = os.path.join(assets_dir, "app.ico")', self.spec)
        self.assertNotIn("live-recorder-studio-logo", self.spec)

    def test_redundant_source_and_metadata_copies_are_trimmed(self):
        # collect_all() copies .py/.pyd/dist-info files that already live in
        # the PYZ; the tidy helpers keep only runtime data and METADATA.
        self.assertIn("def tidy_data_files(entries):", self.spec)
        self.assertIn("a.datas = tidy_data_files(a.datas)", self.spec)
        self.assertIn("a.binaries = tidy_binaries(a.binaries)", self.spec)
        self.assertIn('"tests" in lower_parts', self.spec)

    def test_ffmpeg_discovery_is_version_agnostic(self):
        self.assertIn("def _winget_ffmpeg_dir()", self.spec)
        self.assertNotIn("ffmpeg-9.1-full_build", self.spec)


class ReleaseStageTests(unittest.TestCase):
    """The visible release folder should stay minimal and predictable."""

    @classmethod
    def setUpClass(cls):
        cls.bat = (Path(ROOT) / "scripts" / "build.bat").read_text(encoding="utf-8")

    def test_stage_has_one_readme_and_a_licenses_folder(self):
        self.assertIn('copy /y "docs\\distribution\\README.txt" "%STAGE%\\README.txt"', self.bat)
        self.assertIn('copy /y "LICENSE" "%STAGE%\\licenses\\LICENSE.txt"', self.bat)
        self.assertIn(
            'copy /y "docs\\distribution\\THIRD-PARTY-NOTICES.txt" '
            '"%STAGE%\\licenses\\THIRD-PARTY-NOTICES.txt"',
            self.bat,
        )

    def test_logos_are_not_copied_to_the_stage_root(self):
        self.assertNotIn("live-recorder-studio-logo", self.bat)

    def test_ffmpeg_license_lookup_has_no_machine_specific_path(self):
        self.assertNotIn("C:\\Users\\", self.bat)
        self.assertIn("Gyan.FFmpeg_*", self.bat)
        self.assertIn("TIKTOK_BUILD_FFMPEG_DIR", self.bat)

    def test_archive_contains_the_stage_folder(self):
        self.assertIn("Compress-Archive -Path '%STAGE%'", self.bat)
        self.assertNotIn("Compress-Archive -Path '%STAGE%\\*'", self.bat)

    def test_stage_verifies_the_visible_files(self):
        self.assertIn(
            "for %%F in (TikTokLiveRecorder.exe README.txt licenses\\LICENSE.txt "
            "licenses\\THIRD-PARTY-NOTICES.txt) do",
            self.bat,
        )


class DistributionDocsTests(unittest.TestCase):
    """The files users see first should explain the portable folder."""

    @classmethod
    def setUpClass(cls):
        cls.folder = Path(ROOT) / "docs" / "distribution"
        cls.readme = (cls.folder / "README.txt").read_text(encoding="utf-8")
        cls.notices = (cls.folder / "THIRD-PARTY-NOTICES.txt").read_text(encoding="utf-8")

    def test_readme_points_at_the_folder_contents_and_data(self):
        for needle in (
            "TikTokLiveRecorder.exe",
            "_internal",
            "licenses",
            "Videos\\TikTokRecorder",
            "Start cookie helper",
        ):
            self.assertIn(needle, self.readme)

    def test_notices_cover_bundled_components(self):
        for needle in ("FFmpeg", "pywebview", "Telethon", "curl_cffi", "HLS.js"):
            self.assertIn(needle, self.notices)


if __name__ == "__main__":
    unittest.main()
