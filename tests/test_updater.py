"""Tests for the GitHub Releases update checker and one-click updater.

Adapted from the v7.7.5 suite that was removed with the updater in v7.7.6:
canonical repo slug, current staged layout (README.txt + licenses/), and an
explicit Restart step instead of the old automatic restart timer.
"""
import http.client
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import warnings
import zipfile
from pathlib import Path
from unittest.mock import MagicMock, patch

from tests._path import *  # noqa: F401,F403
from gui.webapp import server as server_mod
from gui.webapp import state as state_mod
from gui.webapp import updater as updater_mod
from gui.webapp.updater import UpdateManager, is_newer_version, parse_version

RELEASE_URL = (
    "https://github.com/fervids/Live-Recorder-Studio/releases/download/"
    "v7.7.2/TikTokLiveRecorder-v7.7.2-win64.zip"
)


ZIP_NAME = "TikTokLiveRecorder-v7.7.2-win64.zip"
CHECKSUM_NAME = ZIP_NAME + ".sha256"
CHECKSUM_URL = RELEASE_URL + ".sha256"
DIGEST = "a" * 64


def _release_payload(with_asset=True, with_checksum=True):
    payload = {
        "tag_name": "v7.7.2",
        "html_url": "https://github.com/fervids/Live-Recorder-Studio/releases/tag/v7.7.2",
        "published_at": "2026-11-30T00:00:00Z",
        "body": "Release notes",
        "assets": [],
    }
    if with_asset:
        payload["assets"].append({
            "name": ZIP_NAME,
            "size": 4096,
            "browser_download_url": RELEASE_URL,
        })
    if with_checksum:
        payload["assets"].append({
            "name": CHECKSUM_NAME,
            "size": 130,
            "browser_download_url": CHECKSUM_URL,
        })
    return payload


class _Response:
    def __init__(self, payload, url=updater_mod.API_URL, error=None):
        self._payload = payload
        self.url = url
        self._error = error

    def raise_for_status(self):
        if self._error:
            raise self._error

    def json(self):
        return self._payload


class VersionTests(unittest.TestCase):
    def test_parse_version(self):
        self.assertEqual(parse_version("v7.7.2"), (7, 7, 2))
        self.assertEqual(parse_version("7.7.1"), (7, 7, 1))
        self.assertIsNone(parse_version("latest"))
        self.assertIsNone(parse_version("v7.7"))

    def test_is_newer(self):
        self.assertTrue(is_newer_version("v7.7.2", "7.7.1"))
        self.assertTrue(is_newer_version("8.0.0", "v7.9.9"))
        self.assertFalse(is_newer_version("v7.7.1", "7.7.1"))
        self.assertFalse(is_newer_version("v7.6.0", "7.7.1"))
        self.assertFalse(is_newer_version("bad", "7.7.1"))

    def test_parse_version_uppercase_v(self):
        self.assertEqual(parse_version("V7.7.2"), (7, 7, 2))
        self.assertTrue(is_newer_version("V7.7.3", "7.7.2"))
        self.assertFalse(is_newer_version("v7.7.2", "V7.7.2"))

    def test_parse_version_garbage(self):
        for value in (None, "", 772, ["7.7.2"], "v7.7.2-beta", "v7.7", "v7..2"):
            self.assertIsNone(parse_version(value), repr(value))


