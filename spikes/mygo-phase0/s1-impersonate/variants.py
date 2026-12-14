"""S1 attribution: webcast endpoint, one factor at a time (no cookies)."""
import os
import sys
import time

REPO = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", ".."))
sys.path.insert(0, os.path.join(REPO, "src"))

from http_utils.fingerprint import BrowserProfile, KIND_NAV  # noqa: E402

URL = "https://webcast.tiktok.com/webcast/room/info/?aid=1988&room_id=0"
profile = BrowserProfile()
nav = profile.full_headers(KIND_NAV, url="https://www.tiktok.com/@tiktok")
ua_only = {"User-Agent": profile.user_agent()}


def brief(r):
    return f"{r.status_code} len={len(r.content)} ct={r.headers.get('content-type','')[:30]} sc={'status_code' in r.content[:2000].decode('utf-8','ignore')}"


import requests  # noqa: E402
for label, hdrs in [("py-plain/no-headers", {}), ("py-plain/UA-only", ua_only), ("py-plain/full-profile", nav)]:
    for i in range(2):
        try:
            print(label, i, brief(requests.get(URL, headers=hdrs, timeout=30)))
        except Exception as e:  # noqa: BLE001
            print(label, i, "ERR", type(e).__name__, str(e)[:120])
        time.sleep(1)

from curl_cffi import requests as creq  # noqa: E402
sess = creq.Session(impersonate=profile.impersonate_target())
for label, hdrs in [("py-curl/no-headers", {}), ("py-curl/full-profile", nav)]:
    for i in range(2):
        try:
            print(label, i, brief(sess.get(URL, headers=hdrs, timeout=30, impersonate=profile.impersonate_target())))
        except Exception as e:  # noqa: BLE001
            print(label, i, "ERR", type(e).__name__, str(e)[:120])
        time.sleep(1)
