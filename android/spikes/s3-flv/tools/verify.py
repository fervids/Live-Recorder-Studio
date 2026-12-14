#!/usr/bin/env python3
"""Spike S3a-core verification (desktop). Run: python tools/verify.py
Exit 0 iff every check passes. Prints a results table to stdout.
Ground truth = ffprobe packet counts/times on the fixture files.
"""
import json
import subprocess
import sys
from pathlib import Path
from statistics import median

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
sys.path.insert(0, str(HERE))
from flv_ref import TsNormalizer, demux, normalize_flv  # noqa: E402

RESULTS = []


def check(name, ok, detail):
    RESULTS.append((name, ok, detail))
    print(f"[{'PASS' if ok else 'FAIL'}] {name}: {detail}")


def ffprobe_packets(path, stream):
    out = subprocess.run(
        ["ffprobe", "-v", "error", "-select_streams", stream,
         "-show_packets", "-show_entries", "packet=pts_time,dts_time,size,flags",
         "-of", "json", str(path)], capture_output=True, text=True, check=True)
    return json.loads(out.stdout)["packets"]


def ffprobe_count(path, stream):
    return len(ffprobe_packets(path, stream))


def strict_mono(vals):
    return all(b > a for a, b in zip(vals, vals[1:]))


def drift_metrics(samples):
    v = sorted((s for s in samples if s["track"] == "video"), key=lambda s: s["dts_ms"])
    a = sorted((s for s in samples if s["track"] == "audio"), key=lambda s: s["dts_ms"])
    import bisect
    apts = [s["pts_ms"] for s in a]

    def nearest_diff(vpts):
        i = bisect.bisect_left(apts, vpts)
        cands = []
        if i < len(apts):
            cands.append(apts[i] - vpts)
        if i > 0:
            cands.append(apts[i - 1] - vpts)
        return min(cands, key=abs)

    vpts_sorted = sorted(s["pts_ms"] for s in v)
    head = [nearest_diff(p) for p in vpts_sorted[:60]]
    tail = [nearest_diff(p) for p in vpts_sorted[-60:]]
    drift_change = median(tail) - median(head)
    start_offset = apts[0] - vpts_sorted[0]
    end_skew = (vpts_sorted[-1] - vpts_sorted[0]) - (apts[-1] - apts[0])
    return {"start_offset_ms": start_offset, "drift_change_ms": drift_change,
            "end_skew_ms": end_skew, "v_first_pts": vpts_sorted[0], "a_first_pts": apts[0],
            "v_last_pts": vpts_sorted[-1], "a_last_pts": apts[-1]}


