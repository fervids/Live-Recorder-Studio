"""Phase-1 parity oracle: Python backend vs Go port on identical state copies.

Copies the live app-data DB (or a fixture dir via --source-data), disables
telemetry/update checks in both copies, starts the Python server-only backend
and the Go binary headless, then diffs canonicalised responses for the
Phase 1 routes plus a fixed mutation sequence. Run from the repo root:

    python scripts/mygo-parity-oracle.py [--go-exe tlr-phase1.exe]

Exit code 0 = no unexpected diffs. Known-intentional divergences (health
encoder probing, log contents, timestamps) are reported as WARN.
"""
import argparse
import json
import os
import re
import shutil
import socket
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


def free_port_hint():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


class Client:
    def __init__(self, base):
        self.base = base

    def call(self, method, path, body=None, raw_body=None, headers=None, timeout=30):
        data = raw_body
        hdrs = {"Content-Type": "application/json"}
        if headers:
            hdrs.update(headers)
        if body is not None:
            data = json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data=data, method=method, headers=hdrs)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as r:
                payload = r.read()
                return r.status, r.headers.get("Content-Type", ""), payload
        except urllib.error.HTTPError as e:
            return e.code, e.headers.get("Content-Type", "") if e.headers else "", e.read()
        except Exception as e:  # noqa: BLE001
            return -1, "", f"ERR {type(e).__name__}: {e}".encode()


def j(payload):
    try:
        return json.loads(payload.decode("utf-8"))
    except Exception:
        return {"__raw__": payload[:200].decode("utf-8", "ignore")}


def canon(v, ignore_keys=()):
    if isinstance(v, dict):
        return {k: canon(x, ignore_keys) for k, x in sorted(v.items()) if k not in ignore_keys}
    if isinstance(v, list):
        return [canon(x, ignore_keys) for x in v]
    if isinstance(v, float):
        # Millisecond rounding: ns-derived epoch floats (mtime) differ by
        # <1e-6 between Python os.stat float and Go UnixNano/1e9.
        return round(v, 3)
    return v


RESULTS = []


def compare(label, py, go, ignore=()):
    """py/go: (status, ctype, payload_bytes) or parsed values."""
    def norm(item):
        if isinstance(item, tuple) and len(item) == 3 and isinstance(item[2], (bytes, bytearray)):
            return item[0], canon(j(bytes(item[2])), ignore)
        return item
    a, b = norm(py), norm(go)
    ok = a == b
    RESULTS.append((ok, label, a, b))
    print(("PASS " if ok else "DIFF ") + label)
    if not ok:
        print("  first diff:", first_diff(a, b))
        print("  py :", json.dumps(a, default=str)[:900])
        print("  go :", json.dumps(b, default=str)[:900])
    return ok


def first_diff(a, b, path="$"):
    if type(a) is not type(b) and not (isinstance(a, (int, float)) and isinstance(b, (int, float))):
        return f"{path}: py={a!r} go={b!r}"
    if isinstance(a, dict):
        for k in sorted(set(a) | set(b)):
            if k not in a:
                return f"{path}.{k}: only in go ({b[k]!r})"
            if k not in b:
                return f"{path}.{k}: only in py ({a[k]!r})"
            d = first_diff(a[k], b[k], f"{path}.{k}")
            if d:
                return d
        return ""
    if isinstance(a, (list, tuple)):
        if len(a) != len(b):
            return f"{path}: py len={len(a)} go len={len(b)}"
        for i, (x, y) in enumerate(zip(a, b)):
            d = first_diff(x, y, f"{path}[{i}]")
            if d:
                return d
        return ""
    if a != b:
        return f"{path}: py={a!r} go={b!r}"
    return ""


def prepare_copy(src_data, dst):
    if os.path.exists(dst):
        shutil.rmtree(dst)
    shutil.copytree(src_data, dst, ignore=shutil.ignore_patterns(
        "*.log*", "runtime", "updates"))
    db_path = os.path.join(dst, "gui_state.sqlite3")
    if os.path.exists(db_path):
        conn = sqlite3.connect(db_path)
        for key in ("telemetry_enabled", "update_check_enabled", "auto_record"):
            conn.execute(
                "INSERT OR REPLACE INTO settings(key, value) VALUES (?, 'false')", (key,))
        conn.commit()
        conn.close()
    # No telemetry state in copies: fresh install ids, nothing sent (disabled above).
    ts = os.path.join(dst, "telemetry_state.json")
    if os.path.exists(ts):
        os.unlink(ts)


