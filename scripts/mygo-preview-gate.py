"""Phase-3 preview gate: exercise /api/preview + /stream + /hls on the Go build.

Temp DB copy -> headless Go backend -> add/check user -> for q=0 (and q=1 if
present): GET /api/preview/<user>?q=N, then fetch the returned local URL:
  - flv mode: read up to 128 KiB, assert FLV magic, report first tag timestamps
  - hls mode: fetch playlist, assert asset URLs rewritten to /hls/.../asset,
    fetch the first asset, report status/bytes
Exit 0 = preview path works end-to-end. 2 = user not live.

    python -u scripts/mygo-preview-gate.py kaihsg2 [--keep]
"""
import argparse
import json
import os
import re
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def call(base, method, path, body=None, timeout=180):
    data = json.dumps(body).encode() if body is not None else None
    headers = {"Content-Type": "application/json"} if body is not None else {}
    req = urllib.request.Request(base + path, data=data, method=method, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.headers.get("Content-Type", ""), r.read()
    except urllib.error.HTTPError as e:
        try:
            return e.code, "", e.read()
        except Exception:
            return e.code, "", b""
    except Exception as e:  # noqa: BLE001
        return -1, "", f"ERR {type(e).__name__}: {e}".encode()


def j(payload):
    try:
        return json.loads(payload.decode("utf-8"))
    except Exception:
        return {}


def prepare_copy(src, dst, out_dir):
    if os.path.exists(dst):
        shutil.rmtree(dst)
    shutil.copytree(src, dst, ignore=shutil.ignore_patterns("*.log*", "runtime", "updates"))
    ts = os.path.join(dst, "telemetry_state.json")
    if os.path.exists(ts):
        os.unlink(ts)
    db = os.path.join(dst, "gui_state.sqlite3")
    conn = sqlite3.connect(db)
    for key, val in (("telemetry_enabled", "false"), ("update_check_enabled", "false"),
                     ("output_dir", json.dumps(out_dir)), ("auto_record", "false")):
        conn.execute("INSERT OR REPLACE INTO settings(key, value) VALUES (?, ?)", (key, val))
    conn.commit()
    conn.close()


def read_prefix(base, path, n=131072, timeout=60):
    req = urllib.request.Request(base + path)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.headers.get("Content-Type", ""), r.read(n)
    except urllib.error.HTTPError as e:
        return e.code, "", e.read()[:512]
    except Exception as e:  # noqa: BLE001
        return -1, "", str(e).encode()


def flv_timestamps(data, max_tags=6):
    """Parse tag timestamps from an FLV prefix (header 9 + prevsize 4)."""
    if len(data) < 13 or data[:3] != b"FLV":
        return []
    pos = 13
    out = []
    while pos + 11 <= len(data) and len(out) < max_tags:
        ttype = data[pos]
        size = (data[pos + 1] << 16) | (data[pos + 2] << 8) | data[pos + 3]
        ts = (data[pos + 4] << 16) | (data[pos + 5] << 8) | data[pos + 6] | (data[pos + 7] << 24)
        out.append((ttype, ts))
        pos += 11 + size + 4
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("username")
    ap.add_argument("--go-exe", default=os.path.join(REPO, "tlr-phase1.exe"))
    ap.add_argument("--source-data", default=os.path.expandvars(r"%LOCALAPPDATA%\TikTokLiveRecorder"))
    ap.add_argument("--keep", action="store_true")
    ap.add_argument("--wait", type=int, default=0, help="seconds to poll for the user to go live")
    args = ap.parse_args()
    user = args.username.lstrip("@")

    tmp = tempfile.mkdtemp(prefix="tlr-previewgate-")
    data_dir = os.path.join(tmp, "data")
    out_dir = os.path.join(tmp, "recordings")
    os.makedirs(out_dir, exist_ok=True)
    prepare_copy(args.source_data, data_dir, out_dir)
    print("workdir:", tmp, flush=True)

    env = dict(os.environ, TIKTOK_RECORDER_DATA_DIR=data_dir, TLR_HEADLESS="1",
               TLR_APP_ROOT=REPO, TLR_TELEMETRY="0")
    go_log_path = os.path.join(tmp, "go.log")
    go_log = open(go_log_path, "w")
    proc = subprocess.Popen([args.go_exe], stdout=go_log, stderr=subprocess.STDOUT,
                            env=env, text=True, cwd=REPO)
    base = None
    ok = False
    try:
        deadline = time.time() + 30
        while time.time() < deadline and base is None:
            time.sleep(0.3)
            try:
                content = open(go_log_path).read()
            except OSError:
                content = ""
            m = re.search(r"http://127\.0\.0\.1:\d+/", content)
            if m:
                base = m.group(0).rstrip("/")
        if not base:
            print("FAIL: go server did not start")
            return 1
        print("go backend:", base, flush=True)

        call(base, "POST", "/api/accounts", {"username": user})
        # Wait for add-triggered background check to land.
        t0 = time.time()
        while time.time() - t0 < 150:
            _, _, payload = call(base, "GET", "/api/accounts")
            mine = [a for a in (j(payload).get("accounts") or []) if a.get("username") == user]
            if mine and mine[0].get("last_checked"):
                print(f"bg check: live={mine[0].get('live')} room={mine[0].get('room_id')} "
                      f"error={mine[0].get('error')!r} streams={len(mine[0].get('streams') or [])}", flush=True)
                break
            time.sleep(2)
        deadline_wait = time.time() + args.wait
        while True:
            _, _, payload = call(base, "POST", f"/api/accounts/{user}/check", {})
            acc = j(payload).get("account") or {}
            print(f"check: live={acc.get('live')} viewers={acc.get('viewers')} streams={len(acc.get('streams') or [])} "
                  f"error={acc.get('error')!r}", flush=True)
            if acc.get("live"):
                break
            if time.time() >= deadline_wait:
                print("GATE PENDING: user is not live")
                return 2
            print(f"not live; polling again in 45s (budget until {time.strftime('%H:%M:%S', time.localtime(deadline_wait))})", flush=True)
            time.sleep(45)

        for q in (0, 1):
            code, _, payload = call(base, "GET", f"/api/preview/{user}?q={q}")
            prev = j(payload)
            print(f"preview q={q}: HTTP {code} mode={prev.get('mode')} quality={prev.get('quality')!r} "
                  f"qualities={prev.get('qualities')} url={prev.get('url')}", flush=True)
            if code != 200:
                continue
            mode = prev.get("mode")
            local_url = prev.get("url") or ""
            if mode == "flv":
                status, ctype, data = read_prefix(base, local_url)
                tags = flv_timestamps(data)
                print(f"  /stream fetch: HTTP {status} ctype={ctype} bytes={len(data)} "
                      f"FLV={data[:3] == b'FLV'} tags={tags}", flush=True)
                if status == 200 and data[:3] == b"FLV" and tags:
                    ok = True
            elif mode == "hls":
                status, ctype, data = read_prefix(base, local_url, n=65536)
                text = data.decode("utf-8", "ignore")
                assets = re.findall(r"/hls/[^\"'\s]+/asset\?[^\"'\s]+", text)
                print(f"  playlist: HTTP {status} ctype={ctype} bytes={len(data)} "
                      f"rewritten_assets={len(assets)}", flush=True)
                if assets:
                    astatus, actype, adata = read_prefix(base, assets[0], n=4096)
                    print(f"  first asset: HTTP {astatus} ctype={actype} bytes={len(adata)}", flush=True)
                    ok = astatus == 200 and len(adata) > 0
            if q == 0 and not prev.get("qualities"):
                break
        print("GATE PASS" if ok else "GATE FAIL")
        return 0 if ok else 1
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except Exception:
            proc.kill()
        try:
            go_log.close()
            print("--- go.log (tail) ---")
            for line in open(go_log_path).read().splitlines()[-20:]:
                print("go:", line)
        except Exception:
            pass
        if args.keep:
            print("kept:", tmp)
        else:
            shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
