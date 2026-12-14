"""Banner artwork integration: README header, boot screen, empty stage.

The full-resolution banner lives in ``assets/`` (README, Discord artwork,
repo social preview). A 1280x720 copy in ``web/`` serves the boot screen
(baked in by the launcher as a file URI) and the dimmed backdrop behind
the empty Studio player. Video stages stay opaque: the backdrop only
applies while nothing is playing.
"""
import struct
import unittest
from pathlib import Path

from tests._path import ROOT  # noqa: F401,F403
from gui.webapp import launcher as launcher_mod

WEB = Path(ROOT) / "src" / "gui" / "webapp" / "web"


def _png_size(path):
    data = Path(path).read_bytes()[:24]
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        raise AssertionError(f"{path} is not a PNG")
    width, height = struct.unpack(">II", data[16:24])
    return width, height


class BannerAssetTests(unittest.TestCase):
    def test_repo_banner_exists_at_full_resolution(self):
        path = Path(ROOT) / "assets" / "live-recorder-studio-banner.png"
        self.assertTrue(path.is_file())
        self.assertGreater(path.stat().st_size, 100_000)
        self.assertEqual(_png_size(path), (1672, 941))

    def test_web_banner_is_the_resized_copy(self):
        self.assertEqual(_png_size(WEB / "banner.png"), (1280, 720))

    def test_readme_header_uses_the_banner(self):
        readme = (Path(ROOT) / "README.md").read_text(encoding="utf-8")
        self.assertIn("assets/live-recorder-studio-banner.png", readme)


class BannerWiringTests(unittest.TestCase):
    def test_boot_screen_uses_banner_with_favicon_fallback(self):
        html = (WEB / "loading.html").read_text(encoding="utf-8")
        self.assertIn('src="__BANNER__"', html)
        self.assertIn(".banner-img.fallback", html)
        self.assertIn("classList.add('fallback')", html)
        self.assertIn("__FAVICON__", html)

    def test_launcher_bakes_banner_uri(self):
        source = Path(launcher_mod.__file__).read_text(encoding="utf-8")
        self.assertIn('"__BANNER__"', source)
        self.assertIn("banner.png", source)

    def test_baked_boot_page_has_no_banner_placeholder(self):
        _boot, boot_file = launcher_mod._boot_url("http://127.0.0.1:9/")
        self.addCleanup(boot_file.unlink, missing_ok=True)
        html = boot_file.read_text(encoding="utf-8")
        self.assertNotIn("__BANNER__", html)
        self.assertIn("banner.png", html)

    def test_empty_stage_backdrop_and_server_route(self):
        css = (WEB / "styles.css").read_text(encoding="utf-8")
        self.assertIn(".hero-stage:not(.playing)", css)
        self.assertIn("url(/banner.png)", css)
        server = (WEB / "../server.py").read_text(encoding="utf-8")
        self.assertIn('"/banner.png"', server)


if __name__ == "__main__":
    unittest.main()
