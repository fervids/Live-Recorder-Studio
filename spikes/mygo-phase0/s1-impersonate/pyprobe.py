"""S1 baseline: how do plain requests / curl_cffi impersonation fare vs TikTok?

Uses the repo's own BrowserProfile (Chrome 136 coherence rules) so the Go
probe has an authentic target to match. Cookie values are never printed.
"""
import argparse
import glob
import json
import os
import sys

REPO = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", ".."))
sys.path.insert(0, os.path.join(REPO, "src"))

MARKERS = ["captcha", "please wait a moment", "challenge", "sigi_state",
           "__universal_data_for_rehydration__", "webapp.user-detail",
           "status_code", "secsdk"]


def load_cookies(path):
    if path == "biggest":
        cands = glob.glob(os.path.expandvars(r"%LOCALAPPDATA%\TikTokLiveRecorder\cookies-*.json"))
        best = None
        for p in cands:
            d = json.load(open(p, encoding="utf-8"))
            c = d.get("cookies") or {}
            if best is None or len(c) > len(best[1]):
                best = (p, c)
        return best
    if not path:
        return None
    d = json.load(open(path, encoding="utf-8"))
    return path, (d.get("cookies") or d)


def probe(client_name, get, url, headers, cookies):
    h = dict(headers)
    if cookies:
        h["Cookie"] = "; ".join(f"{k}={v}" for k, v in cookies.items())
    try:
        r = get(url, headers=h, timeout=30)
        body = r.content
        low = body[:200000].lower().decode("utf-8", "ignore")
        return {
            "client": client_name,
            "url": url,
            "status": r.status_code,
            "len": len(body),
            "content_type": r.headers.get("content-type", "")[:60],
            "markers": {m: (m in low) for m in MARKERS},
        }
    except Exception as e:  # noqa: BLE001 - spike probe records, never raises
        return {"client": client_name, "url": url, "error": f"{type(e).__name__}: {e}"[:200]}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--cookies", default="biggest", help="'biggest', a path, or 'none'")
    ap.add_argument("--tag", default="cookies" if True else "")
    args = ap.parse_args()

    from http_utils.fingerprint import BrowserProfile, KIND_NAV
    profile = BrowserProfile()
    nav_headers = profile.full_headers(KIND_NAV, url="https://www.tiktok.com/@tiktok")
    out_dir = os.path.dirname(os.path.abspath(__file__))
    json.dump(nav_headers, open(os.path.join(out_dir, "headers.json"), "w"), indent=1)

    cookies = None
    if args.cookies != "none":
        got = load_cookies(args.cookies)
        if got:
            cookies = got[1]
    print(f"profile: chrome{profile.version} impersonate={profile.impersonate_target()} "
          f"cookies={'yes(%d)' % len(cookies) if cookies else 'no'}")

    targets = [
        "https://www.tiktok.com/@tiktok",
        "https://webcast.tiktok.com/webcast/room/info/?aid=1988&room_id=0",
    ]
    results = []

    import requests
    results.append(probe("py-requests-plain", lambda u, headers, timeout: requests.get(u, headers=headers, timeout=timeout),
                         targets[0], {}, cookies))
    results.append(probe("py-requests-plain", lambda u, headers, timeout: requests.get(u, headers=headers, timeout=timeout),
                         targets[1], {}, cookies))

    from curl_cffi import requests as creq
    sess = creq.Session(impersonate=profile.impersonate_target())
    for t in targets:
        results.append(probe("py-curl_cffi", lambda u, headers, timeout: sess.get(u, headers=headers, timeout=timeout, impersonate=profile.impersonate_target()),
                             t, nav_headers, cookies))

    # Fingerprint echo of the curl_cffi client itself (no cookies ever).
    try:
        r = sess.get("https://tls.peet.ws/api/all", timeout=30, impersonate=profile.impersonate_target())
        d = r.json()
        fp = {}
        def walk(obj, prefix=""):
            if isinstance(obj, dict):
                for k, v in obj.items():
                    if any(s in k.lower() for s in ("ja3", "ja4", "http_version", "tls_version", "peet")) and not isinstance(v, (dict, list)):
                        fp[prefix + k] = str(v)[:220]
                    else:
                        walk(v, prefix + k + ".")
        walk(d)
        print("curl_cffi peet:", json.dumps(fp)[:500])
    except Exception as e:  # noqa: BLE001
        print("curl_cffi peet failed:", type(e).__name__, str(e)[:150])

    print(json.dumps(results, indent=1))


if __name__ == "__main__":
    main()
