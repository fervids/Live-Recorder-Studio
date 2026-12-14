"""Python-side comparison recording for the Phase-2 live gate.

Starts the current Python backend (server-only) on a temp DB copy, checks
the user, records --seconds, stops, and ffprobe-reports the MP4 so its
duration can be compared with the Go recording of the same live.

    python scripts/mygo-python-record.py kaihsg2 --seconds 15
"""
import argparse
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

PY_RUNNER = """
import sys, time
sys.path.insert(0, {src!r})
from gui.webapp.state import STATE
from gui.webapp.server import serve_background
STATE.start()
try:
    from gui.webapp.stream import reset_shutdown
    reset_shutdown()
except Exception:
    pass
httpd, port = serve_background("127.0.0.1", 0)
print(port, flush=True)
while True:
    time.sleep(3600)
"""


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
    ap.add_argument("--seconds", type=int, default=15)
    ap.add_argument("--source-data", default=os.path.expandvars(r"%LOCALAPPDATA%\TikTokLiveRecorder"))
    ap.add_argument("--keep", action="store_true")
    args = ap.parse_args()
    user = args.username.lstrip("@")

    tmp = tempfile.mkdtemp(prefix="tlr-pyrecord-")
    data_dir = os.path.join(tmp, "data")
    out_dir = os.path.join(tmp, "recordings")
    os.makedirs(out_dir, exist_ok=True)
    prepare_copy(args.source_data, data_dir, out_dir)
    print("workdir:", tmp)

    runner = os.path.join(data_dir, "_runner.py")
    with open(runner, "w") as f:
        f.write(PY_RUNNER.format(src=os.path.join(REPO, "src")))
    env = dict(os.environ, TIKTOK_RECORDER_DATA_DIR=data_dir, TLR_TELEMETRY="0")
    proc = subprocess.Popen([sys.executable, runner], stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, env=env, text=True)
    base = None
    try:
        deadline = time.time() + 60
        while time.time() < deadline and base is None:
            line = proc.stdout.readline().strip()
            if line.isdigit():
                base = f"http://127.0.0.1:{line}"
        if not base:
            print("FAIL: python backend did not start")
            return 1
        print("python backend:", base)
        time.sleep(1.0)

        code, res = call(base, "POST", "/api/accounts", {"username": user})
        print("add:", code, (res.get("account") or {}).get("username"))
        # Wait for the add-triggered background check to land.
        t0 = time.time()
        while time.time() - t0 < 120:
            _, lst = call(base, "GET", "/api/accounts")
            mine = [a for a in (lst.get("accounts") or []) if a.get("username") == user]
            if mine and mine[0].get("last_checked"):
                print(f"bg check: live={mine[0].get('live')} room={mine[0].get('room_id')} error={mine[0].get('error')!r}")
                break
            time.sleep(2)
        code, res = call(base, "POST", f"/api/accounts/{user}/check", {})
        acc = res.get("account") or {}
        print(f"check: live={acc.get('live')} viewers={acc.get('viewers')} title={acc.get('title')!r} "
              f"room={acc.get('room_id')} streams={len(acc.get('streams') or [])} error={acc.get('error')!r}")
        if not acc.get("live"):
            print("not live — nothing recorded")
            return 2

        print(f"recording {args.seconds}s via Python backend…")
        code, res = call(base, "POST", f"/api/accounts/{user}/record", {})
        print("record:", code, (res or {}).get("error"))
        time.sleep(args.seconds)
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
            for fn in files:
                if fn.endswith(".mp4"):
                    mp4s.append(os.path.join(root, fn))
        if mp4s:
            mp4 = max(mp4s, key=os.path.getmtime)
            print(f"MP4: {mp4} size={os.path.getsize(mp4)} duration={probe_duration(mp4)}")
            return 0
        print("no MP4 produced under", out_dir)
        _, boot = call(base, "GET", "/api/logs")
        for e in (boot.get("logs") or [])[-12:]:
            print("log:", e.get("level"), e.get("message"))
        return 1
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except Exception:
            proc.kill()
        if args.keep:
            print("kept:", tmp)
        else:
            shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