class CheckerTests(unittest.TestCase):
    def setUp(self):
        self.manager = UpdateManager()
        self.patches = [
            patch.object(UpdateManager, "_save_last_check"),
            patch.object(UpdateManager, "_broadcast"),
        ]
        for item in self.patches:
            item.start()
        self.addCleanup(self._stop_patches)

    def _stop_patches(self):
        for item in reversed(self.patches):
            item.stop()

    def test_available_release(self):
        response = _Response(_release_payload())
        with patch.object(updater_mod.requests, "get", return_value=response):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "available")
        self.assertTrue(status["available"])
        self.assertEqual(status["latest"], "7.7.2")
        self.assertEqual(status["asset"], ZIP_NAME)
        self.assertEqual(status["size"], 4096)
        self.assertEqual(self.manager._private_url, RELEASE_URL)
        self.assertEqual(self.manager._private_checksum_url, CHECKSUM_URL)
        self.assertNotIn("download_url", status)
        self.assertNotIn("checksum_url", status)
        # Source checkouts cannot install over themselves; frozen builds can.
        self.assertEqual(status["can_install"], bool(getattr(sys, "frozen", False)))

    def test_up_to_date(self):
        payload = _release_payload()
        payload["tag_name"] = "v7.7.1"
        with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "up_to_date")
        self.assertFalse(status["available"])

    def test_release_without_windows_asset(self):
        with patch.object(
            updater_mod.requests, "get", return_value=_Response(_release_payload(False))
        ):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "unavailable")
        self.assertTrue(status["available"])
        self.assertEqual(status["asset"], "")

    def test_release_without_checksum_cannot_be_installed(self):
        payload = _release_payload(with_checksum=False)
        with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "unavailable")
        self.assertFalse(status["available"])
        self.assertIn("checksum", status["error"])
        self.assertFalse(self.manager._private_checksum_url)

    def test_rejects_asset_hosted_outside_github(self):
        payload = _release_payload()
        payload["assets"][0]["browser_download_url"] = "https://evil.example/package.zip"
        with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "unavailable")
        self.assertEqual(status["asset"], "")

    def test_invalid_tag_is_reported_as_error(self):
        payload = _release_payload()
        payload["tag_name"] = "nightly"
        with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "error")

    def test_check_is_throttled(self):
        response = _Response(_release_payload())
        with patch.object(updater_mod.requests, "get", return_value=response) as get:
            self.manager.check("7.7.1", force=True)
            self.manager.check("7.7.1", force=False)
        get.assert_called_once()

    def test_asset_version_must_match_tag(self):
        # Tag says v7.7.2 but both assets name v7.7.1: not an upgrade path.
        payload = _release_payload()
        for asset in payload["assets"]:
            asset["name"] = asset["name"].replace("v7.7.2", "v7.7.1")
            asset["browser_download_url"] = asset["browser_download_url"].replace(
                "v7.7.2", "v7.7.1"
            )
        with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "unavailable")
        self.assertEqual(status["asset"], "")
        self.assertFalse(self.manager._private_url)
        self.assertFalse(self.manager._private_checksum_url)

    def test_checksum_version_must_match_tag(self):
        payload = _release_payload()
        payload["assets"][1]["name"] = CHECKSUM_NAME.replace("v7.7.2", "v9.9.9")
        with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "unavailable")
        self.assertFalse(status["available"])
        self.assertIn("checksum", status["error"])
        self.assertFalse(self.manager._private_url)
        self.assertFalse(self.manager._private_checksum_url)

    def test_release_page_url_is_vetted(self):
        for hostile in ("javascript:alert(1)", "https://evil.example/phish", "data:text/html,x"):
            payload = _release_payload()
            payload["html_url"] = hostile
            with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
                status = self.manager.check("7.7.1", force=True)
            self.assertEqual(status["url"], updater_mod.RELEASES_URL, hostile)
        with patch.object(
            updater_mod.requests, "get", return_value=_Response(_release_payload())
        ):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(
            status["url"],
            "https://github.com/fervids/Live-Recorder-Studio/releases/tag/v7.7.2",
        )

    def test_malformed_asset_sizes_become_unknown(self):
        for bad_size in (float("inf"), float("nan"), -4096, True, "abc", None):
            payload = _release_payload()
            payload["assets"][0]["size"] = bad_size
            with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
                status = self.manager.check("7.7.1", force=True)
            self.assertEqual(status["state"], "available", repr(bad_size))
            self.assertEqual(status["size"], 0, repr(bad_size))

    def test_stale_private_urls_cleared_when_no_longer_installable(self):
        with patch.object(
            updater_mod.requests, "get", return_value=_Response(_release_payload())
        ):
            self.manager.check("7.7.1", force=True)
        self.assertEqual(self.manager._private_url, RELEASE_URL)
        payload = _release_payload()
        payload["tag_name"] = "v7.7.1"
        with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "up_to_date")
        self.assertFalse(self.manager._private_url)
        self.assertFalse(self.manager._private_checksum_url)

    def test_failed_check_clears_stale_availability(self):
        with patch.object(
            updater_mod.requests, "get", return_value=_Response(_release_payload())
        ):
            self.manager.check("7.7.1", force=True)
        with patch.object(
            updater_mod.requests,
            "get",
            side_effect=updater_mod.requests.ConnectionError("down"),
        ):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "error")
        self.assertFalse(status["available"])
        self.assertFalse(self.manager._private_url)
        self.assertFalse(self.manager._private_checksum_url)

    def test_broadcasts_never_carry_private_download_urls(self):
        manager = UpdateManager()
        with patch.object(UpdateManager, "_save_last_check"):
            with patch.object(UpdateManager, "_broadcast") as broadcast:
                with patch.object(
                    updater_mod.requests, "get", return_value=_Response(_release_payload())
                ):
                    manager.check("7.7.1", force=True)
        self.assertTrue(broadcast.call_args_list)
        for call in broadcast.call_args_list:
            payload = str(call.args[-1])
            self.assertNotIn(RELEASE_URL, payload)
            self.assertNotIn(CHECKSUM_URL, payload)
            update = call.args[-1].get("update", {})
            self.assertNotIn("download_url", update)
            self.assertNotIn("checksum_url", update)

    def test_api_redirect_to_unexpected_host_is_rejected(self):
        response = _Response(_release_payload(), url="https://evil.example/latest")
        with patch.object(updater_mod.requests, "get", return_value=response):
            status = self.manager.check("7.7.1", force=True)
        self.assertEqual(status["state"], "error")
        self.assertFalse(status["available"])

    def test_malformed_assets_shapes_do_not_crash(self):
        for assets in ("oops", {"name": "x"}, [None, 42, "junk"]):
            payload = _release_payload()
            payload["assets"] = assets
            with patch.object(updater_mod.requests, "get", return_value=_Response(payload)):
                status = self.manager.check("7.7.1", force=True)
            self.assertEqual(status["state"], "unavailable", repr(assets))


class StartCheckTests(unittest.TestCase):
    def setUp(self):
        self.manager = UpdateManager()
        self.patches = [
            patch.object(UpdateManager, "_save_last_check"),
            patch.object(UpdateManager, "_broadcast"),
        ]
        for item in self.patches:
            item.start()
        self.addCleanup(self._stop_patches)

    def _stop_patches(self):
        for item in reversed(self.patches):
            item.stop()

    def test_start_check_claims_checking_and_dedupes(self):
        spawned = []

        class FakeThread:
            def __init__(self, target=None, args=(), **kwargs):
                spawned.append(target)

            def start(self):
                pass

        with patch.object(updater_mod.threading, "Thread", FakeThread):
            first = self.manager.start_check("7.7.1")
            second = self.manager.start_check("7.7.1")
        self.assertEqual(len(spawned), 1)
        self.assertEqual(first["state"], "checking")
        self.assertEqual(second["state"], "checking")

    def test_throttled_claimed_check_restores_prior_state(self):
        with patch.object(
            updater_mod.requests, "get", return_value=_Response(_release_payload())
        ):
            self.manager.check("7.7.1", force=True)
        self.assertEqual(self.manager._status["state"], "available")

        class EagerThread:
            def __init__(self, target=None, args=(), **kwargs):
                self._target, self._args = target, args

            def start(self):
                self._target(*self._args)

        with patch.object(updater_mod.threading, "Thread", EagerThread):
            status = self.manager.start_check("7.7.1", force=False)
        self.assertEqual(status["state"], "available")