def start_python(data_dir):
    runner = os.path.join(data_dir, "_oracle_runner.py")
    with open(runner, "w") as f:
        f.write(PY_RUNNER.format(src=os.path.join(REPO, "src")))
    env = dict(os.environ, TIKTOK_RECORDER_DATA_DIR=data_dir, TLR_TELEMETRY="0")
    proc = subprocess.Popen([sys.executable, runner], stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, env=env, text=True)
    port = None
    deadline = time.time() + 60
    while time.time() < deadline and port is None:
        line = proc.stdout.readline().strip()
        if not line:
            break
        if line.isdigit():
            port = int(line)
    if port is None:
        raise RuntimeError("python backend did not announce a port")
    return proc, f"http://127.0.0.1:{port}"


def start_go(exe, data_dir):
    env = dict(os.environ, TIKTOK_RECORDER_DATA_DIR=data_dir,
               TLR_HEADLESS="1", TLR_APP_ROOT=REPO)
    proc = subprocess.Popen([exe], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                            env=env, text=True, cwd=REPO)
    url = None
    deadline = time.time() + 30
    while time.time() < deadline and url is None:
        line = proc.stdout.readline()
        if not line:
            break
        m = re.search(r"http://127\.0\.0\.1:\d+/", line)
        if m:
            url = m.group(0)
    if not url:
        raise RuntimeError("go server did not announce a URL")
    return proc, url.rstrip("/")


