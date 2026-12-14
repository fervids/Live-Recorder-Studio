"""One-request Windows-transport comparison for the S1a desktop probe.

Uses THIS repo's Python stack exactly as the Windows app does for
check_alive (TikTokRecorder.http_client = shared_client.req,
tiktok_api.py:326; KIND_XHR headers tiktok_api.py:1056-1061): one
curl_cffi-impersonated HttpClient session, one GET, no retries here.

Env (set by probe_prepare.py snippet, never printed):
  S1_COOKIE_FILE, S1_ROOM_IDS, S1_PROFILE_INDEX
Prints only HTTP status + alive count. Never prints cookie names/values,
file names, device ids, or room ids.
"""
from __future__ import annotations

import hashlib
import json
import os
import sys
from pathlib import Path

SPIKE_DIR = Path(__file__).resolve().parents[1]
REPO_ROOT = Path(__file__).resolve().parents[4]
sys.path.insert(0, str(REPO_ROOT / "src"))

from http_utils.fingerprint import KIND_XHR, BrowserProfile  # noqa: E402
from http_utils.http_client import HttpClient  # noqa: E402


def load_profile(path: str, index: int):
    value = json.loads(Path(path).read_text(encoding="utf-8"))
    if isinstance(value, dict) and isinstance(value.get("cookies"), dict):
        entries = [value]
    elif isinstance(value, list):
        entries = value
    else:
        entries = [{"cookies": value}]
    profiles = []
    for entry in entries:
        if not isinstance(entry, dict):
            continue
        cookies = entry.get("cookies", entry)
        if not isinstance(cookies, dict) or not cookies:
            continue
        cookies = {str(k): str(v) for k, v in cookies.items()}
        fingerprint = cookies.get("sessionid") or json.dumps(cookies, sort_keys=True)
        derived = str(int(hashlib.sha256(fingerprint.encode()).hexdigest()[:16], 16))
        device_id = str(entry.get("device_id") or derived)
        profiles.append((cookies, device_id))
    if not (0 <= index < len(profiles)):
        raise SystemExit(f"BLOCKED: profile index out of range (parsed={len(profiles)})")
    return profiles[index]


def main() -> int:
    cookie_file = os.environ.get("S1_COOKIE_FILE", "")
    room_ids = [r.strip() for r in os.environ.get("S1_ROOM_IDS", "").split(",") if r.strip()]
    index = int(os.environ.get("S1_PROFILE_INDEX", "0") or "0")
    if not cookie_file or not room_ids:
        print("BLOCKED: S1_COOKIE_FILE / S1_ROOM_IDS not set")
        return 2
    cookies, device_id = load_profile(cookie_file, index)
    profile = BrowserProfile(version="136", locale="en-US", impersonate="chrome136",
                             http2_enabled=True, tls_version="auto", device_id=device_id)
    client = HttpClient(profile=profile, cookies=cookies)
    try:
        region = "US"  # browser_identity region for en-US (tiktok_api.py:552-554)
        ids = ",".join(room_ids)
        url = (f"https://webcast.tiktok.com/webcast/room/check_alive/?aid=1988"
               f"&region={region}&room_ids={ids}&user_is_login=true")
        headers = client.headers_for(KIND_XHR, url=url)
        response = client.req.get(url, headers=headers, timeout=(10, 30))
        status = response.status_code
        alive = None
        if status == 200:
            try:
                entries = response.json().get("data") or []
                alive = sum(1 for e in entries if isinstance(e, dict) and e.get("alive"))
            except Exception:
                alive = None
        print(f"windows-transport check_alive: http={status} alive_count={alive} rooms={len(room_ids)}")
    finally:
        client.close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