def main():
    clean = ROOT / "fixtures" / "clean_60s.flv"
    damaged = ROOT / "fixtures" / "damaged_60s.flv"
    tmp = ROOT / "fixtures" / "work"
    tmp.mkdir(exist_ok=True)

    # --- 1. demux counts vs ffprobe ground truth (clean) ---
    cdata = clean.read_bytes()
    cres = demux(cdata)
    cs = cres["samples"]
    cv = sum(1 for s in cs if s["track"] == "video")
    ca = sum(1 for s in cs if s["track"] == "audio")
    gtv, gta = ffprobe_count(clean, "v:0"), ffprobe_count(clean, "a:0")
    check("counts-clean-video", cv == gtv and cv == 1800, f"demux={cv} ffprobe={gtv}")
    check("counts-clean-audio", ca == gta and ca == 2814, f"demux={ca} ffprobe={gta}")
    check("avcc+config", cres["avcc"] is not None and cres["aac_config"] is not None
          and not cres["avc_config_changed"],
          f"avcc={cres['avcc']} aac_config={cres['aac_config']} changed={cres['avc_config_changed']}")

    # --- 2. strict monotonic DTS per track ---
    for label, samples in (("clean", cs),):
        for track in ("video", "audio"):
            dts = [s["dts_ms"] for s in samples if s["track"] == track]
            check(f"mono-dts-{label}-{track}", strict_mono(dts),
                  f"n={len(dts)} first={dts[0]} last={dts[-1]}")
            pts_sorted = sorted(s["pts_ms"] for s in samples if s["track"] == track)
            check(f"pts-span-{label}-{track}", strict_mono(pts_sorted),
                  f"sorted-pts strictly increasing, span={pts_sorted[-1]-pts_sorted[0]}ms")

    # --- 3. A/V start offset & drift (tolerances in README) ---
    m = drift_metrics(cs)
    print("drift metrics clean:", m)
    check("av-start-offset<=120ms", abs(m["start_offset_ms"]) <= 120,
          f"{m['start_offset_ms']}ms")
    check("av-drift-change<=100ms/60s", abs(m["drift_change_ms"]) <= 100,
          f"{m['drift_change_ms']}ms")
    check("av-end-skew<=200ms", abs(m["end_skew_ms"]) <= 200, f"{m['end_skew_ms']}ms")

    # --- 4. damaged input: raw vs normalized ---
    ddata = damaged.read_bytes()
    dres = demux(ddata)
    ds = dres["samples"]
    # raw (unnormalized) ground truth: max DTS must show the +90 min jump
    raw_res = demux(ddata, normalize=False)
    raw_max = max(s["dts_ms"] for s in raw_res["samples"] if s["track"] == "video")
    dpk = ffprobe_packets(damaged, "v:0")
    raw_probe_max = max(float(p["dts_time"]) for p in dpk)
    norm_last = max(s["dts_ms"] for s in ds if s["track"] == "video")
    check("damaged-raw-is-multihour-class", raw_max > 5_000_000 and raw_probe_max > 5000,
          f"raw max video DTS demux={raw_max}ms ffprobe={raw_probe_max}s")
    check("damaged-splices>=2", dres["splices"] >= 2, f"splices={dres['splices']}")
    check("damaged-not-multihour", norm_last < 120_000,
          f"normalized last video DTS={norm_last}ms (raw max={raw_max}ms)")
    for track in ("video", "audio"):
        dts = [s["dts_ms"] for s in ds if s["track"] == track]
        check(f"mono-dts-damaged-{track}", strict_mono(dts), f"n={len(dts)} first={dts[0]} last={dts[-1]}")
    dm = drift_metrics(ds)
    print("drift metrics damaged-normalized:", dm)
    check("damaged-av-drift<=100ms", abs(dm["drift_change_ms"]) <= 100, f"{dm['drift_change_ms']}ms")
    check("damaged-av-end-skew<=200ms", abs(dm["end_skew_ms"]) <= 200, f"{dm['end_skew_ms']}ms")

    # --- 5. MP4 mux check via documented intermediate: normalized FLV -> ffmpeg -c copy ---
    norm_bytes, stats = normalize_flv(ddata)
    norm_path = tmp / "damaged_normalized.flv"
    norm_path.write_bytes(norm_bytes)
    mp4 = tmp / "damaged_normalized.mp4"
    r = subprocess.run(["ffmpeg", "-y", "-loglevel", "error", "-i", str(norm_path),
                        "-c", "copy", str(mp4)], capture_output=True, text=True)
    check("ffmpeg-mux-ran", r.returncode == 0 and mp4.exists(), r.stderr[-300:] if r.returncode else "ok")
    if r.returncode == 0:
        mv, ma = ffprobe_count(mp4, "v:0"), ffprobe_count(mp4, "a:0")
        check("mp4-packet-counts", (mv, ma) == (cv, ca), f"mp4 v={mv} a={ma} demux v={cv} a={ca}")
        # payload integrity: MP4 sample sizes must equal demuxed sample sizes
        for stream, track in (("v:0", "video"), ("a:0", "audio")):
            mp4_sizes = sorted(int(p["size"]) for p in ffprobe_packets(mp4, stream))
            demux_sizes = sorted(s["size"] for s in cs if s["track"] == track)
            check(f"mp4-payload-sizes-{track}", mp4_sizes == demux_sizes,
                  f"n={len(mp4_sizes)} total_bytes={sum(mp4_sizes)}")
        vpk = ffprobe_packets(mp4, "v:0")
        vdts = [float(p["dts_time"]) for p in vpk]
        check("mp4-video-dts-monotonic", all(b >= a for a, b in zip(vdts, vdts[1:])),
              f"first={vdts[0]} last={vdts[-1]}")
        check("mp4-duration-sane", vdts[-1] < 120, f"last video dts={vdts[-1]}s (not ~5445s)")
        fmt = subprocess.run(["ffprobe", "-v", "error", "-show_entries", "format=duration",
                              "-of", "csv=p=0", str(mp4)], capture_output=True, text=True)
        check("mp4-format-duration", abs(float(fmt.stdout.strip()) - 60) < 3,
              f"duration={fmt.stdout.strip()}s")

    # --- 6. synthetic 30-min timestamp extrapolation (timestamps only, no media) ---
    norm = TsNormalizer()
    seq = []  # interleaved synthetic tags for 30 min @30fps video + 48kHz AAC
    a = 0
    for i in range(1800 * 30):
        seq.append((9, (i * 100) // 3))
        while a * 1024 * 1000 // 48000 <= (i * 100) // 3:
            seq.append((8, a * 1024 * 1000 // 48000)); a += 1
    seq.sort(key=lambda t: t[1])
    adj = {9: [], 8: []}
    for typ, ts in seq:
        raw = ts
        if 600_000 <= raw < 1_200_000:
            raw = ts + 90 * 60 * 1000
        elif raw >= 1_200_000:
            raw = ts - 1_200_000 + 7000
        adj[typ].append(norm.normalize(typ, raw))
    check("synthetic30min-mono", strict_mono(adj[9]) and strict_mono(adj[8]),
          f"vlast={adj[9][-1]}ms alast={adj[8][-1]}ms splices={norm.splices}")
    check("synthetic30min-end~30min", abs(adj[9][-1] - 1_800_000) < 5000,
          f"last={adj[9][-1]}ms vs 1800000ms")

    print()
    fails = [r for r in RESULTS if not r[1]]
    print(f"=== {len(RESULTS)-len(fails)}/{len(RESULTS)} checks passed ===")
    return 1 if fails else 0


if __name__ == "__main__":
    raise SystemExit(main())