def sse_first_frame(base):
    req = urllib.request.Request(base + "/api/events")
    with urllib.request.urlopen(req, timeout=10) as r:
        data = b""
        while data.count(b"\n\n") < 2 and len(data) < 4096:
            chunk = r.read(1)
            if not chunk:
                break
            data += chunk
        return data.decode("utf-8", "ignore")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go-exe", default=os.path.join(REPO, "tlr-phase1.exe"))
    ap.add_argument("--source-data", default=os.path.expandvars(
        r"%LOCALAPPDATA%\TikTokLiveRecorder"))
    ap.add_argument("--keep", action="store_true")
    args = ap.parse_args()

    tmp = tempfile.mkdtemp(prefix="tlr-oracle-")
    py_data = os.path.join(tmp, "py-data")
    go_data = os.path.join(tmp, "go-data")
    prepare_copy(args.source_data, py_data)
    prepare_copy(args.source_data, go_data)
    print("workdir:", tmp)

    py_proc = go_proc = None
    try:
        py_proc, py_base = start_python(py_data)
        go_proc, go_base = start_go(args.go_exe, go_data)
        print("py:", py_base, " go:", go_base)
        py = Client(py_base)
        go = Client(go_base)

        time.sleep(1.5)  # let Python finish load-time logging

        for label, path in [
            ("GET /api/bootstrap", "/api/bootstrap"),
            ("GET /api/accounts", "/api/accounts"),
            ("GET /api/settings", "/api/settings"),
            ("GET /api/stats", "/api/stats"),
            ("GET /api/telemetry/status", "/api/telemetry/status"),
            ("GET /api/update/status", "/api/update/status"),
            ("GET /api/cookie-gate", "/api/cookie-gate"),
            ("GET /api/cookie-profiles", "/api/cookie-profiles"),
            ("GET /api/request-stats", "/api/request-stats"),
        ]:
            ignore = ()
            if "bootstrap" in label:
                # recordings/storage_bytes are real since Phase 3; logs and
                # telemetry install_id remain session-specific.
                ignore = ("logs", "install_id")
            if "telemetry" in label:
                # install_id: Python generates/persists one (Phase 4 wires the
                # real telemetry client in Go); everything else must match.
                a = py.call("GET", path)
                b = go.call("GET", path)
                pa, pb = j(a[2]), j(b[2])
                pa.pop("install_id", None)
                pb.pop("install_id", None)
                ok = a[0] == b[0] and canon(pa) == canon(pb)
                print(("PASS " if ok else "DIFF ") + label + " (install_id ignored, Phase 4)")
                RESULTS.append((ok, label, pa, pb))
                continue
            compare(label, py.call("GET", path), go.call("GET", path), ignore)

        # Health: compare keys + stable fields, warn on probing differences.
        ph, gh = py.call("GET", "/api/health"), go.call("GET", "/api/health")
        pj, gj = j(ph[2]), j(gh[2])
        print("health py keys:", sorted(pj.keys()))
        print("health go keys:", sorted(gj.keys()))
        for key in ("ok", "version", "test_build", "accounts", "live_accounts", "recording_jobs", "output_dir"):
            same = pj.get(key) == gj.get(key)
            print(("PASS " if same else "DIFF ") + f"health.{key}")
            RESULTS.append((same, f"health.{key}", pj.get(key), gj.get(key)))
        for key in ("ffmpeg_available", "encoder", "free_gb"):
            print(f"WARN health.{key}: py={pj.get(key)!r} go={gj.get(key)!r} (probing/disk divergence tolerated)")

        # Static serving
        for path in ("/", "/app.js", "/styles.css", "/vendor/hls.js", "/vendor/mpegts.js", "/favicon.svg"):
            a, b = py.call("GET", path), go.call("GET", path)
            ok = a[0] == b[0] and len(a[2]) == len(b[2])
            print(("PASS " if ok else "DIFF ") + f"static {path} status py={a[0]} go={b[0]} len py={len(a[2])} go={len(b[2])}")
            RESULTS.append((ok, f"static {path}", (a[0], len(a[2])), (b[0], len(b[2]))))
        compare("GET unknown api", py.call("GET", "/api/nope"), go.call("GET", "/api/nope"))

        # SSE preamble
        try:
            pa, ga = sse_first_frame(py_base), sse_first_frame(go_base)
            ok = pa.split("\n\n")[0] == ga.split("\n\n")[0] and "hello" in ga
            print(("PASS " if ok else "DIFF ") + f"SSE preamble py={pa[:60]!r} go={ga[:60]!r}")
            RESULTS.append((ok, "sse preamble", pa[:80], ga[:80]))
        except Exception as e:  # noqa: BLE001
            print("DIFF SSE error:", type(e).__name__, str(e)[:200])
            RESULTS.append((False, "sse preamble", "", str(e)))

        # --- mutation sequence (identical order on both) ---
        def both(label, method, path, body=None, raw=None):
            a = py.call(method, path, body=body, raw_body=raw)
            b = go.call(method, path, body=body, raw_body=raw)
            compare(label, a, b)
            return a, b

        both("POST add account", "POST", "/api/accounts", {"username": "@oracle.test"})
        both("PATCH priority bad type", "PATCH", "/api/accounts/oracle.test", {"priority": "x"})
        both("PATCH priority float", "PATCH", "/api/accounts/oracle.test", raw=b'{"priority": 1.9}')
        both("PATCH priority ok", "PATCH", "/api/accounts/oracle.test", {"priority": 7})
        both("PATCH auto_record string false", "PATCH", "/api/accounts/oracle.test", {"auto_record": "false"})
        both("PATCH missing account", "PATCH", "/api/accounts/no.such.user", {"priority": 1})
        both("GET accounts after patch", "GET", "/api/accounts")
        both("PUT settings bool string", "PUT", "/api/settings", {"telemetry_enabled": "false", "theme": "bogus"})
        both("PUT settings clamp poll", "PUT", "/api/settings", {"poll_interval": 10})
        both("PUT settings bad encoder", "PUT", "/api/settings", {"encoder": "bogus"})
        both("PUT settings bad output_dir", "PUT", "/api/settings", {"output_dir": r"C:\Windows"})
        both("PUT settings human bad locale", "PUT", "/api/settings", {"locale": "english"})
        both("POST reorder malformed", "POST", "/api/accounts/reorder", {"order": "nope"})
        both("DELETE account", "DELETE", "/api/accounts/oracle.test")
        both("GET settings after mutations", "GET", "/api/settings")
        both("POST logs/clear malformed body ignored", "POST", "/api/logs/clear", raw=b"not json")

        # DB-level parity: both DBs should now hold the same settings values
        # for the keys the mutations touched.
        def db_settings(d):
            conn = sqlite3.connect(os.path.join(d, "gui_state.sqlite3"))
            out = {}
            for k, v in conn.execute("SELECT key, value FROM settings"):
                try:
                    out[k] = json.loads(v)
                except Exception:
                    out[k] = v
            conn.close()
            return out
        ps, gs = db_settings(py_data), db_settings(go_data)
        for key in ("telemetry_enabled", "poll_interval", "theme"):
            ok = ps.get(key) == gs.get(key)
            print(("PASS " if ok else "DIFF ") + f"db settings.{key}: py={ps.get(key)!r} go={gs.get(key)!r}")
            RESULTS.append((ok, f"db settings.{key}", ps.get(key), gs.get(key)))
    finally:
        for proc in (py_proc, go_proc):
            if proc:
                proc.terminate()
                try:
                    proc.wait(timeout=10)
                except Exception:
                    proc.kill()
        if not args.keep:
            shutil.rmtree(tmp, ignore_errors=True)
        else:
            print("kept:", tmp)

    fails = [r for r in RESULTS if not r[0]]
    print(f"\n{len(RESULTS) - len(fails)}/{len(RESULTS)} checks passed")
    for _, label, a, b in fails:
        print("FAIL:", label)
    return 1 if fails else 0


if __name__ == "__main__":
    sys.exit(main())
