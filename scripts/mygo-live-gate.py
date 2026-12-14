"""Phase-2 live gate: record a real TikTok live with the Go build.

Checks the tracked accounts through the Go backend; for the first live one,
records ~15 s via the API, stops, and ffprobe-compares the resulting MP4.
If nobody is live it polls for --wait seconds (default 0 = single pass) and
reports GATE PENDING (exit 2). On success prints the MP4 path/duration.

    python scripts/mygo-live-gate.py [--go-exe tlr-phase1.exe] [--wait 600] [--seconds 15]

Uses a temp copy of the app-data DB (settings untouched in the real one);
recordings land in the copied output_dir override (a temp folder).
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


def call(base, method, path, body=None, timeout=120):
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
        return -1, {"error": f"{type(e).__name__}: {e}"[:200]}


def probe_duration(path):
    for tool in ("ffprobe",):
        try:
            out = subprocess.run(
                [tool, "-v", "error", "-show_entries", "format=duration",
                 "-of", "csv=p=0", path],
                capture_output=True, text=True, timeout=30)
            if out.returncode == 0:
                return float(out.stdout.strip())
        except Exception:
            continue
    return None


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


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go-exe", default=os.path.join(REPO, "tlr-phase1.exe"))
    ap.add_argument("--source-data", default=os.path.expandvars(r"%LOCALAPPDATA%\TikTokLiveRecorder"))
    ap.add_argument("--wait", type=int, default=0, help="seconds to poll for a live creator")
    ap.add_argument("--seconds", type=int, default=15, help="recording length before stop")
    ap.add_argument("--keep", action="store_true")
    args = ap.parse_args()

    tmp = tempfile.mkdtemp(prefix="tlr-livegate-")
    data_dir = os.path.join(tmp, "data")
    out_dir = os.path.join(tmp, "recordings")
    os.makedirs(out_dir, exist_ok=True)
    prepare_copy(args.source_data, data_dir, out_dir)
    print("workdir:", tmp)

    env = dict(os.environ, TIKTOK_RECORDER_DATA_DIR=data_dir, TLR_HEADLESS="1",
               TLR_APP_ROOT=REPO, TLR_TELEMETRY="0")
    proc = subprocess.Popen([args.go_exe], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                            env=env, text=True, cwd=REPO)
    base = None
    deadline = time.time() + 30
    try:
        while time.time() < deadline and base is None:
            line = proc.stdout.readline()
            if not line:
                break
            m = re.search(r"http://127\.0\.0\.1:\d+/", line)
            if m:
                base = m.group(0).rstrip("/")

        if not base:
            print("FAIL: go server did not start")
            return 1
        print("go backend:", base)

        _, boot = call(base, "GET", "/api/bootstrap")
        accounts = boot.get("accounts", [])
        print(f"tracked accounts: {[a.get('username') for a in accounts]}")

        target = None
        t_end = time.time() + args.wait
        while target is None:
            for acc in accounts:
                name = acc.get("username")
                code, res = call(base, "POST", f"/api/accounts/{name}/check", {})
                checked = (res or {}).get("account") or {}
                print(f"check @{name}: live={checked.get('live')} error={checked.get('error')!r} room={checked.get('room_id')}")
                if checked.get("live"):
                    target = name
                    break
            if target is None:
                if time.time() >= t_end:
                    print("GATE PENDING: no tracked creator is live right now.")
                    print("Re-run this script when one goes live (or --wait 1800 to poll).")
                    return 2
                print(f"none live; polling again in 30s (wait budget until {time.strftime('%H:%M:%S', time.localtime(t_end))})")
                time.sleep(30)

        print(f"LIVE: @{target} — recording {args.seconds}s via Go backend…")
        code, res = call(base, "POST", f"/api/accounts/{target}/record", {})
        print("record:", code, (res or {}).get("error"))
        time.sleep(args.seconds)
        code, res = call(base, "POST", f"/api/accounts/{target}/stop", {})
        print("stop:", code)

        # Wait for conversion to finish.
        output = None
        for _ in range(60):
            _, boot = call(base, "GET", "/api/bootstrap")
            for acc in boot.get("accounts", []):
                if acc.get("username") == target:
                    job = acc.get("job_status")
                    print("job_status:", job, "recording:", acc.get("recording"))
                    if job in ("done", "stopped", "error") and not acc.get("recording"):
                        output = acc  # last seen public account
                        break
            if output is not None:
                break
            time.sleep(3)

        # Find the produced MP4 under the temp recordings dir.
        mp4s = []
        for root, _dirs, files in os.walk(out_dir):
            for f in files:
                if f.endswith(".mp4"):
                    mp4s.append(os.path.join(root, f))
        if not mp4s:
            print(f"FAIL: no MP4 produced under {out_dir}")
            return 1
        mp4 = max(mp4s, key=lambda p: os.path.getmtime(p))
        dur = probe_duration(mp4)
        size = os.path.getsize(mp4)
        print(f"GATE PASS: {mp4}\n  size={size} bytes  duration={dur}")
        if dur is None or dur < 3:
            print("FAIL: duration implausible")
            return 1
        return 0
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except Exception:
            proc.kill()
        if not args.keep:
            shutil.rmtree(tmp, ignore_errors=True)
        else:
            print("kept:", tmp)


if __name__ == "__main__":
    sys.exit(main())
