"""Server-only mode of the current Python backend for spikes:
STATE + loopback HTTP server, no window. Writes port to port.txt."""
import os
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, "..", ".."))
sys.path.insert(0, os.path.join(REPO, "src"))

from gui.webapp.state import STATE  # noqa: E402
from gui.webapp.server import serve_background  # noqa: E402

STATE.start()
try:
    from gui.webapp.stream import reset_shutdown
    reset_shutdown()
except Exception:
    pass

httpd, port = serve_background("127.0.0.1", 0)
with open(os.path.join(HERE, "port.txt"), "w") as f:
    f.write(str(port))
print(f"READY port={port}", flush=True)
try:
    while True:
        time.sleep(3600)
except KeyboardInterrupt:
    pass