class ChecksumTests(unittest.TestCase):
    def test_only_github_hosts_are_allowed(self):
        self.assertTrue(UpdateManager._allowed_url(RELEASE_URL))
        self.assertTrue(UpdateManager._allowed_url(CHECKSUM_URL))
        # GitHub currently redirects release assets to this CDN host.
        self.assertTrue(
            UpdateManager._allowed_url(
                "https://release-assets.githubusercontent.com/asset.zip"
            )
        )
        self.assertFalse(UpdateManager._allowed_url("http://github.com/pkg.zip"))
        self.assertFalse(UpdateManager._allowed_url("https://evil.example/pkg.zip"))
        # Host-spoofing shapes must stay rejected; the genuine host with
        # userinfo/a port is still GitHub and stays allowed.
        self.assertFalse(UpdateManager._allowed_url("https://github.com@evil.example/x.zip"))
        self.assertFalse(
            UpdateManager._allowed_url("https://github.com.evil.example/x.zip")
        )
        self.assertFalse(
            UpdateManager._allowed_url(
                "https://release-assets.githubusercontent.com.evil.example/x.zip"
            )
        )
        self.assertFalse(UpdateManager._allowed_url("https://github.com./x.zip"))
        self.assertFalse(UpdateManager._allowed_url("//github.com/x.zip"))
        self.assertFalse(UpdateManager._allowed_url(""))
        self.assertFalse(UpdateManager._allowed_url(None))
        self.assertTrue(UpdateManager._allowed_url("https://github.com:443/x.zip"))

    def test_parses_sha256sum_line(self):
        parsed = UpdateManager.parse_checksum(f"{DIGEST}  {ZIP_NAME}\n", ZIP_NAME)
        self.assertEqual(parsed, DIGEST)

    def test_parses_bare_digest(self):
        self.assertEqual(UpdateManager.parse_checksum(DIGEST, ZIP_NAME), DIGEST)

    def test_rejects_invalid_digest(self):
        with self.assertRaises(ValueError):
            UpdateManager.parse_checksum("not-a-hash  " + ZIP_NAME, ZIP_NAME)

    def test_rejects_checksum_for_another_asset(self):
        with self.assertRaises(ValueError):
            UpdateManager.parse_checksum(
                DIGEST + "  TikTokLiveRecorder-v9.9.9-win64.zip", ZIP_NAME
            )

    def test_rejects_empty_checksum(self):
        with self.assertRaises(ValueError):
            UpdateManager.parse_checksum("   \n", ZIP_NAME)

    def test_parses_binary_marker_uppercase_and_crlf(self):
        self.assertEqual(
            UpdateManager.parse_checksum(f"{DIGEST} *{ZIP_NAME}\n", ZIP_NAME), DIGEST
        )
        self.assertEqual(
            UpdateManager.parse_checksum(f"{DIGEST.upper()}  {ZIP_NAME}\r\n", ZIP_NAME),
            DIGEST,
        )
        self.assertEqual(
            UpdateManager.parse_checksum(f"\ufeff{DIGEST}  {ZIP_NAME}\n", ZIP_NAME),
            DIGEST,
        )

    def test_parses_name_with_directory_prefix(self):
        self.assertEqual(
            UpdateManager.parse_checksum(f"{DIGEST}  ./{ZIP_NAME}\n", ZIP_NAME), DIGEST
        )

    def test_rejects_multi_line_and_extra_fields(self):
        with self.assertRaises(ValueError):
            UpdateManager.parse_checksum(
                f"{DIGEST}  {ZIP_NAME}\n{DIGEST}  {ZIP_NAME}\n", ZIP_NAME
            )
        with self.assertRaises(ValueError):
            UpdateManager.parse_checksum(f"{DIGEST}  {ZIP_NAME} extra\n", ZIP_NAME)
        with self.assertRaises(ValueError):
            UpdateManager.parse_checksum(f"{DIGEST}  {ZIP_NAME.lower()}\n", ZIP_NAME)


class InstallVerificationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        root = Path(self.tmp.name)
        self.part = root / "release.zip.part"
        self.staging = root / "staging"
        self.patches = [
            patch.object(updater_mod, "UPDATE_DIR", root / "updates"),
            patch.object(updater_mod, "PART_PATH", self.part),
            patch.object(updater_mod, "STAGING_DIR", self.staging),
            patch.object(UpdateManager, "_broadcast"),
            patch.object(UpdateManager, "_save_last_check"),
        ]
        for item in self.patches:
            item.start()
        self.addCleanup(self._stop_patches)
        self.manager = UpdateManager()

    def _stop_patches(self):
        for item in reversed(self.patches):
            item.stop()

    def _manager_with_release(self, payload_bytes=b"zip bytes"):
        import hashlib

        digest = hashlib.sha256(payload_bytes).hexdigest()
        with self.manager._lock:
            self.manager._status.update({
                "state": "available",
                "available": True,
                "asset": ZIP_NAME,
                "size": len(payload_bytes),
            })
            self.manager._private_url = RELEASE_URL
            self.manager._private_checksum_url = CHECKSUM_URL
        return digest, payload_bytes

    def _responses(self, checksum_text, archive_bytes):
        checksum = _StreamResponse(checksum_text.encode("ascii"), CHECKSUM_URL)
        archive = _StreamResponse(archive_bytes, RELEASE_URL, stream=True)
        return [checksum, archive]

    def test_matching_checksum_stages_package(self):
        import io
        import zipfile

        buf = io.BytesIO()
        root_name = ZIP_NAME[:-4]
        with zipfile.ZipFile(buf, "w") as bundle:
            bundle.writestr(root_name + "/TikTokLiveRecorder.exe", b"exe")
            bundle.writestr(root_name + "/README.txt", b"readme")
            bundle.writestr(root_name + "/licenses/LICENSE.txt", b"license")
            bundle.writestr(root_name + "/_internal/engine.dll", b"dll")
        payload_bytes = buf.getvalue()
        digest, _ = self._manager_with_release(payload_bytes)
        responses = self._responses(f"{digest}  {ZIP_NAME}\n", payload_bytes)
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "ready")
        self.assertEqual(self.manager._status["progress"], 100)
        staged = self.staging / root_name
        self.assertTrue((staged / "TikTokLiveRecorder.exe").is_file())
        self.assertTrue((staged / "README.txt").is_file())
        self.assertTrue((staged / "licenses" / "LICENSE.txt").is_file())
        self.assertTrue((staged / "_internal" / "engine.dll").is_file())

    def test_mismatched_checksum_never_stages(self):
        _, payload_bytes = self._manager_with_release()
        responses = self._responses(f"{DIGEST}  {ZIP_NAME}\n", payload_bytes)
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            self.manager._install_worker()
        # Retryable: back to "available" with the failure shown, so Update
        # now can be clicked again; nothing staged, nothing left behind.
        self.assertEqual(self.manager._status["state"], "available")
        self.assertIn("verification", self.manager._status["error"])
        self.assertFalse(self.staging.exists())
        self.assertFalse(self.part.exists())
        self.assertIsNone(self.manager._package)

    def test_checksum_for_wrong_asset_is_rejected(self):
        _, payload_bytes = self._manager_with_release()
        responses = self._responses(
            DIGEST + "  TikTokLiveRecorder-v9.9.9-win64.zip\n", payload_bytes
        )
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        self.assertFalse(self.staging.exists())
        self.assertFalse(self.part.exists())

    def test_successful_install_removes_part_file(self):
        import io

        buf = io.BytesIO()
        with zipfile.ZipFile(buf, "w") as bundle:
            bundle.writestr(
                "TikTokLiveRecorder-v7.7.2-win64/TikTokLiveRecorder.exe", b"exe"
            )
        payload_bytes = buf.getvalue()
        digest, _ = self._manager_with_release(payload_bytes)
        responses = self._responses(f"{digest}  {ZIP_NAME}\n", payload_bytes)
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "ready")
        self.assertFalse(self.part.exists())

    def test_zip_redirect_to_unexpected_host_is_rejected(self):
        _, payload_bytes = self._manager_with_release(b"zip bytes")
        digest = "0" * 64
        responses = [
            _StreamResponse(f"{digest}  {ZIP_NAME}\n".encode("ascii"), CHECKSUM_URL),
            _StreamResponse(payload_bytes, "https://evil.example/x.zip", stream=True),
        ]
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        self.assertFalse(self.staging.exists())
        self.assertFalse(self.part.exists())

    def test_checksum_redirect_to_unexpected_host_stops_before_zip(self):
        _, payload_bytes = self._manager_with_release(b"zip bytes")
        get = MagicMock(side_effect=[
            _StreamResponse(f"{DIGEST}  {ZIP_NAME}\n".encode("ascii"), "https://evil.example/c"),
            _StreamResponse(payload_bytes, RELEASE_URL, stream=True),
        ])
        with patch.object(updater_mod.requests, "get", get):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        get.assert_called_once()
        self.assertFalse(self.staging.exists())

    def test_declared_size_mismatch_is_rejected(self):
        digest, payload_bytes = self._manager_with_release(b"zip bytes")
        with self.manager._lock:
            self.manager._status["size"] = 999999
        responses = self._responses(f"{digest}  {ZIP_NAME}\n", payload_bytes)
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        self.assertFalse(self.staging.exists())
        self.assertFalse(self.part.exists())

    def test_oversize_and_empty_downloads_are_rejected(self):
        digest, payload_bytes = self._manager_with_release(b"x" * 4096)
        responses = self._responses(f"{digest}  {ZIP_NAME}\n", payload_bytes)
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            with patch.object(updater_mod, "MAX_ASSET_BYTES", 64):
                self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        self.assertFalse(self.part.exists())

        import hashlib

        empty_digest = hashlib.sha256(b"").hexdigest()
        self._manager_with_release(b"")
        responses = self._responses(f"{empty_digest}  {ZIP_NAME}\n", b"")
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        self.assertFalse(self.part.exists())

    def test_oversize_checksum_body_is_rejected(self):
        _, payload_bytes = self._manager_with_release(b"zip bytes")
        get = MagicMock(side_effect=[
            _StreamResponse(b"a" * 9000, CHECKSUM_URL),
            _StreamResponse(payload_bytes, RELEASE_URL, stream=True),
        ])
        with patch.object(updater_mod.requests, "get", get):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        get.assert_called_once()
        self.assertFalse(self.staging.exists())

    def test_non_ascii_checksum_is_rejected(self):
        _, payload_bytes = self._manager_with_release(b"zip bytes")
        get = MagicMock(side_effect=[
            _StreamResponse(b"\xff\xfe" + b"a" * 64, CHECKSUM_URL),
            _StreamResponse(payload_bytes, RELEASE_URL, stream=True),
        ])
        with patch.object(updater_mod.requests, "get", get):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        get.assert_called_once()

    def test_mid_stream_drop_leaves_nothing_behind(self):
        class DropResponse(_StreamResponse):
            def iter_content(self, size):
                yield self._payload[:1]
                raise updater_mod.requests.ConnectionError("dropped")

        _, payload_bytes = self._manager_with_release(b"zip bytes" * 100)
        responses = [
            _StreamResponse(
                f"{'0' * 64}  {ZIP_NAME}\n".encode("ascii"), CHECKSUM_URL
            ),
            DropResponse(payload_bytes, RELEASE_URL, stream=True),
        ]
        with patch.object(updater_mod.requests, "get", side_effect=responses):
            self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")
        self.assertFalse(self.part.exists())
        self.assertFalse(self.staging.exists())

    def test_part_unlink_failure_does_not_strand_state(self):
        # An antivirus-locked .part must not mask the real failure or leave
        # the machine stuck on "downloading" forever.
        _, payload_bytes = self._manager_with_release(b"zip bytes")
        responses = self._responses(f"{DIGEST}  {ZIP_NAME}\n", payload_bytes)
        part_path = self.part
        orig_unlink = Path.unlink

        def flaky_unlink(path, *args, **kwargs):
            if path == part_path:
                raise PermissionError("locked")
            return orig_unlink(path, *args, **kwargs)

        with patch.object(updater_mod.requests, "get", side_effect=responses):
            with patch.object(Path, "unlink", flaky_unlink):
                self.manager._install_worker()
        self.assertEqual(self.manager._status["state"], "available")


