#!/usr/bin/env python3
"""Python reference prototype for Spike S3a-core (desktop).

Mirrors the Kotlin port in ../src/main/kotlin/s3flv/ rule-for-rule.
The Windows rules being ported live in src/gui/recorder_service.py
FlvTimestampNormalizer (see README.md in this spike dir for file:line map).

Subcommands:
  demux <in.flv> <samples.json>   parse FLV, normalize, emit sample table
  normalize <in.flv> <out.flv>    rewrite tag timestamps (normalized FLV bytes)
  info <in.flv>                   print raw tag/timestamp summary
"""
import json
import struct
import sys

GAP_MS = 2000   # recorder_service.py:354 default gap_ms
STEP_MS = 40    # recorder_service.py:354 default step_ms
MAX_TAG = 8 * 1024 * 1024  # recorder_service.py:156


class TsNormalizer:
    """Faithful port of the per-tagType high-water-mark logic in
    recorder_service.py:595-636 (defaults from :354)."""

    def __init__(self, gap_ms=GAP_MS, step_ms=STEP_MS):
        self.gap_ms = gap_ms
        self.step_ms = step_ms
        self.last_ts = 0                    # :359
        self.last_ts_by_type = {}           # :363
        self.ts_offset = 0                  # :364
        self.splices = 0                    # :366
        self.pending_resync = False         # :368

    def normalize(self, tag_type, ts):
        prev = self.last_ts_by_type.get(tag_type)          # :600
        adjusted = ts + self.ts_offset                     # :601
        if self.pending_resync:                            # :602-610
            self.ts_offset = self.last_ts + self.step_ms - ts
            adjusted = self.last_ts + self.step_ms
            self.pending_resync = False
            self.splices += 1
        elif prev is not None and (adjusted < prev or adjusted - prev > self.gap_ms):  # :611-613
            anchor = max(self.last_ts, prev)               # :618
            self.ts_offset = anchor + self.step_ms - ts   # :619
            adjusted = anchor + self.step_ms               # :620
            self.splices += 1                              # :621
        adjusted = max(0, adjusted)                        # :624
        if prev is not None and adjusted <= prev:          # :628-630 duplicate-DTS bump
            self.ts_offset += prev + self.step_ms - adjusted
            adjusted = prev + self.step_ms
        self.last_ts_by_type[tag_type] = adjusted          # :631
        self.last_ts = max(self.last_ts, adjusted)         # :632
        return adjusted


def parse_flv(data):
    """Yield (tag_type, ts_ms, header_offset, data_size, payload_offset).
    Handles a mid-stream reconnect FLV header at a tag boundary by yielding
    a ('resync', ...) pseudo-tag (recorder_service.py:427-435 spirit)."""
    if data[:3] != b"FLV":
        raise ValueError("not FLV")
    pos = 9  # header size field at [5:9]; files we use are 9
    hdr_size = struct.unpack(">I", data[5:9])[0]
    pos = hdr_size
    pos += 4  # initial PreviousTagSize0 (:399-408)
    n = len(data)
    while pos + 11 <= n:
        if data[pos:pos + 3] == b"FLV":  # reconnect header at boundary
            off = struct.unpack(">I", data[pos + 5:pos + 9])[0]
            yield ("resync", 0, pos, off + 4, pos + off + 4)
            pos += off + 4
            continue
        tag_type = data[pos]
        data_size = (data[pos + 1] << 16) | (data[pos + 2] << 8) | data[pos + 3]
        if tag_type not in (8, 9, 18) or data_size > MAX_TAG:
            raise ValueError(f"implausible tag at {pos}: type={tag_type} size={data_size}")
        ts = (data[pos + 4] << 16) | (data[pos + 5] << 8) | data[pos + 6] | (data[pos + 7] << 24)
        total = 11 + data_size + 4
        if pos + total > n:
            break  # truncated tail
        yield (tag_type, ts, pos, data_size, pos + 11)
        pos += total


def signed24(b):
    v = (b[0] << 16) | (b[1] << 8) | b[2]
    return v - (1 << 24) if v & (1 << 23) else v


def parse_avcc(cfg):
    """AVCDecoderConfigurationRecord -> (length_size, sps_list, pps_list)."""
    if len(cfg) < 7 or cfg[0] != 1:
        return None
    length_size = (cfg[4] & 0x03) + 1
    num_sps = cfg[5] & 0x1F
    i = 6
    sps = []
    for _ in range(num_sps):
        ln = struct.unpack(">H", cfg[i:i + 2])[0]; i += 2
        sps.append(cfg[i:i + ln].hex()); i += ln
    num_pps = cfg[i]; i += 1
    pps = []
    for _ in range(num_pps):
        ln = struct.unpack(">H", cfg[i:i + 2])[0]; i += 2
        pps.append(cfg[i:i + ln].hex()); i += ln
    return {"length_size": length_size, "sps": sps, "pps": pps,
            "profile": cfg[1], "compat": cfg[2], "level": cfg[3]}


