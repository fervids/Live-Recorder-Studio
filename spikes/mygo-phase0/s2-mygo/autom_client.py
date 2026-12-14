"""Minimal automation-protocol client (AF_UNIX, one JSON per line)."""
import base64
import json
import socket
import sys

sock_path = sys.argv[1]
out_png = sys.argv[2] if len(sys.argv) > 2 else None


def call(method, params=None):
    req = {"id": 1, "method": method}
    if params is not None:
        req["params"] = params
    s.sendall((json.dumps(req) + "\n").encode())
    line = b""
    while not line.endswith(b"\n"):
        chunk = s.recv(65536)
        if not chunk:
            break
        line += chunk
    return json.loads(line)


s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.settimeout(30)
s.connect(sock_path)

print("windows:", json.dumps(call("windows"))[:600])
print("idle:", json.dumps(call("idle", {"timeout": 15000}))[:300])
for script in [
    "document.title",
    "document.readyState",
    "return fetch('/api/health').then(r=>r.json()).then(j=>String(j.ok)+' v'+j.version)",
    "typeof EventSource",
    "(document.body.innerText||'').slice(0,300).replace(/\\n+/g,' | ')",
]:
    print("eval:", script[:50], "=>", json.dumps(call("eval", {"script": script}))[:600])

if out_png:
    res = call("capture", {})
    png = (res.get("result") or {}).get("png")
    if png:
        open(out_png, "wb").write(base64.b64decode(png))
        print("capture saved:", out_png, len(png))
    else:
        print("capture:", json.dumps(res)[:300])
s.close()