class _StreamResponse:
    """Minimal requests-shaped response for updater download tests."""

    def __init__(self, payload: bytes, url: str, stream=False):
        self._payload = payload
        self.url = url

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False

    def raise_for_status(self):
        return None

    @property
    def content(self):
        return self._payload

    def iter_content(self, size):
        for offset in range(0, len(self._payload), size):
            yield self._payload[offset:offset + size]


class StartInstallTests(unittest.TestCase):
    def setUp(self):
        self.manager = UpdateManager()
        self.patches = [
            patch.object(UpdateManager, "_broadcast"),
            patch.object(UpdateManager, "_save_last_check"),
        ]
        for item in self.patches:
            item.start()
        self.addCleanup(self._stop_patches)

    def _stop_patches(self):
        for item in reversed(self.patches):
            item.stop()

    def _arm(self, asset=ZIP_NAME):
        with self.manager._lock:
            self.manager._status.update({
                "state": "available",
                "available": True,
                "asset": asset,
                "size": 4096,
                "latest": "7.7.2",
            })
            self.manager._private_url = RELEASE_URL
            self.manager._private_checksum_url = CHECKSUM_URL

    def test_unfrozen_build_cannot_install(self):
        self._arm()
        with patch.object(sys, "frozen", False, create=True):
            status = self.manager.start_install("7.7.1")
        self.assertEqual(status["state"], "error")
        self.assertIn("installed Windows app", status["error"])
        self.assertIsNone(self.manager._install_job)

    def test_recording_blocks_install(self):
        self._arm()
        with patch.object(sys, "frozen", True, create=True):
            with patch.object(UpdateManager, "_recordings_active", return_value=True):
                status = self.manager.start_install("7.7.1")
        self.assertEqual(status["state"], "available")
        self.assertIn("recording", status["error"])

    def test_missing_checksum_url_cannot_install(self):
        self._arm()
        self.manager._private_checksum_url = ""
        with patch.object(sys, "frozen", True, create=True):
            status = self.manager.start_install("7.7.1")
        self.assertEqual(status["state"], "error")
        self.assertIn("No verified update", status["error"])

    def test_downgrade_asset_is_refused(self):
        self._arm(asset="TikTokLiveRecorder-v7.7.1-win64.zip")
        with patch.object(sys, "frozen", True, create=True):
            with patch.object(
                UpdateManager, "_recordings_active", return_value=False
            ):
                with patch.object(updater_mod.threading, "Thread") as thread:
                    status = self.manager.start_install("7.7.2")
        self.assertEqual(status["state"], "error")
        thread.assert_not_called()

    def test_double_install_spawns_a_single_worker(self):
        self._arm()
        spawned = []

        class FakeThread:
            def __init__(self, target=None, args=(), **kwargs):
                spawned.append(target)

            def start(self):
                pass

        with patch.object(sys, "frozen", True, create=True):
            with patch.object(
                UpdateManager, "_recordings_active", return_value=False
            ):
                with patch.object(updater_mod.threading, "Thread", FakeThread):
                    first = self.manager.start_install("7.7.1")
                    second = self.manager.start_install("7.7.1")
        self.assertEqual(len(spawned), 1)
        self.assertEqual(first["state"], "downloading")
        self.assertEqual(second["state"], "downloading")
        self.assertEqual(
            self.manager._install_job, (RELEASE_URL, CHECKSUM_URL, ZIP_NAME, 4096)
        )

    def test_concurrent_install_spawns_single_worker(self):
        self._arm()
        spawned = []

        class FakeThread:
            def __init__(self, target=None, args=(), **kwargs):
                spawned.append(target)

            def start(self):
                pass

        barrier = threading.Barrier(8)
        results = []

        def call():
            barrier.wait(timeout=10)
            results.append(self.manager.start_install("7.7.1")["state"])

        workers = [threading.Thread(target=call) for _ in range(8)]
        with patch.object(sys, "frozen", True, create=True):
            with patch.object(
                UpdateManager, "_recordings_active", return_value=False
            ):
                with patch.object(updater_mod.threading, "Thread", FakeThread):
                    for worker in workers:
                        worker.start()
                    for worker in workers:
                        worker.join(timeout=10)
        self.assertEqual(len(spawned), 1)
        self.assertEqual(set(results), {"downloading"})

    def test_fast_failing_worker_is_not_overwritten_to_downloading(self):
        self._arm()

        class EagerThread:
            def __init__(self, target=None, args=(), **kwargs):
                self._target, self._args = target, args

            def start(self):
                self._target(*self._args)

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            patches = [
                patch.object(updater_mod, "UPDATE_DIR", root / "updates"),
                patch.object(updater_mod, "PART_PATH", root / "updates" / "r.part"),
                patch.object(updater_mod, "STAGING_DIR", root / "staging"),
                patch.object(sys, "frozen", True, create=True),
                patch.object(UpdateManager, "_recordings_active", return_value=False),
                patch.object(updater_mod.threading, "Thread", EagerThread),
                patch.object(
                    updater_mod.requests,
                    "get",
                    side_effect=updater_mod.requests.ConnectionError("boom"),
                ),
            ]
            for item in patches:
                item.start()
            try:
                status = self.manager.start_install("7.7.1")
            finally:
                for item in reversed(patches):
                    item.stop()
        self.assertEqual(status["state"], "available")
        self.assertIn("verification", status["error"])
        self.assertFalse((root / "staging").exists())