def demux(data, normalize=True):
    norm = TsNormalizer()
    samples = []
    avcc = None
    avc_changed = False
    first_avcc_bytes = None
    aac_config = None
    counts = {"video_seq": 0, "audio_seq": 0, "script": 0, "tags": 0}
    for tag_type, ts, hoff, dsize, poff in parse_flv(data):
        if tag_type == "resync":
            norm.pending_resync = True
            continue
        counts["tags"] += 1
        payload = data[poff:poff + dsize]
        adj_dts = norm.normalize(tag_type, ts) if normalize else ts
        if tag_type == 18:
            counts["script"] += 1
            continue
        if tag_type == 9:
            frame_type = payload[0] >> 4
            codec = payload[0] & 0x0F
            pkt_type = payload[1]
            if codec != 7:
                continue
            if pkt_type == 0:
                counts["video_seq"] += 1
                raw = payload[5:]
                if first_avcc_bytes is None:
                    first_avcc_bytes = raw
                elif raw != first_avcc_bytes:
                    avc_changed = True  # :488-506 rule
                avcc = parse_avcc(raw)
                continue
            if pkt_type != 1:
                continue
            cts = signed24(payload[2:5])
            samples.append({
                "track": "video", "dts_ms": adj_dts, "cts_ms": cts,
                "pts_ms": adj_dts + cts, "size": dsize - 5,
                "keyframe": frame_type == 1,
                "nal_lengths": nal_lengths(payload[5:], avcc["length_size"] if avcc else 4),
            })
        elif tag_type == 8:
            if (payload[0] >> 4) != 10:
                continue
            if payload[1] == 0:
                counts["audio_seq"] += 1
                aac_config = payload[2:].hex()
                continue
            if payload[1] != 1:
                continue
            samples.append({
                "track": "audio", "dts_ms": adj_dts, "cts_ms": 0,
                "pts_ms": adj_dts, "size": dsize - 2,
                "keyframe": True, "nal_lengths": [],
            })
    # Rebase (deviation, labelled): Windows hands normalized FLV bytes to
    # ffmpeg, whose FLV demuxer subtracts start_time. For MediaMuxer sample
    # PTS we must do the equivalent common-origin subtraction ourselves.
    if samples:
        # min over DTS *and* PTS: with B-frames the first decoded frame has
        # DTS < min PTS, and MediaMuxer rejects negative timestamps.
        origin = min(min(s["pts_ms"], s["dts_ms"]) for s in samples)
        for s in samples:
            s["dts_ms"] -= origin
            s["pts_ms"] -= origin
            s["raw_dts_ms"] = s["dts_ms"]
    return {"samples": samples, "avcc": avcc, "aac_config": aac_config,
            "avc_config_changed": avc_changed, "counts": counts,
            "splices": norm.splices}


def nal_lengths(body, length_size):
    out = []
    i = 0
    while i + length_size <= len(body):
        ln = int.from_bytes(body[i:i + length_size], "big")
        if ln == 0:
            break
        out.append(ln)
        i += length_size + ln
    return out


def normalize_flv(data):
    """Rewrite tag timestamps in-place per TsNormalizer; drop nothing else
    except apply the same rules. Returns (out_bytes, stats)."""
    out = bytearray(data)
    norm = TsNormalizer()
    for tag_type, ts, hoff, dsize, poff in parse_flv(data):
        if tag_type == "resync":
            norm.pending_resync = True
            continue
        adj = norm.normalize(tag_type, ts)
        out[hoff + 4] = (adj >> 16) & 0xFF
        out[hoff + 5] = (adj >> 8) & 0xFF
        out[hoff + 6] = adj & 0xFF
        out[hoff + 7] = (adj >> 24) & 0xFF
    return bytes(out), {"splices": norm.splices, "last_ts": norm.last_ts}


def main(argv):
    cmd = argv[1]
    if cmd == "demux":
        data = open(argv[2], "rb").read()
        r = demux(data)
        r["samples"] = r["samples"]  # keep verbatim for JSON
        json.dump(r, open(argv[3], "w"), indent=1)
        v = sum(1 for s in r["samples"] if s["track"] == "video")
        a = sum(1 for s in r["samples"] if s["track"] == "audio")
        print(f"video={v} audio={a} splices={r['splices']} counts={r['counts']} avc_changed={r['avc_config_changed']}")
    elif cmd == "normalize":
        data = open(argv[2], "rb").read()
        out, stats = normalize_flv(data)
        open(argv[3], "wb").write(out)
        print(stats)
    elif cmd == "info":
        data = open(argv[2], "rb").read()
        tags = list(parse_flv(data))
        v = [t for t in tags if t[0] == 9]
        a = [t for t in tags if t[0] == 8]
        print(f"tags={len(tags)} video_tags={len(v)} audio_tags={len(a)}")
        for name, ts_list in (("video", [t[1] for t in v]), ("audio", [t[1] for t in a])):
            if ts_list:
                jumps = [(ts_list[i - 1], ts_list[i]) for i in range(1, len(ts_list))
                         if ts_list[i] <= ts_list[i - 1] or ts_list[i] - ts_list[i - 1] > 2000]
                print(f"{name}: first={ts_list[0]} last={ts_list[-1]} anomalies={len(jumps)} ex={jumps[:3]}")
    else:
        raise SystemExit(f"unknown cmd {cmd}")


if __name__ == "__main__":
    main(sys.argv)
