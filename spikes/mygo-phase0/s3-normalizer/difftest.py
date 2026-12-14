"""Differential test: Python FlvTimestampNormalizer vs the Go port.

Feeds identical synthetic FLV streams (various chunkings) to both and
requires byte-identical output and identical splice/reconnect/tag stats.
"""
import os
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, "..", "..", ".."))
sys.path.insert(0, os.path.join(REPO, "src"))

from gui.recorder_service import FlvTimestampNormalizer  # noqa: E402

EXE = os.path.join(HERE, "normfilter.exe")


def flv():
    return b"FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"


def tag(ts, data=b"abc", tag_type=18):
    size = len(data)
    return bytes([
        tag_type,
        (size >> 16) & 0xFF, (size >> 8) & 0xFF, size & 0xFF,
        (ts >> 16) & 0xFF, (ts >> 8) & 0xFF, ts & 0xFF, (ts >> 24) & 0xFF,
        0, 0, 0,
    ]) + data + (11 + size).to_bytes(4, "big")


def avc_tag(ts, avcc):
    # video tag: 0x17 keyframe+AVC, 0x00 sequence header, 3B cts, avcc payload
    data = b"\x17\x00\x00\x00\x00" + avcc
    return tag(ts, data=data, tag_type=9)


CASES = {}
CASES["plain-increasing"] = flv() + tag(0) + tag(40) + tag(80)
CASES["av-equal-ts"] = flv() + tag(0, tag_type=9) + tag(0, tag_type=8) + tag(40, tag_type=9) + tag(40, tag_type=8)
CASES["forward-jump-spacing"] = flv() + tag(0) + tag(1_000_000) + tag(1_000_020) + tag(1_000_040)
CASES["backward-jump"] = flv() + tag(5000) + tag(20) + tag(60)
CASES["duplicate-ts-same-type"] = flv() + tag(100, tag_type=9) + tag(100, tag_type=9) + tag(100, tag_type=9)
CASES["reconnect-at-boundary"] = flv() + tag(0) + tag(40) + flv() + tag(0) + tag(40) + tag(80)
CASES["reconnect-inside-partial"] = (
    flv() + tag(0) + tag(40)
    + bytes([9, 0, 0, 200]) + b"\x00" * 11
    + flv() + tag(0) + tag(40) + tag(80)
)
CASES["two-reconnects-one-feed"] = (
    flv() + tag(0) + tag(40) + flv() + tag(0) + tag(40)
    + flv() + tag(0) + tag(40) + tag(80)
)
CASES["non-flv-passthrough"] = b"not an flv stream \x08\x09\x12 binary \x00\xff"
CASES["flv-in-complete-payload"] = flv() + tag(0, data=b"xxFLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00yy") + tag(40)
CASES["garbage-between-tags"] = flv() + tag(0) + b"\x07garbage!\x07" + tag(40) + tag(80)
CASES["oversized-tag-header-desync"] = flv() + tag(0) + bytes([9, 0xFF, 0xFF, 0xFF]) + b"\x00" * 7 + tag(40)
CASES["avc-config-change"] = flv() + avc_tag(0, b"AVCC-ONE-payload!") + avc_tag(40, b"AVCC-TWO-payload!") + tag(80)
CASES["avc-config-same"] = flv() + avc_tag(0, b"AVCC-SAME-payload") + avc_tag(40, b"AVCC-SAME-payload") + tag(80)
CASES["empty"] = b""
CASES["short-F"] = b"F"
CASES["short-FL"] = b"FL"
CASES["header-only"] = b"FLV\x01\x05\x00\x00\x00\x09"
CASES["header-plus-2"] = flv()[:11]
CASES["truncated-last-tag"] = flv() + tag(0) + tag(40)[:8]
CASES["big-start-ts"] = flv() + tag(3_600_000) + tag(3_600_040)
CASES["reconnect-then-duplicate-ts"] = flv() + tag(0, tag_type=9) + flv() + tag(0, tag_type=9) + tag(0, tag_type=9)


def run_py(data, chunk):
    nz = FlvTimestampNormalizer()
    out = b""
    step = chunk or len(data) or 1
    for i in range(0, len(data), step):
        out += nz.feed(data[i:i + step])
    out += nz.finish()
    return out, (nz.splices, nz.reconnects, nz.tag_count, nz.avc_config_changed)


def run_go(data, chunk):
    env = dict(os.environ)
    if chunk:
        env["NORMALIZER_CHUNK"] = str(chunk)
    p = subprocess.run([EXE], input=data, capture_output=True, env=env)
    if p.returncode != 0:
        raise RuntimeError(p.stderr.decode("utf-8", "ignore"))
    stats = p.stderr.decode().strip()
    kv = dict(part.split("=", 1) for part in stats.split() if "=" in part)
    return p.stdout, (int(kv["splices"]), int(kv["reconnects"]), int(kv["tags"]), kv["avc_changed"] == "true")


def main():
    failures = 0
    total = 0
    for name, data in CASES.items():
        for chunk in (0, 1, 3, 7, 64):
            total += 1
            py_out, py_stats = run_py(data, chunk)
            go_out, go_stats = run_go(data, chunk)
            if py_out != go_out or py_stats != go_stats:
                failures += 1
                print(f"FAIL {name} chunk={chunk or 'whole'}")
                print(f"  py: len={len(py_out)} stats={py_stats}")
                print(f"  go: len={len(go_out)} stats={go_stats}")
                for i, (a, b) in enumerate(zip(py_out, go_out)):
                    if a != b:
                        print(f"  first diff at byte {i}: py={a:#04x} go={b:#04x}")
                        print(f"  py ctx: {py_out[max(0,i-8):i+16]!r}")
                        print(f"  go ctx: {go_out[max(0,i-8):i+16]!r}")
                        break
    print(f"{total - failures}/{total} passed")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