class LifecycleTests(unittest.TestCase):
    """check -> start_install (real worker thread) -> staged ready."""

    def test_full_install_lifecycle(self):
        import hashlib
        import io

        buf = io.BytesIO()
        with zipfile.ZipFile(buf, "w") as bundle:
            bundle.writestr(
                "TikTokLiveRecorder-v7.7.2-win64/TikTokLiveRecorder.exe", b"exe"
            )
            bundle.writestr(
                "TikTokLiveRecorder-v7.7.2-win64/_internal/engine.dll", b"dll"
            )
        archive = buf.getvalue()
        digest = hashlib.sha256(archive).hexdigest()
        payload = _release_payload()
        payload["assets"][0]["size"] = len(archive)

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            manager = UpdateManager()
            patches = [
                patch.object(updater_mod, "UPDATE_DIR", root / "updates"),
                patch.object(
                    updater_mod, "PART_PATH", root / "updates" / "release.zip.part"
                ),
                patch.object(updater_mod, "STAGING_DIR", root / "staging"),
                patch.object(UpdateManager, "_broadcast"),
                patch.object(UpdateManager, "_save_last_check"),
                patch.object(UpdateManager, "_recordings_active", return_value=False),
                patch.object(sys, "frozen", True, create=True),
            ]
            for item in patches:
                item.start()
            try:
                responses = [
                    _Response(payload),
                    _StreamResponse(
                        f"{digest}  {ZIP_NAME}\n".encode("ascii"), CHECKSUM_URL
                    ),
                    _StreamResponse(archive, RELEASE_URL, stream=True),
                ]
                with patch.object(
                    updater_mod.requests, "get", side_effect=responses
                ) as get:
                    status = manager.check("7.7.1", force=True)
                    self.assertEqual(status["state"], "available")
                    started = manager.start_install("7.7.1")
                    self.assertEqual(started["state"], "downloading")
                    deadline = time.time() + 15
                    while time.time() < deadline:
                        if manager.status()["state"] in ("ready", "available", "error"):
                            break
                        time.sleep(0.05)
                    final = manager.status()
                    self.assertEqual(get.call_count, 3)
            finally:
                for item in reversed(patches):
                    item.stop()
            self.assertEqual(final["state"], "ready", final)
            staged = root / "staging" / "TikTokLiveRecorder-v7.7.2-win64"
            self.assertTrue((staged / "TikTokLiveRecorder.exe").is_file())
            self.assertTrue((staged / "_internal" / "engine.dll").is_file())
            self.assertFalse((root / "updates" / "release.zip.part").exists())


class StageTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.staging = Path(self.tmp.name) / "staging"
        self.addCleanup(self.tmp.cleanup)
        self._patch = patch.object(updater_mod, "STAGING_DIR", self.staging)
        self._patch.start()
        self.addCleanup(self._patch.stop)

    def _archive(self, name, entries):
        path = Path(self.tmp.name) / name
        with zipfile.ZipFile(path, "w") as bundle:
            for key, value in entries.items():
                bundle.writestr(key, value)
        return path

    def test_stages_versioned_package(self):
        root = "TikTokLiveRecorder-v7.7.2-win64"
        archive = self._archive("release.zip", {
            f"{root}/TikTokLiveRecorder.exe": b"exe",
            f"{root}/README.txt": b"readme",
            f"{root}/licenses/LICENSE.txt": b"license",
            f"{root}/_internal/engine.dll": b"dll",
        })
        package = UpdateManager._stage(archive)
        self.assertEqual(package, self.staging / root)
        self.assertTrue((package / "TikTokLiveRecorder.exe").is_file())
        self.assertTrue((package / "_internal" / "engine.dll").is_file())

    def test_stages_flat_archive_with_current_layout(self):
        archive = self._archive("release.zip", {
            "TikTokLiveRecorder.exe": b"exe",
            "README.txt": b"readme",
            "licenses/LICENSE.txt": b"license",
            "licenses/THIRD-PARTY-NOTICES.txt": b"notices",
            "_internal/engine.dll": b"dll",
        })
        package = UpdateManager._stage(archive)
        self.assertEqual(package, self.staging)
        self.assertTrue((package / "licenses" / "LICENSE.txt").is_file())

    def test_rejects_path_traversal(self):
        archive = self._archive("evil.zip", {"../outside.exe": b"bad"})
        with self.assertRaises(ValueError):
            UpdateManager._stage(archive)

    def test_rejects_archive_without_executable(self):
        archive = self._archive("empty.zip", {"readme.txt": b"hi"})
        with self.assertRaises(ValueError):
            UpdateManager._stage(archive)

    def test_rejects_unexpected_top_level_executable(self):
        root = "TikTokLiveRecorder-v7.7.2-win64"
        archive = self._archive("evil.zip", {
            f"{root}/TikTokLiveRecorder.exe": b"exe",
            "malware.exe": b"bad",
        })
        with self.assertRaises(ValueError):
            UpdateManager._stage(archive)

    def test_rejects_backslash_and_windows_path_tricks(self):
        root = "TikTokLiveRecorder-v7.7.2-win64"
        for evil in (
            f"{root}\\..\\..\\outside.exe",
            f"{root}/.. ./outside.exe",
            f"{root}/.. /outside.exe",
            f"{root}/TikTokLiveRecorder.exe:hidden",
            f"{root}/CON",
            f"{root}/_internal/NUL",
            f"{root}/sub./TikTokLiveRecorder.exe",
        ):
            archive = self._archive("evil.zip", {
                evil: b"bad",
                f"{root}/TikTokLiveRecorder.exe": b"exe",
            })
            with self.assertRaises(ValueError, msg=evil):
                UpdateManager._stage(archive)
            self.assertFalse(self.staging.exists(), evil)

    def test_rejects_absolute_and_unc_paths(self):
        for evil in ("/tmp/evil.exe", "C:/evil.exe", "C:evil.exe", "\\\\server\\share\\evil.exe"):
            archive = self._archive("evil.zip", {
                evil: b"bad",
                "TikTokLiveRecorder.exe": b"exe",
            })
            with self.assertRaises(ValueError, msg=evil):
                UpdateManager._stage(archive)

    def test_rejects_symlink_entry(self):
        root = "TikTokLiveRecorder-v7.7.2-win64"
        path = Path(self.tmp.name) / "link.zip"
        with zipfile.ZipFile(path, "w") as bundle:
            bundle.writestr(f"{root}/TikTokLiveRecorder.exe", b"exe")
            info = zipfile.ZipInfo(f"{root}/link")
            info.create_system = 3
            info.external_attr = 0o120777 << 16
            bundle.writestr(info, "/etc/passwd")
        with self.assertRaises(ValueError):
            UpdateManager._stage(path)

    def test_rejects_duplicate_entries(self):
        path = Path(self.tmp.name) / "dup.zip"
        with warnings.catch_warnings():
            warnings.simplefilter("ignore")
            with zipfile.ZipFile(path, "w") as bundle:
                bundle.writestr("TikTokLiveRecorder.exe", b"first")
                bundle.writestr("TikTokLiveRecorder.exe", b"second")
        with self.assertRaises(ValueError):
            UpdateManager._stage(path)

    def test_rejects_mixed_or_multiple_package_roots(self):
        root = "TikTokLiveRecorder-v7.7.2-win64"
        archive = self._archive("mixed.zip", {
            f"{root}/README.txt": b"readme",
            "TikTokLiveRecorder.exe": b"exe",
        })
        with self.assertRaises(ValueError):
            UpdateManager._stage(archive)
        self.assertFalse(self.staging.exists())

        archive = self._archive("mixed.zip", {
            f"{root}/TikTokLiveRecorder.exe": b"exe",
            "TikTokLiveRecorder-v9.9.9-win64/README.txt": b"readme",
        })
        with self.assertRaises(ValueError):
            UpdateManager._stage(archive)

        archive = self._archive("mixed.zip", {
            root: b"not a folder",
            "TikTokLiveRecorder.exe": b"exe",
        })
        with self.assertRaises(ValueError):
            UpdateManager._stage(archive)

    def test_rejects_encrypted_entry(self):
        path = Path(self.tmp.name) / "enc.zip"
        with zipfile.ZipFile(path, "w") as bundle:
            bundle.writestr("TikTokLiveRecorder.exe", b"exe")
        raw = bytearray(path.read_bytes())
        idx = raw.find(b"PK\x01\x02")
        self.assertGreater(idx, 0)
        raw[idx + 8] |= 0x01  # general-purpose flag bit 0: encrypted
        path.write_bytes(bytes(raw))
        with self.assertRaises(ValueError):
            UpdateManager._stage(path)

    def test_rejects_non_zip_and_oversized_archives(self):
        path = Path(self.tmp.name) / "junk.zip"
        path.write_bytes(b"this is not a zip file")
        with self.assertRaises(ValueError):
            UpdateManager._stage(path)
        self.assertFalse(self.staging.exists())

    def test_extraction_limits_are_enforced_before_writing(self):
        archive = self._archive("big.zip", {
            "TikTokLiveRecorder.exe": b"exe",
            "_internal/big.bin": b"0" * 5000,
        })
        with patch.object(updater_mod, "MAX_UNCOMPRESSED_BYTES", 1024):
            with self.assertRaises(ValueError):
                UpdateManager._stage(archive)
        self.assertFalse(self.staging.exists())

        archive = self._archive("many.zip", {
            "TikTokLiveRecorder.exe": b"exe",
            "_internal/a.txt": b"a",
            "_internal/b.txt": b"b",
        })
        with patch.object(updater_mod, "MAX_ENTRIES", 2):
            with self.assertRaises(ValueError):
                UpdateManager._stage(archive)
        self.assertFalse(self.staging.exists())

    def test_stage_replaces_stale_staging_file(self):
        self.staging.write_bytes(b"stale")
        root = "TikTokLiveRecorder-v7.7.2-win64"
        archive = self._archive("release.zip", {
            f"{root}/TikTokLiveRecorder.exe": b"exe",
        })
        package = UpdateManager._stage(archive)
        self.assertEqual(package, self.staging / root)

    def test_failed_stage_leaves_no_partial_tree(self):
        # Valid entry shapes, but no application: extraction happens before
        # the exe check, so the tree must be cleaned up on the way out.
        archive = self._archive("noapp.zip", {
            "_internal/TikTokLiveRecorder.exe": b"exe",
        })
        with self.assertRaises(ValueError):
            UpdateManager._stage(archive)
        self.assertFalse(self.staging.exists())

    def test_batch_helper_waits_copies_and_relaunches(self):
        target = Path(self.tmp.name) / "app"
        package = self.staging / "TikTokLiveRecorder-v7.7.2-win64"
        script = UpdateManager._batch_script(target, package, target / "app.exe", 4242)
        self.assertIn("tasklist", script)
        self.assertIn("robocopy", script)
        self.assertIn("start", script)
        self.assertIn("4242", script)
        self.assertIn(str(target), script)


