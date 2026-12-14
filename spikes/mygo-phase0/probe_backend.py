"""Probe the spike backend: health, accounts, live check, preview shape."""
import json
import urllib.request

import os

port = open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "port.txt")).read().strip()
base = f"http://127.0.0.1:{port}"


def call(method, path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + path, data=data, method=method,
                                 headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=60) as r:
        return json.load(r)


print("health:", call("GET", "/api/health").get("ok"))
boot = call("GET", "/api/bootstrap")
accounts = boot.get("accounts") or boot.get("state", {}).get("accounts") or []
print("accounts:", len(accounts))
for a in accounts:
    print(" -", a.get("username"), "| live:", a.get("is_live"), "| status:", a.get("status"))

for a in accounts:
    name = a.get("username")
    try:
        res = call("POST", f"/api/accounts/{name}/check", {})
    except Exception as e:
        print(name, "check ERR", type(e).__name__, str(e)[:160])
        continue
    acc = (res or {}).get("account") or res or {}
    print(name, "check -> live:", acc.get("is_live"), "status:", acc.get("status"))
    if acc.get("is_live"):
        # Save preview info (contains signed CDN URL) to a local spike file only.
        try:
            prev = call("GET", f"/api/preview/{name}?q=0")
            slim = {k: (v if k != "url" else (v[:40] + "..." if isinstance(v, str) else v)) for k, v in (prev or {}).items()}
            print(name, "preview keys:", slim)
            with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "preview.json"), "w") as f:
                json.dump(prev, f)
            print("saved preview.json (local only)")
        except Exception as e:
            print(name, "preview ERR", type(e).__name__, str(e)[:200])
        break
