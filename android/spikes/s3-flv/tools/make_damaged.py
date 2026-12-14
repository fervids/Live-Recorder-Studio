#!/usr/bin/env python3
"""Build damaged.flv from clean_60s.flv by byte-level FLV timestamp patching.

Method (deterministic, reproducible: `python make_damaged.py`):
  - tags with raw ts in [30000, 45000) ms: ts += 90 min (5,400,000 ms)
    -> simulates a CDN reconnect resuming 'tens of minutes ahead'
       (recorder_service.py:347-349) although only seconds of media passed.
  - tags with raw ts >= 45000 ms: ts = ts - 45000 + 5000 (clock restart near 5 s)
    -> simulates a second reconnect whose clock restarted near zero.
Frame spacing inside each segment is preserved; only segment offsets change,
exactly the Windows bug class that Repair (state.py:3808) exists for.
Tag payloads (PreviousTagSize etc.) are untouched; only the 4 timestamp
bytes (low-24 + extended) of each tag header are rewritten.
"""
import struct
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
SRC = HERE.parent / "fixtures" / "clean_60s.flv"
DST = HERE.parent / "fixtures" / "damaged_60s.flv"
JUMP_MS = 90 * 60 * 1000


def patch(data: bytearray) -> dict:
    pos = struct.unpack(">I", data[5:9])[0] + 4
    stats = {"jumped": 0, "reset": 0, "unchanged": 0}
    n = len(data)
    while pos + 11 <= n:
        if data[pos:pos + 3] == b"FLV":
            off = struct.unpack(">I", data[pos + 5:pos + 9])[0]
            pos += off + 4
            continue
        dsize = (data[pos + 1] << 16) | (data[pos + 2] << 8) | data[pos + 3]
        total = 11 + dsize + 4
        if pos + total > n:
            break
        ts = (data[pos + 4] << 16) | (data[pos + 5] << 8) | data[pos + 6] | (data[pos + 7] << 24)
        if 30000 <= ts < 45000:
            new = ts + JUMP_MS
            stats["jumped"] += 1
        elif ts >= 45000:
            new = ts - 45000 + 5000
            stats["reset"] += 1
        else:
            new = ts
            stats["unchanged"] += 1
        data[pos + 4] = (new >> 16) & 0xFF
        data[pos + 5] = (new >> 8) & 0xFF
        data[pos + 6] = new & 0xFF
        data[pos + 7] = (new >> 24) & 0xFF
        pos += total
    return stats


def main():
    src = SRC if len(sys.argv) < 3 else Path(sys.argv[1])
    dst = DST if len(sys.argv) < 3 else Path(sys.argv[2])
    data = bytearray(src.read_bytes())
    stats = patch(data)
    dst.write_bytes(bytes(data))
    print(f"{src.name} -> {dst.name}: {stats} size={len(data)}")


if __name__ == "__main__":
    main()
