"""Check one TikTok user through the Go backend (temp DB copy).

    python scripts/mygo-check-user.py kaihsg2 [--record 15]

Adds the account if needed, runs a live check, prints the public account
(streams redacted to a count). With --record N, records N seconds and
ffprobe-reports the resulting MP4.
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
            return r.status, json.loads(r.read().decode("utf-8"))
    except urllib.error.HTTPError as e:
        try:
            return e.code, json.loads(e.read().decode("utf-8"))
        except Exception:
            return e.code, {}
    except Exception as e:  # noqa: BLE001
        return -1, {"error": f"{type(e).__name__}: {e}"[:300]}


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


def probe_duration(path):
    try:
        out = subprocess.run(["ffprobe", "-v", "error", "-show_entries", "format=duration",
                              "-of", "csv=p=0", path], capture_output=True, text=True, timeout=30)
        if out.returncode == 0:
            return float(out.stdout.strip())
    except Exception:
        pass
    return None


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("username")
    ap.add_argument("--go-exe", default=os.path.join(REPO, "tlr-phase1.exe"))
    ap.add_argument("--source-data", default=os.path.expandvars(r"%LOCALAPPDATA%\TikTokLiveRecorder"))
    ap.add_argument("--record", type=int, default=0, help="record this many seconds if live")
    ap.add_argument("--keep", action="store_true")
    args = ap.parse_args()
    user = args.username.lstrip("@")

    tmp = tempfile.mkdtemp(prefix="tlr-checkuser-")
    data_dir = os.path.join(tmp, "data")
    out_dir = os.path.join(tmp, "recordings")
    os.makedirs(out_dir, exist_ok=True)
    prepare_copy(args.source_data, data_dir, out_dir)
    print("workdir:", tmp)

    env = dict(os.environ, TIKTOK_RECORDER_DATA_DIR=data_dir, TLR_HEADLESS="1",
               TLR_APP_ROOT=REPO, TLR_TELEMETRY="0")
    go_log_path = os.path.join(tmp, "go.log")
    go_log = open(go_log_path, "w")
    proc = subprocess.Popen([args.go_exe], stdout=go_log, stderr=subprocess.STDOUT,
                            env=env, text=True, cwd=REPO)
    base = None
    try:
        deadline = time.time() + 30
        while time.time() < deadline and base is None:
            time.sleep(0.3)
            try:
                with open(go_log_path) as f:
                    content = f.read()
            except OSError:
                content = ""
            m = re.search(r"http://127\.0\.0\.1:\d+/", content)
            if m:
                base = m.group(0).rstrip("/")
        if not base:
            print("FAIL: go server did not start")
            return 1
        print("go backend:", base)

        code, res = call(base, "POST", f"/api/accounts", {"username": user})
        print("add:", code, (res.get("account") or {}).get("username"), (res or {}).get("error"))

        # The add spawns a background check; wait for it to land
        # (last_checked advances) before the explicit check below.
        t0 = time.time()
        while time.time() - t0 < 120:
            _, lst = call(base, "GET", "/api/accounts")
            mine = [a for a in (lst.get("accounts") or []) if a.get("username") == user]
            if mine and mine[0].get("last_checked"):
                print(f"background check landed after {time.time()-t0:.1f}s: "
                      f"live={mine[0].get('live')} room={mine[0].get('room_id')} error={mine[0].get('error')!r}")
                break
            time.sleep(2)
        else:
            print("background check did not land within 120s (continuing to explicit check)")

        t0 = time.time()
        code, res = call(base, "POST", f"/api/accounts/{user}/check", {}, timeout=300)
        acc = res.get("account") or {}
        print(f"check ({time.time()-t0:.1f}s): live={acc.get('live')} viewers={acc.get('viewers')} "
              f"title={acc.get('title')!r} nickname={acc.get('nickname')!r} room={acc.get('room_id')} "
              f"streams={len(acc.get('streams') or [])} error={acc.get('error')!r} "
              f"avatar={'yes' if acc.get('avatar_cached') else ('url' if acc.get('avatar') else 'no')}")

        if args.record and acc.get("live"):
            print(f"recording {args.record}s…")
            code, res = call(base, "POST", f"/api/accounts/{user}/record", {})
            print("record:", code, (res or {}).get("error"))
            time.sleep(args.record)
            code, res = call(base, "POST", f"/api/accounts/{user}/stop", {})
            print("stop:", code)
            for _ in range(40):
                _, boot = call(base, "GET", "/api/bootstrap")
                mine = [a for a in boot.get("accounts", []) if a.get("username") == user]
                if mine and mine[0].get("job_status") in ("done", "stopped", "error") and not mine[0].get("recording"):
                    print("final job_status:", mine[0].get("job_status"))
                    break
                time.sleep(3)
            mp4s = []
            for root, _d, files in os.walk(out_dir):
                for f in files:
                    if f.endswith(".mp4"):
                        mp4s.append(os.path.join(root, f))
            if mp4s:
                mp4 = max(mp4s, key=os.path.getmtime)
                print(f"MP4: {mp4} size={os.path.getsize(mp4)} duration={probe_duration(mp4)}")
            else:
                print("no MP4 produced under", out_dir)
                _, boot = call(base, "GET", "/api/logs")
                for e in (boot.get("logs") or [])[-12:]:
                    print("log:", e.get("level"), e.get("message"))
        return 0
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except Exception:
            proc.kill()
        try:
            go_log.close()
            with open(go_log_path) as f:
                tail = f.read().splitlines()[-25:]
            print("--- go.log (tail) ---")
            for line in tail:
                print("go:", line)
        except Exception:
            pass
        if args.keep:
            print("kept:", tmp)
        else:
            shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
