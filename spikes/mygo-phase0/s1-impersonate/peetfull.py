import json
from curl_cffi import requests as creq

for target in ("chrome136", "chrome142", "chrome145", "chrome146", "chrome150", "chrome151", "chrome152"):
    try:
        r = creq.get("https://tls.peet.ws/api/all", impersonate=target, timeout=30)
        d = r.json()
        tls = d.get("tls", {})
        print(target, "ja4=", tls.get("ja4"))
        print(target, "ja4_r=", tls.get("ja4_r"))
        print(target, "ja3=", tls.get("ja3"))
        print(target, "peetprint=", tls.get("peetprint"))
        print("---")
    except Exception as e:
        print(target, "ERR", type(e).__name__, str(e)[:200])