class RestartTests(unittest.TestCase):
    def setUp(self):
        self.manager = UpdateManager()
        patches = [
            patch.object(UpdateManager, "_broadcast"),
            patch.object(UpdateManager, "_save_last_check"),
            patch.object(UpdateManager, "_recordings_active", return_value=False),
        ]
        for item in patches:
            item.start()
            self.addCleanup(item.stop)

    def test_restart_requires_ready_state(self):
        status = self.manager.request_restart()
        self.assertEqual(status["state"], "idle")

    def test_restart_requires_staged_package(self):
        with self.manager._lock:
            self.manager._status["state"] = "ready"
        self.manager._package = None
        status = self.manager.request_restart()
        self.assertEqual(status["state"], "error")
        self.assertIn("missing", status["error"])

    def test_restart_refused_while_recording(self):
        with patch.object(UpdateManager, "_recordings_active", return_value=True):
            with tempfile.TemporaryDirectory() as tmp:
                package = Path(tmp) / "pkg"
                package.mkdir()
                with self.manager._lock:
                    self.manager._status["state"] = "ready"
                self.manager._package = package
                status = self.manager.request_restart()
        self.assertEqual(status["state"], "ready")
        self.assertIn("recording", status["error"])

    def _arm_ready(self, root: Path):
        staging = root / "staging"
        package = staging / "TikTokLiveRecorder-v7.7.2-win64"
        package.mkdir(parents=True)
        target = root / "app"
        target.mkdir()
        (target / "TikTokLiveRecorder.exe").write_bytes(b"old")
        with self.manager._lock:
            self.manager._status["state"] = "ready"
        self.manager._package = package
        return staging, package, target

    def test_restart_success_path(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            staging, package, target = self._arm_ready(root)
            popen = MagicMock()
            timer_cls = MagicMock()
            patches = [
                patch.object(updater_mod, "STAGING_DIR", staging),
                patch.object(updater_mod, "BATCH_PATH", root / "apply-update.bat"),
                patch.object(updater_mod, "UPDATE_DIR", root / "updates"),
                patch.object(state_mod.STATE, "save"),
                patch.object(updater_mod.subprocess, "Popen", popen),
                patch.object(updater_mod.threading, "Timer", timer_cls),
                patch.object(
                    sys, "executable", str(target / "TikTokLiveRecorder.exe")
                ),
            ]
            for item in patches:
                item.start()
            try:
                status = self.manager.request_restart()
                batch = (root / "apply-update.bat").read_text(encoding="utf-8")
            finally:
                for item in reversed(patches):
                    item.stop()
        self.assertEqual(status["state"], "restarting")
        popen.assert_called_once()
        cmd = popen.call_args.args[0]
        self.assertEqual(cmd[:2], ["cmd", "/c"])
        self.assertTrue(cmd[2].endswith("apply-update.bat"))
        # request_restart resolves sys.executable, which canonicalizes 8.3
        # short names (e.g. RUNNER~1 -> runneradmin on CI runners).
        self.assertIn(str(target.resolve()), batch)
        self.assertIn(str(package), batch)
        self.assertIn(f"PID={os.getpid()}", batch)
        timer_cls.assert_called_once()
        self.assertEqual(timer_cls.call_args.args[0], 2.0)
        timer_cls.return_value.start.assert_called_once()
        # DETACHED_PROCESS (0x8) hangs the helper's tasklist wait loop.
        flags = popen.call_args.kwargs["creationflags"]
        self.assertEqual(flags, updater_mod._HELPER_CREATION_FLAGS)
        self.assertFalse(flags & 0x00000008)

    def test_restart_helper_failure_stays_ready_for_retry(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            staging, package, target = self._arm_ready(root)
            popen = MagicMock(side_effect=[OSError("no cmd"), MagicMock()])
            patches = [
                patch.object(updater_mod, "STAGING_DIR", staging),
                patch.object(updater_mod, "BATCH_PATH", root / "apply-update.bat"),
                patch.object(updater_mod, "UPDATE_DIR", root / "updates"),
                patch.object(state_mod.STATE, "save"),
                patch.object(updater_mod.subprocess, "Popen", popen),
                patch.object(updater_mod.threading, "Timer"),
                patch.object(
                    sys, "executable", str(target / "TikTokLiveRecorder.exe")
                ),
            ]
            for item in patches:
                item.start()
            try:
                first = self.manager.request_restart()
                self.assertEqual(first["state"], "ready")
                self.assertIn("Could not start", first["error"])
                self.assertFalse(self.manager._restarting)
                second = self.manager.request_restart()
            finally:
                for item in reversed(patches):
                    item.stop()
        self.assertEqual(second["state"], "restarting")
        self.assertEqual(popen.call_count, 2)

    def test_restart_rejects_package_outside_staging(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            staging = root / "staging"
            staging.mkdir()
            outside = root / "elsewhere" / "pkg"
            outside.mkdir(parents=True)
            with self.manager._lock:
                self.manager._status["state"] = "ready"
            self.manager._package = outside
            with patch.object(updater_mod, "STAGING_DIR", staging):
                with patch.object(updater_mod.subprocess, "Popen") as popen:
                    status = self.manager.request_restart()
            popen.assert_not_called()
        self.assertEqual(status["state"], "error")
        self.assertIn("missing", status["error"])
        self.assertFalse(self.manager._restarting)

    def test_batch_script_escapes_percent_and_handles_unicode(self):
        target = Path(r"C:\Users\100%Cool\App")
        exe = target / "TikTokLiveRecorder.exe"
        script = UpdateManager._batch_script(target, Path(r"C:\pkg"), exe, 99)
        self.assertIn(r'set "TARGET=C:\Users\100%%Cool\App"', script)
        self.assertIn("chcp 65001", script)
        self.assertIn("/IS", script)
        self.assertIn('"%~dp0updater.log"', script)

    @unittest.skipUnless(os.name == "nt", "batch helper is Windows-only")
    def test_batch_helper_actually_copies_after_pid_exits(self):
        # End-to-end on a real cmd: same-size/same-timestamp OLD vs NEW proves
        # robocopy /IS force-overwrites, and the wait loop must not copy
        # anything while the target PID is still alive.
        # Launch exactly as request_restart does; with DETACHED_PROCESS the
        # helper's tasklist wait hangs forever and this test times out.
        flags = updater_mod._HELPER_CREATION_FLAGS
        with tempfile.TemporaryDirectory() as td:
            # Non-ASCII + '%' + spaces in every path the batch embeds: this
            # exercises both the %% escaping and the UTF-8 chcp handling.
            root = Path(td) / "José 100% dir"
            target = root / "install"
            package = root / "staging" / "TikTokLiveRecorder-v7.7.2-win64"
            package.mkdir(parents=True)
            target.mkdir()
            (target / "TikTokLiveRecorder.exe").write_bytes(b"OLD")
            (package / "TikTokLiveRecorder.exe").write_bytes(b"NEW")
            (package / "_internal").mkdir()
            (package / "_internal" / "engine.dll").write_bytes(b"dll-bytes")
            sleeper = subprocess.Popen(
                [sys.executable, "-c", "import time; time.sleep(60)"]
            )
            proc = None
            try:
                batch_path = root / "apply-update.bat"
                batch_path.write_text(
                    UpdateManager._batch_script(
                        target, package, target / "TikTokLiveRecorder.exe", sleeper.pid
                    ),
                    encoding="utf-8",
                )
                proc = subprocess.Popen(
                    ["cmd", "/c", str(batch_path)], creationflags=flags
                )
                time.sleep(2.0)
                self.assertEqual(
                    (target / "TikTokLiveRecorder.exe").read_bytes(), b"OLD"
                )
                sleeper.kill()
                sleeper.wait(timeout=5)
                proc.wait(timeout=30)
                self.assertEqual(
                    (target / "TikTokLiveRecorder.exe").read_bytes(), b"NEW"
                )
                self.assertEqual(
                    (target / "_internal" / "engine.dll").read_bytes(), b"dll-bytes"
                )
                self.assertFalse(batch_path.exists())
                self.assertTrue((root / "updater.log").exists())
            finally:
                if sleeper.poll() is None:
                    sleeper.kill()
                if proc is not None and proc.poll() is None:
                    proc.kill()


def _request(port, method, target, body=None, headers=None):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    conn.request(method, target, body=body, headers=headers or {})
    res = conn.getresponse()
    payload = res.read()
    conn.close()
    return res.status, json.loads(payload or b"{}")


class UpdateApiTests(unittest.TestCase):
    def setUp(self):
        self.fake = MagicMock()
        self.fake.status.return_value = {"state": "idle", "available": False}
        self.fake.start_check.return_value = {"state": "checking"}
        self.fake.start_install.return_value = {"state": "downloading"}
        self.fake.request_restart.return_value = {"state": "restarting"}
        self._patch = patch.object(server_mod, "UPDATER", self.fake)
        self._patch.start()
        self.addCleanup(self._patch.stop)
        self.httpd, self.port = server_mod.serve_background("127.0.0.1", 0)
        # Cleanups run in reverse: shut down the serve loop before closing the socket.
        self.addCleanup(self.httpd.server_close)
        self.addCleanup(self.httpd.shutdown)

    def test_status_and_bootstrap(self):
        code, data = _request(self.port, "GET", "/api/update/status")
        self.assertEqual(code, 200)
        self.assertEqual(data["update"]["state"], "idle")
        code, data = _request(self.port, "GET", "/api/bootstrap")
        self.assertEqual(code, 200)
        self.assertIn("update", data)

    def test_check_endpoint(self):
        code, data = _request(
            self.port, "POST", "/api/update/check", body="{}",
            headers={"Content-Type": "application/json"},
        )
        self.assertEqual(code, 200)
        self.assertEqual(data["update"]["state"], "checking")
        self.fake.start_check.assert_called_once_with(server_mod.VERSION, force=True)

    def test_install_endpoint(self):
        code, data = _request(
            self.port, "POST", "/api/update/install", body="{}",
            headers={"Content-Type": "application/json"},
        )
        self.assertEqual(code, 200)
        self.assertEqual(data["update"]["state"], "downloading")
        self.fake.start_install.assert_called_once_with(server_mod.VERSION)

    def test_restart_endpoint(self):
        code, data = _request(
            self.port, "POST", "/api/update/restart", body="{}",
            headers={"Content-Type": "application/json"},
        )
        self.assertEqual(code, 200)
        self.assertEqual(data["update"]["state"], "restarting")
        self.fake.request_restart.assert_called_once_with()

    def test_install_and_restart_require_json_post(self):
        # The mutating updater endpoints inherit the server's POST guard:
        # a cross-origin text/plain POST is refused before dispatch, and a
        # plain GET cannot trigger an install at all.
        code, _ = _request(
            self.port, "POST", "/api/update/install", body="{}",
            headers={"Content-Type": "text/plain"},
        )
        self.assertEqual(code, 415)
        self.fake.start_install.assert_not_called()
        code, _ = _request(self.port, "GET", "/api/update/install")
        self.assertEqual(code, 404)
        self.fake.start_install.assert_not_called()


class UpdateUiTests(unittest.TestCase):
    def setUp(self):
        web = Path(server_mod.WEB_DIR)
        self.index = (web / "index.html").read_text(encoding="utf-8")
        self.script = (web / "app.js").read_text(encoding="utf-8")
        self.css = (web / "styles.css").read_text(encoding="utf-8")

    def test_banner_hooks_exist(self):
        for marker in (
            'id="updateBanner"', 'id="updateTitle"', 'id="updateDetail"',
            'id="updateInstallBtn"', 'id="updateRestartBtn"',
            'id="updateProgressBar"', 'id="updateOpenBtn"',
            'id="updateDismissBtn"', 'target="_blank"', 'rel="noopener"',
        ):
            self.assertIn(marker, self.index)

    def test_settings_toggle_exists(self):
        self.assertIn('id="setUpdateCheck"', self.index)
        self.assertIn('id="checkUpdateBtn"', self.index)
        self.assertIn("update_check_enabled:", self.script)

    def test_script_handles_update_events(self):
        for marker in (
            "function applyUpdateStatus", 'case "update_status"',
            'case "update_available"', 'case "update_ready"',
            "/api/update/install", "/api/update/restart",
            "/api/update/check", "New update:",
        ):
            self.assertIn(marker, self.script)

    def test_problem_states_stay_visible_with_feedback(self):
        # "unavailable" (e.g. no published checksum) must not be hidden by the
        # banner's available-flag gate, a manual check must get feedback, and
        # server-supplied error text must reach the banner in the available
        # and ready branches (recording-block / retryable-failure paths).
        for marker in (
            "showForProblem", "You're up to date",
            "update.error || (update.can_install",
        ):
            self.assertIn(marker, self.script)

    def test_banner_styles_exist(self):
        self.assertIn(".update-banner", self.css)
        self.assertIn(".update-banner[hidden]", self.css)
        self.assertIn(".update-progress-bar", self.css)


if __name__ == "__main__":
    unittest.main()
