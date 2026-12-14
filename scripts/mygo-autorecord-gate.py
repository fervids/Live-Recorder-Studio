"""Phase-4 scheduler gate: auto-record fires unattended on the Go build.

Temp DB copy with master auto_record ON and output directed to temp.
Starts the Go backend (scheduler running), adds/checks the user, enables
per-account auto-record, then polls until the scheduler starts a recording
on its own (no /record call), lets it run ~10s, stops it via the API, and
ffprobe-verifies the MP4. Exit 2 = user never went live within the budget.

    python -u scripts/mygo-autorecord-gate.py jst_tiya [--wait 240] [--keep]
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
        return -1, {"error": f"{type(e).__name__}: {e}"[:200]}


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
                     ("output_dir", json.dumps(out_dir)), ("auto_record", "true")):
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
    ap.add_argument("--wait", type=int, default=240)
    ap.add_argument("--record-seconds", type=int, default=10)
    ap.add_argument("--keep", action="store_true")
    args = ap.parse_args()
    user = args.username.lstrip("@")

    tmp = tempfile.mkdtemp(prefix="tlr-autogate-")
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
        time.sleep(2)  # let scheduler boot

        code, res = call(base, "POST", "/api/accounts", {"username": user})
        print("add:", code, flush=True)
        code, res = call(base, "PATCH", f"/api/accounts/{user}", {"auto_record": True})
        print("patch auto_record:", code, flush=True)

        t_end = time.time() + args.wait
        started_recording = False
        while time.time() < t_end:
            _, lst = call(base, "GET", "/api/accounts")
            mine = [a for a in (lst.get("accounts") or []) if a.get("username") == user]
            if mine:
                a = mine[0]
                print(f"poll: live={a.get('live')} recording={a.get('recording')} "
                      f"job_status={a.get('job_status')} viewers={a.get('viewers')}", flush=True)
                if a.get("recording"):
                    started_recording = True
                    break
            time.sleep(5)
        if not started_recording:
            print("GATE PENDING: scheduler did not start a recording within budget "
                  "(user may be offline, or per-account auto_record did not stick)")
            _, logs = call(base, "GET", "/api/logs")
            for e in (logs.get("logs") or [])[-15:]:
                print("apilog:", e.get("level"), e.get("message"), flush=True)
            _, boot = call(base, "GET", "/api/bootstrap")
            print("bootstrap settings auto_record:", (boot.get("settings") or {}).get("auto_record"),
                  "discord:", boot.get("discord"), flush=True)
            return 2

        print(f"scheduler auto-started recording; letting it run {args.record_seconds}s…", flush=True)
        time.sleep(args.record_seconds)
        code, res = call(base, "POST", f"/api/accounts/{user}/stop", {})
        print("stop:", code, flush=True)
        dest = None
        for _ in range(40):
            _, boot = call(base, "GET", "/api/bootstrap")
            mine = [a for a in boot.get("accounts", []) if a.get("username") == user]
            if mine and mine[0].get("job_status") in ("done", "stopped", "error") and not mine[0].get("recording"):
                break
            time.sleep(3)
        _, boot = call(base, "GET", "/api/bootstrap")
        recs = boot.get("recordings") or []
        mine_recs = [r for r in recs if user in (r.get("path") or "")]
        print("recordings in bootstrap for user:", len(mine_recs), flush=True)
        mp4s = []
        for root, _d, files in os.walk(out_dir):
            for f in files:
                if f.endswith(".mp4"):
                    mp4s.append(os.path.join(root, f))
        if not mp4s:
            print("FAIL: no MP4 produced under", out_dir)
            return 1
        mp4 = max(mp4s, key=os.path.getmtime)
        dur = probe_duration(mp4)
        print(f"AUTO-RECORD GATE PASS: {mp4} size={os.path.getsize(mp4)} duration={dur}", flush=True)
        return 0 if dur and dur >= 3 else 1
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
