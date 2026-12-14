"""Generate internal/store/testdata/legacy_fixture.db using the Python
StateStorage (the format the Go store must read). Synthetic data only.
"""
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, "..", ".."))
sys.path.insert(0, os.path.join(REPO, "src"))

from gui.webapp.storage import StateStorage  # noqa: E402

out = os.path.join(REPO, "internal", "store", "testdata", "legacy_fixture.db")
os.makedirs(os.path.dirname(out), exist_ok=True)
if os.path.exists(out):
    os.unlink(out)

storage = StateStorage(out)
storage.save({
    "schema_version": 1,
    "settings": {
        "theme": "light",
        "poll_interval": 120,
        "telemetry_enabled": False,
        "jitter_cv": 0.5,
        "custom_unknown_key": "must be dropped by state merge, kept by store",
    },
    "order": ["bob", "alice"],
    "accounts": [
        {"username": "alice", "auto_record": True, "added": 1700000000.5,
         "room_id": "12345", "cookie_profile": 1, "tags": ["a", " b "],
         "notes": "hi", "priority": 5},
        {"username": "bob", "auto_record": False, "added": 1700000001.0,
         "room_id": "", "cookie_profile": None, "tags": [],
         "notes": "", "priority": 0},
    ],
    "stats": {
        "alice": {"samples": [[1700000000, 10], [1700000060, 25]],
                  "sessions": 2, "seconds": 12.5},
    },
    "sessions_log": [
        {"username": "alice", "start": 1700000000, "end": 1700000060,
         "seconds": 60, "status": "done", "output": "alice.mp4"},
    ],
})
storage.close()
print("wrote", out, os.path.getsize(out), "bytes")
