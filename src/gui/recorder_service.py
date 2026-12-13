"""Threaded, GUI-friendly recording engine.

Wraps the same TikTok webcast APIs as the CLI recorder but:
- runs in threads (not processes) so the GUI stays alive
- supports cooperative stop via threading.Event
- reports progress (elapsed, bytes, file) through callbacks
- converts FLV->MP4 with ffmpeg after recording (same as CLI)
"""
from __future__ import annotations

import inspect
import os
import random
import re
import shutil
import subprocess
import sys
import threading
import time
from dataclasses import dataclass
from pathlib import Path

# The project's ``src`` directory is the parent of this file's package. Add it
# once at import time instead of re-inserting it on every API/helper call (which
# grew sys.path without bound during long GUI sessions).
_SRC_DIR = str(Path(__file__).resolve().parent.parent)


def _ensure_src_path():
    if _SRC_DIR not in sys.path:
        sys.path.insert(0, _SRC_DIR)


_ensure_src_path()

from utils.no_window import kwargs as _no_window_kwargs  # noqa: E402


def _renamed(path: str, extension: str) -> str:
    """Return ``path`` with only its *filename* changed to ``extension``.

    A plain ``str.replace("_flv.mp4", ...)`` also rewrites parent directories
    that happen to contain that substring, sending the output to a path nobody
    created. Only the final name is a capture suffix.
    """
    p = Path(path)
    name = p.name
    if name.endswith("_flv.mp4"):
        base = name[:-len("_flv.mp4")]
    else:
        base = p.stem
    return str(p.with_name(base + extension))


def _is_usable_stream_url(url) -> bool:
    """True for a bare URL the FLV recorder can actually download."""
    if not isinstance(url, str) or not url.strip():
        return False
    lowered = url.strip().lower()
    if lowered.startswith(("rtmp://", "rtmps://")):
        return False
    path = lowered.split("?", 1)[0].split("#", 1)[0]
    return not path.endswith(".m3u8")


def _usable_stream_urls(streams) -> list[str]:
    """FLV-only URLs from resolver streams (dicts) or bare URL strings.

    Mirrors the CLI recorder's ``flv_only`` extraction, plus a scheme/path
    guard so an HLS playlist or RTMP URL cannot slip through labelled as
    FLV. A missing format is treated as FLV, as in the CLI.
    """
    urls: list[str] = []
    seen: set[str] = set()
    if not streams:
        return urls
    for stream in streams:
        if isinstance(stream, dict):
            fmt = stream.get("format")
            if fmt and str(fmt).strip().lower() != "flv":
                continue
            url = stream.get("url")
        elif isinstance(stream, str):
            url = stream
        else:
            continue
        if not _is_usable_stream_url(url) or url in seen:
            continue
        seen.add(url)
        urls.append(url)
    return urls


def _unique_honest_flv_path(output) -> Path:
    """Next free honest ``.flv`` name for ``output`` (``_1``, ``_2``, ...).

    Renaming a capture onto an existing ``.flv`` fails on Windows (and
    would overwrite it elsewhere), so callers must uniquify instead of
    deleting the footage when the plain name is taken.
    """
    honest = Path(_renamed(str(output), ".flv"))
    if not honest.exists() and not honest.is_symlink():
        return honest
    counter = 1
    while True:
        candidate = honest.with_name(f"{honest.stem}_{counter}{honest.suffix}")
        if not candidate.exists() and not candidate.is_symlink():
            return candidate
        counter += 1


def _discard_partial_outputs(path: str) -> None:
    """Delete a failed conversion's MP4 and any ffmpeg temporary files.

    The recordings browser globs ``*.mp4`` and labels matches as completed, so
    a partial file left by a failed ffmpeg run must never keep the final name.
    """
    out = Path(path)
    candidates = [out]
    try:
        candidates.extend(out.parent.glob(out.stem + ".tmp*.mp4"))
    except OSError:
        pass
    for candidate in candidates:
        try:
            candidate.unlink(missing_ok=True)
        except OSError:
            pass


def _do_telegram_upload(file_path: str) -> bool:
    """Single, patchable seam for the (potentially blocking) Telegram upload."""
    from upload.telegram import Telegram
    return bool(Telegram().upload(file_path))


def _safe_user_component(user) -> str:
    """Reduce a TikTok username to a safe single filename component.

    The CLI recorder applies the same rule. Without it an API-provided display
    id containing a separator could escape the configured output directory.
    """
    raw = str(user or "").strip()
    if not raw or ".." in raw or "/" in raw or "\\" in raw or "\x00" in raw:
        raise ValueError(f"Unsafe username for output path: {user!r}")
    safe = re.sub(r"[^A-Za-z0-9_.]", "", raw)
    if not safe or safe in (".", ".."):
        raise ValueError(f"Unsafe username for output path: {user!r}")
    return safe


# A single FLV tag must never be allowed to stall the normalizer forever.
# TikTok tags are far smaller (typically a few KiB); 8 MiB leaves generous
# headroom. The ceiling must stay below 0xFFFFFF (16 MiB - 1), the largest
# value a 24-bit FLV data-size field can hold, or malformed tags slip through.
_MAX_TAG_DATA_SIZE = 8 * 1024 * 1024

# Consecutive transport failures tolerated on one CDN before rotating to the
# next candidate. A successful chunk resets the counter.
_MAX_NETWORK_RETRIES = 5

# Stall room-checks with no usable segment delivered between them, after
# which the recording is saved instead of rotating through every remaining
# candidate. Each dead candidate otherwise costs a full socket read timeout
# (~30 s), so an ended live whose room check stays unknown/lagging could
# keep the session (and every "recording/live" indicator) alive for many
# minutes. Unknown answers get a tighter bound than confirmed-live ones.
_MAX_STALL_CHECKS_UNKNOWN = 2
_MAX_STALL_CHECKS_ALIVE = 3

# First reconnect after a transport blip should be almost immediate: a live
# CDN has already moved on, so waiting seconds only widens the missing gap.
# Later attempts back off exponentially and remain jittered by the caller.
_RECONNECT_BASE_DELAY_S = 0.1
_RECONNECT_MAX_DELAY_S = 2.0

# Flush capture bytes to disk in small blocks. Holding back 512 KiB meant a
# crash/kill during a network blip could lose a noticeable slice of frames.
_RECORD_FLUSH_BYTES = 128 * 1024


def _reconnect_delay(failures: int) -> float:
    """Exponential reconnect backoff: 0.1s, 0.2s, 0.4s ... capped at 2s."""
    exponent = max(0, int(failures) - 1)
    return min(_RECONNECT_BASE_DELAY_S * (2 ** exponent), _RECONNECT_MAX_DELAY_S)

# Text carried by wrapped TLS failures whose original exception type is often
# lost by the time it reaches the recorder (e.g. urllib3 ProtocolError).
_TLS_TEXT_MARKERS = (
    "ssl", "tls", "decryption failed", "bad record mac", "handshake",
    "certificate verify", "unknown protocol", "wrong version number",
    "record layer", "unexpected eof", "eof occurred in violation",
)
_CONNECTION_TEXT_MARKERS = (
    "connection reset", "connection aborted", "connection refused",
    "broken pipe", "network is unreachable", "host is unreachable",
)
_NETWORK_NAME_MARKERS = (
    "SSLError", "ProtocolError", "ReadTimeout", "MaxRetryError",
    "ChunkedEncoding", "ConnectionError", "IncompleteRead",
    "RemoteDisconnected", "BadStatusLine", "TimeoutError",
)


def _network_error_types() -> tuple[type[BaseException], ...]:
    """Collect known transport exception types without import-time coupling.

    requests / urllib3 are optional at import time: a partial installation must
    not stop the recorder module from loading. Failures here are best-effort;
    the name and message checks in ``_is_retryable_network_error`` still work.
    """
    collected: list[type[BaseException]] = []

    def add_module(module_name: str, names: tuple[str, ...]):
        try:
            module = __import__(module_name, fromlist=list(names))
        except Exception:
            return
        for name in names:
            cls = getattr(module, name, None)
            if isinstance(cls, type) and issubclass(cls, BaseException):
                collected.append(cls)

    try:
        import http.client as _http_client
        collected.append(_http_client.HTTPException)
    except Exception:
        pass
    try:
        import ssl as _ssl
        collected.append(_ssl.SSLError)
    except Exception:
        pass
    collected.extend((ConnectionError, TimeoutError))
    add_module(
        "requests.exceptions",
        ("RequestException", "ConnectionError", "Timeout", "SSLError",
         "ProxyError", "ChunkedEncodingError", "ContentDecodingError"),
    )
    add_module(
        "urllib3.exceptions",
        ("HTTPError", "ProtocolError", "ReadTimeoutError",
         "ConnectTimeoutError", "MaxRetryError", "NewConnectionError",
         "TimeoutError"),
    )
    unique: list[type[BaseException]] = []
    for cls in collected:
        if cls not in unique:
            unique.append(cls)
    return tuple(unique)


def _exception_chain(ex):
    """Yield an exception and its bounded __cause__/__context__ ancestors."""
    seen = set()
    current = ex
    for _ in range(12):
        if current is None or id(current) in seen:
            return
        seen.add(id(current))
        yield current
        current = getattr(current, "__cause__", None) or getattr(current, "__context__", None)


def _is_ssl_error(ex) -> bool:
    """True when the exception (or its chain) is a TLS/SSL failure."""
    try:
        import ssl as _ssl
    except Exception:
        _ssl = None
    for item in _exception_chain(ex):
        if _ssl is not None and isinstance(item, _ssl.SSLError):
            return True
        name = type(item).__name__.lower()
        if "ssl" in name or "tls" in name:
            return True
    return False


def _non_transient_request_errors() -> tuple[type[BaseException], ...]:
    """Permanent Requests errors that must never enter transport retries."""
    try:
        import requests.exceptions as request_errors
    except Exception:
        return ()
    names = (
        "HTTPError", "InvalidURL", "InvalidSchema", "MissingSchema",
        "InvalidHeader", "TooManyRedirects", "RetryError",
    )
    return tuple(
        cls
        for name in names
        if isinstance((cls := getattr(request_errors, name, None)), type)
        and issubclass(cls, BaseException)
    )


def _http_error_status(ex) -> int | None:
    """HTTP status carried by an exception chain, if any (404, 429, 503…)."""
    import re

    for item in _exception_chain(ex):
        response = getattr(item, "response", None)
        status = getattr(response, "status_code", None)
        if isinstance(status, int) and 100 <= status <= 599:
            return status
        text = str(item)
        match = re.search(r"\b([1-5]\d\d)\s+(?:client error|server error)\b", text, re.IGNORECASE)
        if match:
            return int(match.group(1))
        match = re.search(r"\bhttp error[:\s]*([1-5]\d\d)\b", text, re.IGNORECASE)
        if match:
            return int(match.group(1))
    return None


def _is_retryable_network_error(ex) -> bool:
    """True for transient transport/TLS failures that warrant a reconnect.

    Deliberately broad on the *chain* (urllib3 wraps raw ssl errors) but narrow
    on plain text: only OSError-like failures with connection/TLS text qualify,
    so a genuine application error with the word "ssl" stays fatal. Permanent
    Requests errors are rejected before inspecting chained transport context.
    """
    if ex is None:
        return False
    non_transient = _non_transient_request_errors()
    if non_transient and isinstance(ex, non_transient):
        return False
    types = _network_error_types()
    for item in _exception_chain(ex):
        if any(isinstance(item, cls) for cls in types):
            return True
        name = type(item).__name__
        if any(marker in name for marker in _NETWORK_NAME_MARKERS):
            return True
        if isinstance(item, OSError):
            text = str(item).lower()
            if any(marker in text for marker in _TLS_TEXT_MARKERS + _CONNECTION_TEXT_MARKERS):
                return True
    return False


class FlvTimestampNormalizer:
    """Splice FLV reconnects onto one continuous timeline.

    TikTok CDN reconnects can resume with a tag timestamp tens of minutes ahead
    of the bytes already written. Remuxing that raw concatenation gives a video
    that freezes until the clock catches up. On each backward or oversized
    forward jump we shift the rest of that segment by a constant offset, so the
    tags play back-to-back while keeping their original frame spacing.
    """

    def __init__(self, gap_ms: int = 2000, step_ms: int = 40, on_splice=None):
        self.buffer = bytearray()
        self.header_done = False
        self.first_tag_size_done = False
        self.passthrough = False
        self.last_ts = 0
        # Per-tag-type timeline high-water marks: audio and video tags
        # routinely share a timestamp, so equality/regression is only a
        # splice for tags of the *same* type.
        self.last_ts_by_type: dict[int, int] = {}
        self.ts_offset = 0
        self.tag_count = 0
        self.splices = 0
        self.reconnects = 0
        self.pending_resync = False
        self.gap_ms = gap_ms
        self.step_ms = step_ms
        self.on_splice = on_splice
        # A CDN reconnect can bring a *different* H.264 decoder configuration
        # (SPS/PPS, resolution, frame rate). ffmpeg's MP4 muxer keeps the first
        # avcC only, so stream-copying a changed config corrupts every later
        # frame. Track it here so conversion can re-encode instead.
        self.first_avcc = None
        self.avc_config_changed = False

    def feed(self, chunk: bytes) -> bytes:
        if not chunk:
            return b""
        self.buffer.extend(chunk)
        out = bytearray()

        if not self.header_done:
            if len(self.buffer) < 9:
                return b""
            if bytes(self.buffer[:3]) != b"FLV":
                # Not FLV (e.g. HLS): pass bytes through untouched.
                self.passthrough = True
                self.header_done = True
                out.extend(self.buffer)
                self.buffer.clear()
                return bytes(out)
            out.extend(self.buffer[:9])  # FLV signature/flags: keep as-is
            del self.buffer[:9]
            self.header_done = True

        # An FLV file has a 4-byte PreviousTagSize field (zero) between the
        # 9-byte header and the first real tag. Without consuming it we would
        # parse those bytes as a tag header, lose sync with the stream and
        # silently discard almost all of the recording.
        if not self.first_tag_size_done:
            if len(self.buffer) < 4:
                return bytes(out)
            out.extend(self.buffer[:4])  # keep the bytes, just don't parse them
            del self.buffer[:4]
            self.first_tag_size_done = True

        if self.passthrough:
            out.extend(self.buffer)
            self.buffer.clear()
            return bytes(out)

        # Drain complete tags by boundary first: FLV-looking bytes inside a
        # complete tag's payload are data, not a reconnect. Only the
        # remainder _drain_tags cannot emit (an incomplete stale tag, or a
        # header sitting at a tag boundary) is scanned for a reconnect
        # header. An IncompleteRead can leave a partial tag pending whose
        # declared size reaches into the next connection; that tag is
        # incomplete by boundary, so the scan still finds the fresh header
        # inside its would-be body and discards the stale partial tag.
        # A header split across chunks simply yields no (valid) candidate
        # yet, and the bytes wait for the next chunk.
        # Handle every reconnect present in this chunk, not just the first.
        # Multiple reconnects can arrive in one read after a burst of retries.
        while True:
            self._drain_tags(out)
            found = self._find_reconnect_header()
            if found is None:
                break
            idx, skip = found
            del self.buffer[:idx + skip]
            self.reconnects += 1
            self.pending_resync = True

        return bytes(out)

    def _partial_header_pending(self) -> bool:
        """True when the buffer ends with the start of an FLV header."""
        tail = bytes(self.buffer[-12:])
        i = tail.rfind(b"FLV")
        return i >= 0 and len(tail) - i < 13

    def _find_reconnect_header(self):
        """Return (index, header+PreviousTagSize0 length) or None.

        Tolerates the valid flag combinations (0, 1, 4, 5) and FLV headers
        longer than the usual 9 bytes. A candidate with too few bytes waits
        for the next chunk instead of being parsed as a tag.
        """
        start = 0
        while True:
            idx = self.buffer.find(b"FLV", start)
            if idx < 0:
                return None
            start = idx + 1
            if idx + 9 > len(self.buffer):
                return None  # wait for more bytes
            if self.buffer[idx + 4] & 0xFA:  # reserved flag bits must be zero
                continue
            offset = int.from_bytes(self.buffer[idx + 5:idx + 9], "big")
            if offset < 9:
                continue
            if idx + offset + 4 > len(self.buffer):
                return None  # wait for the full header + PreviousTagSize0
            if self.buffer[idx + offset:idx + offset + 4] != b"\x00\x00\x00\x00":
                continue
            return idx, offset + 4

    def _header_at_start_pending_or_valid(self) -> bool:
        """True when the buffer starts with a valid or still-undecidable
        FLV reconnect header. A definitely-invalid ``FLV`` prefix is garbage
        for the resync path, not a header to wait on forever."""
        if bytes(self.buffer[:3]) != b"FLV":
            return False
        if len(self.buffer) < 9:
            return True
        if self.buffer[4] & 0xFA:
            return False
        offset = int.from_bytes(self.buffer[5:9], "big")
        if offset < 9:
            return False
        if len(self.buffer) < offset + 4:
            return True
        return self.buffer[offset:offset + 4] == b"\x00\x00\x00\x00"

    def _note_avc_config(self, tag: bytearray):
        """Remember the first AVC decoder config and flag any later change.

        An FLV video tag's data is: 1 byte frame/codec id, 1 byte packet type,
        3 bytes composition time, then the payload. Packet type 0 is an
        AVCDecoderConfigurationRecord (SPS/PPS). ffmpeg's MP4 muxer writes
        extradata only once, so a changed config cannot be stream-copied.
        """
        if (
            len(tag) >= 20
            and tag[0] == 9            # video tag
            and tag[11] == 0x17        # keyframe + AVC
            and tag[12] == 0x00        # AVC sequence header
        ):
            avcc = bytes(tag[16:-4])
            if self.first_avcc is None:
                self.first_avcc = avcc
            elif avcc != self.first_avcc:
                self.avc_config_changed = True

    @staticmethod
    def _is_plausible_boundary(data) -> bool:
        """True when bytes start at a plausible FLV tag or header boundary."""
        if len(data) >= 3 and bytes(data[:3]) == b"FLV":
            return True
        if len(data) >= 11 and data[0] in (8, 9, 18):
            size = (data[1] << 16) | (data[2] << 8) | data[3]
            return size <= _MAX_TAG_DATA_SIZE
        return False

    def _drain_tags(self, out: bytearray):
        """Rewrite and emit every complete tag currently in the buffer."""
        while len(self.buffer) >= 11:
            # A reconnect header at a tag boundary belongs to the caller:
            # consuming it here as garbage would lose the resync splice.
            if self._header_at_start_pending_or_valid():
                break
            # Recover from a desynchronised byte stream instead of trusting a
            # random byte as a ~5 MB tag size and stalling forever.
            data_size = (self.buffer[1] << 16) | (self.buffer[2] << 8) | self.buffer[3]
            if self.buffer[0] in (8, 9, 18) and data_size <= _MAX_TAG_DATA_SIZE:
                pass  # plausible tag header: process it below
            else:
                # Scan for the next plausible boundary in ONE pass. Dropping a
                # byte at a time is O(n^2) in memmoves when a corrupt size makes
                # the buffer grow to megabytes. Advancing directly to the next
                # candidate is byte-for-byte equivalent to the old loop.
                candidate = -1
                search_from = 1
                end = len(self.buffer) - 10  # last start that still has 11 bytes
                while search_from < end:
                    hits = [
                        self.buffer.find(bytes((tag_type,)), search_from, end)
                        for tag_type in (8, 9, 18)
                    ]
                    hits = [hit for hit in hits if hit >= 0]
                    if not hits:
                        break
                    hit = min(hits)
                    size = (
                        (self.buffer[hit + 1] << 16)
                        | (self.buffer[hit + 2] << 8)
                        | self.buffer[hit + 3]
                    )
                    if size <= _MAX_TAG_DATA_SIZE:
                        candidate = hit
                        break
                    search_from = hit + 1
                # A validated reconnect header ahead of the next plausible
                # tag boundary belongs to the caller, not to resync: stop
                # here and let feed() discard up to the header and splice.
                found = self._find_reconnect_header()
                if found is not None and (candidate < 0 or found[0] < candidate):
                    break
                if candidate > 0:
                    del self.buffer[:candidate]
                else:
                    # No plausible boundary in the buffered bytes. The old
                    # loop dropped one byte until fewer than 11 remained, i.e.
                    # it kept the last 10 bytes. Do that in one operation so a
                    # long garbage run cannot cause O(n^2) memmoves.
                    if len(self.buffer) > 10:
                        del self.buffer[: len(self.buffer) - 10]
                    else:
                        break
                continue
            total = 11 + data_size + 4  # tag header + data + PreviousTagSize
            if len(self.buffer) < total:
                break
            # A valid FLV header strictly inside this tag's span is either
            # payload bytes (a complete tag whose data happens to contain
            # the pattern) or the start of a reconnect that a stale partial
            # tag's declared size reaches into. Look ahead: if consuming
            # this tag leaves a plausible tag/header boundary, it is
            # payload; otherwise treat it as a reconnect and let feed()
            # discard up to the header (shipped near-complete-tag tests).
            if self.buffer.find(b"FLV", 1, total) != -1:
                found = self._find_reconnect_header()
                if found is not None and 0 < found[0] < total:
                    remainder = self.buffer[total:]
                    if remainder and not self._is_plausible_boundary(remainder):
                        break
            tag = bytearray(self.buffer[:total])
            del self.buffer[:total]

            self._note_avc_config(tag)

            ts = (tag[4] << 16) | (tag[5] << 8) | tag[6] | (tag[7] << 24)
            # Splice/bump decisions are per tag type: audio and video tags
            # legitimately share a timestamp (V0/A0, V40/A40), and only a
            # same-type regression, equality or oversized forward jump
            # means the timeline actually jumped.
            prev_type_ts = self.last_ts_by_type.get(tag[0])
            adjusted = ts + self.ts_offset
            if self.pending_resync:
                # New connection: its clock restarts at 0. Force this first tag
                # onto the existing timeline regardless of its timestamp.
                self.ts_offset = self.last_ts + self.step_ms - ts
                adjusted = self.last_ts + self.step_ms
                self.pending_resync = False
                self.splices += 1
                if self.on_splice:
                    self.on_splice(self.splices)
            elif prev_type_ts is not None and (
                adjusted < prev_type_ts or adjusted - prev_type_ts > self.gap_ms
            ):
                # Shift this whole segment by a constant offset rather than
                # rewriting every tag to last_ts + step_ms: the latter keeps the
                # timeline continuous but stretches playback to ~half
                # speed when TikTok starts a stream with a large timestamp.
                anchor = max(self.last_ts, prev_type_ts)
                self.ts_offset = anchor + self.step_ms - ts
                adjusted = anchor + self.step_ms
                self.splices += 1
                if self.on_splice:
                    self.on_splice(self.splices)
            adjusted = max(0, adjusted)
            # Several tags of the same type can share a timestamp after a
            # reconnect (script tag, AVC sequence header, first frame).
            # Never emit duplicate DTS for one type.
            if prev_type_ts is not None and adjusted <= prev_type_ts:
                self.ts_offset += prev_type_ts + self.step_ms - adjusted
                adjusted = prev_type_ts + self.step_ms
            self.last_ts_by_type[tag[0]] = adjusted
            self.last_ts = max(self.last_ts, adjusted)
            tag[4] = (adjusted >> 16) & 0xFF
            tag[5] = (adjusted >> 8) & 0xFF
            tag[6] = adjusted & 0xFF
            tag[7] = (adjusted >> 24) & 0xFF
            out.extend(tag)
            self.tag_count += 1

    def finish(self) -> bytes:
        """Emit any complete tags still held in the buffer.

        Passthrough bytes are returned untouched. For FLV, drain by tag
        boundary (handling a reconnect header at a boundary or inside a
        trailing incomplete tag) so complete tags held behind a partial
        header tail are not dropped at end of stream. The FLV header is
        emitted first when nothing has emitted it yet.
        """
        if self.passthrough:
            out_passthrough = bytes(self.buffer)
            self.buffer.clear()
            return out_passthrough
        out = bytearray()
        if not self.header_done:
            if len(self.buffer) >= 9 and bytes(self.buffer[:3]) == b"FLV":
                out.extend(self.buffer[:9])
                del self.buffer[:9]
                self.header_done = True
            elif self.buffer and bytes(self.buffer[:3]) != b"FLV"[:len(self.buffer)]:
                # Short non-FLV tail (<9 bytes): preserve it like passthrough.
                out.extend(self.buffer)
                self.buffer.clear()
                return bytes(out)
            else:
                self.buffer.clear()
                return bytes(out)
        if not self.first_tag_size_done:
            if len(self.buffer) >= 4:
                out.extend(self.buffer[:4])
                del self.buffer[:4]
                self.first_tag_size_done = True
            else:
                self.buffer.clear()
                return bytes(out)
        while self.buffer:
            before = len(self.buffer)
            self._drain_tags(out)
            if len(self.buffer) == before:
                # Stuck on an incomplete/garbage tail: a validated header
                # in the remainder starts a final segment worth draining;
                # anything else is a truncated tail to drop.
                found = self._find_reconnect_header()
                if found is None:
                    break
                idx, skip = found
                del self.buffer[:idx + skip]
                self.reconnects += 1
                self.pending_resync = True
                continue
            if not self.buffer:
                break
            # _drain_tags stopped at a header boundary; loop to let the
            # no-progress branch above consume it, or exit when drained.
            if self._header_at_start_pending_or_valid():
                found = self._find_reconnect_header()
                if found is None:
                    break
                idx, skip = found
                del self.buffer[:idx + skip]
                self.reconnects += 1
                self.pending_resync = True
        self.buffer.clear()
        return bytes(out)


@dataclass
class RecordingStats:
    username: str = ""
    room_id: str | None = None
    output_file: str = ""
    elapsed: float = 0.0
    bytes_written: int = 0
    status: str = "idle"  # idle | starting | recording | converting | done | error | stopped
    message: str = ""
    started_at: float = 0.0
    live_url_index: int = 0
    live_url_total: int = 0


class RecordingJob:
    def __init__(
        self,
        username: str = "",
        live_url: str = "",
        room_id: str | None = None,
        mode: str = "manual",
        automatic_interval: int = 5,
        output_dir: str = "",
        duration: int | None = None,
        proxy=None,
        cookies=None,
        device_id=None,
        bitrate: str | None = None,
        ffmpeg_path: str = "ffmpeg",
        use_telegram: bool = False,
        use_tikrec: bool = True,
        min_free_gb: float = 0.0,
        stall_timeout: float = 30.0,
        encoder: str = "auto",
        profile=None,    # shared BrowserProfile (identity only)
        pacing=None,     # shared RequestPacer (never sleeps for us)
        default_timeout=None,  # request_timeout_s setting (API calls only)
        on_event=None,   # fn(kind: str, payload: dict)
        on_stats=None,   # fn(stats: RecordingStats)
        prefetched_streams=None,
        prefetched_at: float = 0.0,
    ):
        self.username = (username or "").strip().lstrip("@")
        self.live_url = (live_url or "").strip()
        self.room_id = (room_id or "").strip() or None
        self.mode = mode
        self.automatic_interval = max(1, int(automatic_interval or 5))
        self.output_dir = output_dir or ""
        self.duration = duration  # seconds or None
        self.proxy = proxy or None
        self.cookies = cookies
        self.device_id = device_id
        self.bitrate = bitrate or None
        self.ffmpeg_path = ffmpeg_path or "ffmpeg"
        self.use_telegram = bool(use_telegram)
        self.use_tikrec = bool(use_tikrec)
        self.min_free_gb = max(0.0, float(min_free_gb or 0))
        self.stall_timeout = max(5.0, float(stall_timeout or 30))
        self.encoder = encoder or "auto"
        self.profile = profile
        self.pacing = pacing
        self.default_timeout = default_timeout
        self.on_event = on_event
        self.on_stats = on_stats
        self.prefetched_streams = list(prefetched_streams) if prefetched_streams else None
        self.prefetched_at = float(prefetched_at or 0.0)

        self.stop_event = threading.Event()
        self._start_lock = threading.Lock()
        self._api_lock = threading.Lock()
        self.thread: threading.Thread | None = None
        self.stats = RecordingStats(username=self.username, room_id=self.room_id)
        self._start_time: float = 0.0
        self._finished_sent = False
        self._last_push = 0.0
        # Kept on the job so request_stop() can interrupt pacing/backoff waits
        # inside the active API client instead of waiting out the full sleep.
        self._api_client = None

    # -- helpers ---------------------------------------------------------
    def _emit(self, kind: str, **payload):
        try:
            if self.on_event:
                self.on_event(kind, payload)
        except Exception:
            pass

    def _push_stats(self):
        try:
            if self.on_stats:
                self.on_stats(self.stats)
        except Exception:
            pass

    def _reset_session_stats(self, status: str, message: str = "") -> None:
        """Clear per-session counters before a new attempt or a watch-idle wait.

        The stats object is reused for the job's whole life (automatic mode
        watches/rechecks indefinitely). Without a reset, a finished session's
        elapsed/bytes/output_file leak into the next attempt: the UI then
        shows a phantom session stuck at STARTING with the old recording's
        numbers long after the live stream actually ended.
        """
        self.stats.status = status
        self.stats.message = message
        self.stats.elapsed = 0
        self.stats.bytes_written = 0
        self.stats.started_at = 0.0
        self.stats.output_file = ""
        self._push_stats()

    def _wait_jittered(self, seconds: float, spread: float = 0.25, low: float | None = None) -> bool:
        """Cooperative jittered wait; True means a stop was requested."""
        try:
            base = max(0.0, float(seconds))
        except (TypeError, ValueError):
            base = 0.0
        spread = min(1.0, max(0.0, float(spread)))
        lower = 1.0 - spread if low is None else max(0.0, float(low))
        delay = base * random.uniform(lower, 1.0 + spread)
        return self.stop_event.wait(delay)

    def _api(self, proxy_override="__unset__"):
        _ensure_src_path()
        from core.tiktok_api import TikTokAPI
        proxy = self.proxy if proxy_override == "__unset__" else proxy_override
        kwargs = dict(
            proxy=proxy,
            cookies=self.cookies,
            device_id=self.device_id,
            use_tikrec=self.use_tikrec,
        )
        extras = {}
        if self.profile is not None:
            extras["profile"] = self.profile
        if self.pacing is not None:
            extras["pacing"] = self.pacing
        if self.default_timeout is not None:
            extras["default_timeout"] = self.default_timeout

        # Decide from the signature rather than catching TypeError from the
        # whole constructor: the latter also hides genuine constructor bugs and
        # silently drops profile/pacing even on builds that do support them.
        try:
            params = inspect.signature(TikTokAPI).parameters
        except (TypeError, ValueError):
            params = {}
        accepts_var_kw = any(
            p.kind is inspect.Parameter.VAR_KEYWORD for p in params.values()
        )

        def supported(name: str) -> bool:
            return accepts_var_kw or name in params

        if not supported("profile"):
            extras.pop("profile", None)
        if not supported("pacing"):
            extras.pop("pacing", None)
        if not supported("default_timeout"):
            extras.pop("default_timeout", None)
        return TikTokAPI(**kwargs, **extras)

    def _set_api(self, api):
        with self._api_lock:
            old = getattr(self, "_api_client", None)
            self._api_client = api
            return old

    def _clear_api(self, api) -> None:
        with self._api_lock:
            if getattr(self, "_api_client", None) is api:
                self._api_client = None

    def _shutdown_api(self):
        """Interrupt pacing/backoff waits in the currently active API client.

        Kept deliberately lightweight: request_stop() calls this from the GUI
        thread to wake in-flight waits, without tearing down sockets that the
        recorder thread may still be using.
        """
        with self._api_lock:
            api = getattr(self, "_api_client", None)
        if api is None:
            return
        try:
            shutdown = getattr(api, "shutdown", None)
            if callable(shutdown):
                shutdown()
        except Exception:
            pass

    def _close_api(self, api):
        """Best-effort full teardown of an API client that will not be reused.

        ``shutdown()`` only sets a stop event; ``close()`` releases the HTTP
        sessions. Both are optional on older/alternative API implementations,
        so each is guarded independently and failures are never fatal.
        """
        if api is None:
            return
        shutdown = getattr(api, "shutdown", None)
        if callable(shutdown):
            try:
                shutdown()
            except Exception:
                pass
        close = getattr(api, "close", None)
        if callable(close):
            try:
                close()
            except Exception:
                pass

    def _build_output_path(self, user: str) -> str:
        # The display id comes from the API: never let it inject separators
        # into the capture path (the CLI recorder applies the same rule).
        user = _safe_user_component(user)
        stamp = time.strftime('%Y.%m.%d_%H-%M-%S', time.localtime())
        root = Path(self.output_dir) if self.output_dir else Path(".")
        if self.output_dir:
            # One folder per creator keeps the output tree browsable instead
            # of one flat pile of TK_<user>_<date> files from every account.
            root = Path(self.output_dir) / user
            root.mkdir(parents=True, exist_ok=True)
        base = f"TK_{user}_{stamp}"
        suffix = 0
        while True:
            extra = "" if suffix == 0 else f"_{suffix}"
            filename = f"{base}{extra}_flv.mp4"
            raw = root / filename
            final = Path(_renamed(str(raw), ".mp4"))
            honest = Path(_renamed(str(raw), ".flv"))
            sidecar = final.with_suffix(".json")
            thumbnail = final.with_suffix(".jpg")
            artifacts = (raw, final, honest, sidecar, thumbnail)
            if any(os.path.lexists(os.fspath(p)) or p.is_symlink() for p in artifacts):
                suffix += 1
                continue
            # Reserve exclusively when possible. A failed reservation check
            # falls back to the exclusive reservation in _record_stream; the
            # full output checks above still prevent known collisions.
            try:
                fd = os.open(os.fspath(raw), os.O_CREAT | os.O_EXCL | os.O_WRONLY)
                os.close(fd)
            except FileExistsError:
                suffix += 1
                continue
            except OSError:
                # Do not silently pick an existing output on permission errors.
                raise
            return str(raw) if self.output_dir else filename

    # -- public ----------------------------------------------------------
    def start(self):
        with self._start_lock:
            if self.thread and self.thread.is_alive():
                return
            # A job object may be started again for a new session: clear all
            # per-run state so stale stats or a spent "finished" flag cannot leak.
            self.stop_event.clear()
            self._finished_sent = False
            self._last_push = 0.0
            with self._api_lock:
                self._api_client = None
            fresh = RecordingStats(username=self.username, room_id=self.room_id)
            self.stats.__dict__.update(fresh.__dict__)
            self.thread = threading.Thread(target=self._run, daemon=True, name=f"rec-{self.username or self.room_id}")
            # Start before releasing the same lock request_stop() uses, so a
            # concurrent stop cannot be erased or land in a pre-start gap.
            self.thread.start()

    def request_stop(self) -> bool:
        """Ask the job to stop. Returns True when a stop was actually requested."""
        with self._start_lock:
            running = self.is_running()
            # Set the event unconditionally: a stop arriving in the small window
            # before the worker becomes alive must still be recorded.
            self.stop_event.set()
        if not running:
            return False
        # Wake the API's cooperative waits now; otherwise the recorder can stay
        # stuck in pacing/backoff sleeps long after the watchdog fired.
        self._shutdown_api()
        # Report "stopping" right away so the UI never claims it is still recording.
        if self.stats.status in ("starting", "recording"):
            self.stats.status = "stopping"
            self.stats.message = "Stopping…"
            self._push_stats()
        return True

    def stop(self):
        self.request_stop()

    def is_running(self) -> bool:
        return bool(self.thread and self.thread.is_alive())

    def _finish(self, file: str | None = None):
        """Emit the finished event exactly once, whatever path ended the job."""
        if self._finished_sent:
            return
        self._finished_sent = True
        payload = {"stats": self.stats}
        if file:
            payload["file"] = file
        self._emit("finished", **payload)

    def _session_done(self, file: str | None = None):
        """One recording session ended.

        In automatic mode the job keeps watching after a session, so emitting
        ``finished`` here would make the UI think the whole job is done after
        the first recording. Emit a per-session event instead; ``finished`` is
        reserved for the job actually exiting.
        """
        if self.mode != "automatic":
            self._finish(file=file)
            return
        payload = {"stats": self.stats, "file": file}
        self._emit("session_saved", **payload)

    # -- main loop -------------------------------------------------------
    def _run(self):
        self.stats.status = "starting"
        self.stats.message = "Resolving stream…"
        self._push_stats()
        try:
            if self.mode == "automatic":
                self._run_automatic()
            else:
                self._run_once()
        except Exception as e:
            if self.stop_event.is_set():
                # Closing a stream during a requested stop commonly surfaces as
                # a connection/generator error; that is a clean stop, not a bug.
                self.stats.status = "stopped"
                self.stats.message = "Stopped by user"
                self._emit("log", message=f"Stopped: {e}")
            else:
                self.stats.status = "error"
                self.stats.message = str(e)
                self._emit("error", message=str(e))
        finally:
            # The API is no longer used on any exit path: release its sessions,
            # not just its pacing event. request_stop() still uses the lighter
            # _shutdown_api() for cross-thread stop signalling.
            api = self._set_api(None)
            self._close_api(api)
            # Every exit path must land on a terminal status and emit "finished",
            # otherwise the UI keeps believing the job is still running.
            if self.stats.status in ("starting", "recording", "stopping"):
                stopped = self.stop_event.is_set()
                self.stats.status = "stopped" if stopped else "error"
                self.stats.message = "Stopped" if stopped else "Recording ended unexpectedly"
            self._push_stats()
            if self.mode == "automatic":
                # Sessions were already reported via session_saved; a final
                # "finished" here would be counted as one extra recording.
                self._emit("job_ended", stats=self.stats)
            else:
                self._finish()

    def _run_automatic(self):
        _ensure_src_path()
        from utils.custom_exceptions import LiveNotFound, UserLiveError
        self._emit("log", message=f"Automatic mode: watching @{self.username} every {self.automatic_interval} min")
        while not self.stop_event.is_set():
            try:
                self._run_once()
                if self.stop_event.is_set():
                    break
                # _run_once returns after a recording finished; keep watching.
                # Clear the finished session's counters/status first so the UI
                # does not keep showing a phantom STARTING session (with the
                # old elapsed/bytes) while we wait for the next live.
                self._reset_session_stats("idle", "Waiting for next live…")
                self._emit("log", message=f"Waiting ~{self.automatic_interval} min before recheck…")
                if self._wait_jittered(self.automatic_interval * 60, spread=0.25, low=0.8):
                    break
            except (UserLiveError, LiveNotFound) as ex:
                # Watching, not starting: no session is in progress, and any
                # previous session's counters must not linger in the UI.
                self._reset_session_stats("idle", str(ex))
                self._emit("log", message=f"{ex} — retry in ~{self.automatic_interval} min")
                if self._wait_jittered(self.automatic_interval * 60, spread=0.25, low=0.8):
                    break
            except Exception as ex:
                self._reset_session_stats("idle", str(ex))
                self._emit("log", message=f"Automatic loop error: {ex}")
                if self._wait_jittered(60, spread=0.25, low=0.8):
                    break
        # A stop requested after a failed session is still a stop, not a stale
        # "error"; an unattended failure without a stop stays an error.
        if self.stop_event.is_set() or self.stats.status not in ("done", "error"):
            self.stats.status = "stopped"
            self.stats.message = "Stopped"
            self._push_stats()

    def _run_once(self):
        _ensure_src_path()
        from utils.custom_exceptions import LiveNotFound, UserLiveError

        if self.stop_event.is_set():
            return
        # Every attempt starts from clean counters: STARTING must mean "this
        # attempt is resolving right now", never a previous session's numbers.
        self._reset_session_stats("starting", "Resolving stream…")
        api = None
        # Each automatic iteration owns a complete API session. Release any
        # prior client before constructing its replacement.
        previous = self._set_api(None)
        self._close_api(previous)
        try:
            api = self._api()
            self._set_api(api)

            user = self.username or None
            room_id = self.room_id
            url = self.live_url or None

            if url and not user and not room_id:
                user, room_id = api.get_room_and_user_from_url(url)
            if not user and room_id:
                try:
                    user = api.get_user_from_room_id(room_id)
                except Exception:
                    user = self.username or user
            if not room_id and user:
                room_id = api.get_room_id_from_user(user)

            if not room_id:
                raise UserLiveError("Could not resolve room — user may have never been live.")
            if not user:
                user = self.username or "unknown"

            self.stats.username = user
            self.stats.room_id = room_id

            # Direct connection for download if proxy was used for checks.
            # Construct replacement first; only then close the old client.
            if self.proxy:
                try:
                    new_api = self._api(proxy_override=None)
                except Exception as exc:
                    # Explicit fallback: use the already working proxy client,
                    # never silently claim a direct connection was established.
                    self._emit(
                        "error",
                        message=(
                            "Direct download connection could not be created; "
                            f"continuing with proxy ({type(exc).__name__})."
                        ),
                    )
                else:
                    self._close_api(api)
                    api = new_api
                    self._set_api(api)
                    if self.stop_event.is_set():
                        self._shutdown_api()
                        return

            if self.stop_event.is_set():
                return

            # One resolver call replaces is_room_alive() + get_live_url_candidates()
            # and their two separate room/info requests. Reuse fresh prefetched
            # streams from an immediately preceding live check when available.
            live_urls = []
            used_prefetch = False
            if (
                self.prefetched_streams
                and self.prefetched_at > 0
                and (time.time() - self.prefetched_at) <= 30.0
            ):
                live_urls = _usable_stream_urls(self.prefetched_streams)
                used_prefetch = bool(live_urls)
                self.prefetched_streams = None

            if not live_urls:
                if self.stop_event.is_set():
                    return
                alive, _payload, streams = api.resolve_stream(room_id, user=user)
                if not alive:
                    raise UserLiveError(f"@{user} is not live right now.")
                live_urls = _usable_stream_urls(streams)
            if not live_urls:
                raise LiveNotFound("Unable to retrieve live stream URL.")
            self.stats.live_url_total = len(live_urls)

            output = self._build_output_path(user)
            self.stats.output_file = output
            if self.stop_event.is_set():
                return
            self._emit("log", message=f"Recording @{user} → {Path(output).name} (1/{len(live_urls)} streams)")
            try:
                self._record_stream(api, user, room_id, live_urls, output)
            except LiveNotFound:
                if not used_prefetch or self.stop_event.is_set():
                    raise
                alive, _payload, streams = api.resolve_stream(room_id, user=user)
                if not alive:
                    raise UserLiveError(f"@{user} is not live right now.")
                fresh_urls = _usable_stream_urls(streams)
                if not fresh_urls:
                    raise
                self.stats.live_url_total = len(fresh_urls)
                output = self._build_output_path(user)
                self.stats.output_file = output
                self._record_stream(api, user, room_id, fresh_urls, output)
        finally:
            if api is not None:
                self._close_api(api)

    def _record_stream(self, api, user, room_id, live_urls, output):
        _ensure_src_path()
        from utils.custom_exceptions import LiveNotFound

        # Defence in depth (callers already filter resolver streams): an
        # HLS playlist or RTMP URL must never be recorded as FLV bytes.
        live_urls = _usable_stream_urls(live_urls)
        min_stream_bytes = 4096
        # One timer for the whole session. stats.elapsed must agree with the
        # started_at recorded once below, even when recording rotates CDNs.
        session_start = time.time()
        self._start_time = session_start
        self.stats.status = "recording"
        self.stats.message = "Recording…"
        self.stats.started_at = session_start
        self.stats.elapsed = 0
        self.stats.bytes_written = 0
        self._push_stats()
        last_disk_check = 0.0
        # A duration/disk limit ends the whole job; a stall only rotates CDNs
        # unless the room check confirms the creator actually ended the live.
        abort_job = False
        stream_dead = False
        # Stall room-checks since a candidate last delivered a usable
        # (>= min_stream_bytes) segment. Bounds how long an ended live can
        # keep the session alive when its room check never says "offline".
        stall_checks_since_segment = 0
        # Accumulated across CDN retries and rotations: any changed AVC config
        # forces a full re-encode at conversion time.
        avc_config_changed = False
        splice_count = 0
        reconnect_count = 0
        # One normalizer (and one output file) for the whole session. Rotating
        # to another CDN appends the next segment onto this timeline instead
        # of truncating everything already captured.
        normalizer = FlvTimestampNormalizer()
        session_bytes_written = 0

        for index, live_url in enumerate(live_urls, start=1):
            if self.stop_event.is_set():
                break
            self.stats.live_url_index = index
            self._emit("log", message=f"Trying stream {index}/{len(live_urls)}…")
            buffer_size = _RECORD_FLUSH_BYTES
            buffer = bytearray()
            cdn_bytes_written = 0
            splices_before = normalizer.splices
            reconnects_before = normalizer.reconnects
            avc_changed_before = normalizer.avc_config_changed
            # Per-CDN timer, used only for stall detection.
            last_chunk_ts = time.time()
            # Bounded transport retry budget for this CDN. A CDN that yields a
            # chunk and then fails on every reconnect must still rotate, so the
            # budget is per-CDN rather than reset by individual chunks.
            network_retries = 0
            retry_cap_hit = False
            # Error/stall terminations rotate to the next candidate even
            # after a usable segment; only a clean EOF (or a confirmed
            # live end) finishes straight to conversion. See the outer
            # loop decision at the bottom of this candidate iteration.
            rotate_to_next = False
            stop_this = False
            stream_ended = False

            Path(output).parent.mkdir(parents=True, exist_ok=True)
            io_error = None
            stream_error = None
            try:
                # First CDN creates/truncates the capture; later CDNs append so
                # a rotation never erases frames already recorded.
                with open(output, "wb" if index == 1 else "ab") as out_file:
                    try:
                        # While bytes arrive the stream itself is the liveness
                        # signal, so we never poll the API mid-recording; only
                        # a stall longer than stall_timeout triggers one
                        # liveness check (see _mark_stalled). Both limits must
                        # be re-evaluated for every chunk: a live generator
                        # keeps control inside the ``for`` loop indefinitely, so
                        # checks placed outside it run only once per CDN.
                        def _disk_limit_reached() -> bool:
                            nonlocal last_disk_check
                            if self.min_free_gb <= 0:
                                return False
                            now = time.time()
                            if now - last_disk_check < 30:
                                return False
                            last_disk_check = now
                            try:
                                free = shutil.disk_usage(Path(output).parent).free / (1024 ** 3)
                            except OSError:
                                return False
                            if free >= self.min_free_gb:
                                return False
                            self._emit("log", message=f"Low disk space ({free:.1f} GB) — stopping.")
                            self.stats.message = "Stopped: low disk space"
                            self.stop_event.set()
                            return True

                        def _room_still_live() -> bool | None:
                            """Best-effort liveness check used only after a stall.

                            While bytes flow the stream itself is the liveness
                            signal and the API is never polled. Once data has
                            stopped for ``stall_timeout``, one room check
                            distinguishes "creator ended the live" (finish now)
                            from "this CDN is wedged" (rotate).

                            Returns True (live), False (ended) or None
                            (unknown: the check could not answer, e.g. a
                            TikTok challenge). A client with no resolver at
                            all keeps the legacy assume-live behaviour.

                            A still-live answer may carry freshly signed
                            stream URLs: replace the remaining (stale)
                            candidates with them so the rotation below
                            reconnects to a signed URL that can still work.
                            This runs only at this stall decision point, so
                            refreshing cannot loop on its own; already-tried
                            URLs are excluded.
                            """
                            resolve = getattr(api, "resolve_stream", None)
                            if not callable(resolve):
                                return True
                            try:
                                result = resolve(room_id, user=user)
                                alive = result[0] if isinstance(result, (tuple, list)) else result
                            except Exception:
                                return None
                            if alive and isinstance(result, (tuple, list)) and len(result) > 2:
                                fresh = _usable_stream_urls(result[2])
                                tried = set(live_urls[:index])
                                fresh = [url for url in fresh if url not in tried]
                                if fresh:
                                    live_urls[index:] = fresh
                                    self.stats.live_url_total = len(live_urls)
                            return bool(alive)

                        def _mark_stalled() -> bool:
                            """True when the stall means the recording should finish.

                            A confirmed-offline room always finishes. Repeated
                            stalls with no usable segment delivered in between
                            also finish (after a tighter bound for unknown
                            answers): otherwise every remaining dead candidate
                            costs another full read timeout while the UI keeps
                            showing recording/live long after the stream ended.
                            A stall after a healthy segment does not count
                            toward that bound: the caller stops this
                            candidate and the outer loop finishes to
                            conversion with the usable capture (the shipped
                            v7.9.8 semantics pinned by
                            test_stuck_live_indicators). Per-CDN HTTP
                            errors (403/429/5xx), by contrast, rotate.
                            """
                            nonlocal stream_dead, stall_checks_since_segment, rotate_to_next
                            state = _room_still_live()
                            if state is False:
                                stream_dead = True
                                self._emit("log", message="Live stream ended — saving the recording…")
                                return True
                            if cdn_bytes_written >= min_stream_bytes:
                                return False
                            stall_checks_since_segment += 1
                            if state is None and stall_checks_since_segment >= _MAX_STALL_CHECKS_UNKNOWN:
                                stream_dead = True
                                self._emit("log", message="Stream silent and live status unconfirmed — saving the recording…")
                                return True
                            if state is True and stall_checks_since_segment >= _MAX_STALL_CHECKS_ALIVE:
                                stream_dead = True
                                self._emit("log", message="Stream silent on multiple candidates — saving the recording…")
                                return True
                            rotate_to_next = True
                            return False

                        def _handle_http_status(ex) -> bool:
                            """Classify HTTP failures from the CDN stream.

                            404/410 means the live is gone (creator ended it
                            or the signed URL died with it): finish now and
                            convert what was captured, exactly like a
                            confirmed dead room. 403 (expired signature),
                            429 and 5xx are per-CDN problems: rotate to the
                            next candidate, whose buffered-capture handling
                            still converts everything already recorded if
                            every CDN fails. Other statuses stay fatal.
                            """
                            nonlocal stream_dead, stop_this, rotate_to_next
                            status = _http_error_status(ex)
                            if status in (404, 410):
                                if session_bytes_written < min_stream_bytes and index < len(live_urls):
                                    # Nothing captured from this candidate yet:
                                    # its URL may simply be stale while the
                                    # live continues on the next CDN.
                                    self._emit("log", message=f"Stream returned HTTP {status} — trying next stream…")
                                    rotate_to_next = True
                                    stop_this = True
                                    return True
                                stream_dead = True
                                stop_this = True
                                self._emit("log", message=f"Live stream ended (HTTP {status}) — saving the recording…")
                                return True
                            if status in (403, 429) or (status is not None and 500 <= status <= 599):
                                self._emit("log", message=f"Stream returned HTTP {status} — trying next stream…")
                                rotate_to_next = True
                                stop_this = True
                                return True
                            return False

                        def _handle_network_error(ex) -> None:
                            """Retry a transient transport/TLS failure in place.

                            ``stop_this`` ends this CDN (never aborts the job),
                            and the cap guarantees a bounded number of retries.
                            Details stay out of user-facing logs: raw TLS error
                            strings can contain certificate/record hex.
                            """
                            nonlocal network_retries, retry_cap_hit, stop_this
                            network_retries += 1
                            label = ("TLS connection interrupted" if _is_ssl_error(ex)
                                     else "Network hiccup")
                            self._emit(
                                "debug",
                                message=f"{type(ex).__name__}: {str(ex)[:160]}",
                            )
                            if _is_ssl_error(ex):
                                # A bad-record-MAC / TLS alert can poison the
                                # pooled connection. Rebuild the API sessions
                                # (same identity/cookies/proxy) before retrying
                                # or rotating so the next attempt starts clean.
                                refresh = getattr(api, "_refresh_http_sessions", None)
                                if callable(refresh):
                                    try:
                                        refresh()
                                    except Exception:
                                        pass
                            if network_retries >= _MAX_NETWORK_RETRIES:
                                self._emit(
                                    "log",
                                    message=(
                                        f"{label} {network_retries} times — "
                                        "trying next stream…"
                                    ),
                                )
                                # Accumulated retries can exceed min_stream_bytes
                                # even though the CDN never delivered a healthy
                                # stream. Mark the cap so the outer loop rotates
                                # to the next CDN; already-captured frames stay
                                # in the file and the next segment is appended.
                                retry_cap_hit = True
                                stop_this = True
                                return
                            self._emit(
                                "log",
                                message=(
                                    f"{label} — reconnecting… "
                                    f"({network_retries}/{_MAX_NETWORK_RETRIES})"
                                ),
                            )
                            if time.time() - last_chunk_ts >= self.stall_timeout:
                                if not _mark_stalled():
                                    self._emit("log", message="Stream stalled — trying next stream…")
                                stop_this = True
                                return
                            if self._wait_jittered(
                                _reconnect_delay(network_retries), spread=0.5, low=0.75
                            ):
                                stop_this = True

                        while not self.stop_event.is_set() and not stop_this:
                            try:
                                if _disk_limit_reached():
                                    stop_this = True
                                    break

                                for chunk in api.download_live_stream(live_url):
                                    if self.stop_event.is_set():
                                        stop_this = True
                                        break
                                    if _disk_limit_reached():
                                        stop_this = True
                                        break
                                    # Measure the gap before the new chunk resets
                                    # the timer: a trickling stream must not be
                                    # able to avoid CDN rotation.
                                    if time.time() - last_chunk_ts >= self.stall_timeout:
                                        if not _mark_stalled():
                                            self._emit("log", message=f"No data for {int(self.stall_timeout)}s — trying next stream…")
                                        stop_this = True
                                        break
                                    if chunk:
                                        fixed = normalizer.feed(chunk)
                                        if fixed:
                                            buffer.extend(fixed)
                                            cdn_bytes_written += len(fixed)
                                            session_bytes_written += len(fixed)
                                        last_chunk_ts = time.time()
                                    if len(buffer) >= buffer_size:
                                        # Clear first so a failed write cannot
                                        # leave bytes to be written twice in the
                                        # guaranteed tail flush below.
                                        pending = bytes(buffer)
                                        buffer.clear()
                                        out_file.write(pending)
                                    self.stats.elapsed = time.time() - session_start
                                    self.stats.bytes_written = session_bytes_written
                                    # throttle UI updates: push every ~0.5s
                                    self._push_stats_throttled()
                                    if self.duration and (time.time() - session_start) >= self.duration:
                                        self._emit("log", message=f"Duration limit reached ({self.duration}s).")
                                        self.stats.message = "Stopped: duration limit reached"
                                        stop_this = True
                                        abort_job = True
                                        break
                                else:
                                    stream_ended = True
                                if (
                                    not stop_this
                                    and not stream_ended
                                    and time.time() - last_chunk_ts >= self.stall_timeout
                                ):
                                    if not _mark_stalled():
                                        self._emit("log", message=f"No data for {int(self.stall_timeout)}s — trying next stream…")
                                    stop_this = True
                                if stream_ended or stop_this:
                                    break
                            except ConnectionError as ex:
                                if _handle_http_status(ex):
                                    continue
                                if not _is_retryable_network_error(ex):
                                    raise
                                _handle_network_error(ex)
                            except Exception as ex:
                                if _handle_http_status(ex):
                                    continue
                                # TLS/SSL, urllib3 and http.client failures are
                                # transient transport errors, not recording
                                # bugs. Only genuinely non-network errors stay
                                # fatal and are reported truthfully below.
                                if not _is_retryable_network_error(ex):
                                    raise
                                _handle_network_error(ex)
                    finally:
                        # Always persist buffered bytes, including when the loop
                        # exits via an exception. Later CDNs append to this same
                        # file, so buffered frames must reach disk here.
                        try:
                            tail = normalizer.finish()
                            if tail:
                                buffer.extend(tail)
                            if buffer:
                                out_file.write(bytes(buffer))
                            out_file.flush()
                        except Exception as ex:
                            # A write/OS failure is not a network hiccup: never
                            # silently rotate CDNs and claim a healthy capture.
                            io_error = ex
                        finally:
                            buffer.clear()
            except Exception as ex:
                stream_error = ex

            error = io_error or stream_error
            if error is not None:
                if self.stop_event.is_set():
                    # Teardown errors after a stop request are expected.
                    self._emit("log", message=f"Stream {index} ended while stopping: {error}")
                    break
                gone_status = _http_error_status(error) if io_error is None else None
                if gone_status in (404, 410):
                    # The live ended (or its URL died with it) after capture
                    # started. Finishing via the conversion block below
                    # saves the footage already recorded instead of leaving
                    # it as an easily-missed raw .flv next to the MP4s.
                    stream_dead = True
                    self.stats.bytes_written = session_bytes_written
                    self.stats.elapsed = time.time() - session_start
                    self._emit("log", message=f"Live stream ended (HTTP {gone_status}) — saving the recording…")
                    break
                kind = "Write/disk error" if io_error is not None else "Recording error"
                self.stats.status = "error"
                self.stats.message = f"{kind}: {error}"
                self._emit("log", message=f"Stream {index} error: {self.stats.message}")
                self._emit("error", message=self.stats.message)
                self._push_stats()
                # A partial capture must not masquerade as a finished MP4: the
                # recordings browser globs *.mp4 and would list it as completed.
                raw = Path(output)
                try:
                    if raw.exists() or raw.is_symlink():
                        honest = _unique_honest_flv_path(output)
                        if honest != raw:
                            raw.rename(honest)
                            self.stats.output_file = str(honest)
                except OSError as rename_error:
                    # Never delete the capture: if the honest FLV name cannot
                    # be used, quarantine it away from *.mp4 instead; leaving
                    # it in place still beats destroying the footage.
                    try:
                        quarantine = raw.with_name(raw.name + ".partial")
                        raw.rename(quarantine)
                        self.stats.output_file = str(quarantine)
                    except OSError as cleanup_error:
                        self._emit(
                            "error",
                            message=f"Could not preserve misnamed partial output {raw}: {cleanup_error}",
                        )
                    self._emit(
                        "log",
                        message=f"Could not preserve raw FLV as .flv; quarantined if possible: {rename_error}",
                    )
                return

            avc_config_changed = avc_config_changed or normalizer.avc_config_changed
            splice_count = normalizer.splices
            reconnect_count = normalizer.reconnects
            splices_delta = normalizer.splices - splices_before
            reconnects_delta = normalizer.reconnects - reconnects_before
            if normalizer.avc_config_changed and not avc_changed_before:
                self._emit(
                    "log",
                    message=(
                        f"Stream {index} changed video encoding settings — "
                        "re-encoding so the clip stays playable."
                    ),
                )
            if splices_delta or reconnects_delta:
                parts = []
                if reconnects_delta:
                    parts.append(f"{reconnects_delta} CDN reconnect(s)")
                if splices_delta:
                    parts.append(f"{splices_delta} timestamp jump(s)")
                self._emit(
                    "log",
                    message=(
                        f"Repaired {' and '.join(parts)} in stream {index} — "
                        "playback will stay continuous."
                    ),
                )
            self.stats.bytes_written = session_bytes_written
            self.stats.elapsed = time.time() - session_start
            self._push_stats()

            if self.stop_event.is_set():
                self.stats.status = "stopped"
                if not self.stats.message.startswith("Stopped:"):
                    self.stats.message = "Stopped by user"
                self._push_stats()
                self._emit("log", message=f"Recording stopped: {Path(output).name}")
                break

            if abort_job:
                self.stats.status = "stopped"
                self._push_stats()
                self._emit("log", message=f"Recording stopped: {Path(output).name}")
                break

            if stream_dead:
                # The creator ended the live (confirmed by the stall-time room
                # check): finish with what was captured instead of rotating
                # through the remaining dead CDN candidates.
                break

            if retry_cap_hit or rotate_to_next:
                # This CDN exhausted its transport retry budget or returned
                # a per-CDN HTTP error (403/429/5xx). Rotate to the next
                # candidate regardless of how many usable bytes it
                # delivered; its segment is appended to the same capture
                # (and spliced onto one timeline) instead of replacing it.
                # When the candidates run out, the for-else below converts
                # whatever was captured (or reports LiveNotFound). A stall
                # after a usable segment does not rotate: it falls through
                # to the bytes>=min break below and converts.
                continue
            if cdn_bytes_written >= min_stream_bytes:
                break
            self._emit("log", message=f"Stream {index} returned only {cdn_bytes_written} bytes — trying next…")
        else:
            if self.stop_event.is_set():
                # All CDNs were exhausted at the same moment a stop arrived;
                # that is a clean stop, not "all CDNs failed".
                self.stats.status = "stopped"
                self.stats.message = "Stopped by user"
                self._push_stats()
                return
            # Every CDN was interrupted, but the spliced capture on disk may
            # still hold a long, usable recording. Preserve and convert it
            # rather than deleting frames the user already waited for.
            try:
                captured_bytes = Path(output).stat().st_size if Path(output).exists() else 0
            except OSError:
                captured_bytes = 0
            if captured_bytes >= min_stream_bytes:
                self._emit(
                    "log",
                    message="All streams were interrupted — saving the footage captured so far.",
                )
            else:
                try:
                    Path(output).unlink(missing_ok=True)
                except Exception:
                    pass
                raise LiveNotFound("Unable to retrieve live stream URL (all CDNs failed).")

        # Convert + optional telegram upload
        if Path(output).exists() and Path(output).stat().st_size >= min_stream_bytes:
            # Converting a partial capture is useful, but it must not rewrite a
            # user/disk/duration stop into a successful "done" recording.
            stopped = self.stop_event.is_set() or abort_job
            stop_reason = (
                self.stats.message
                if self.stats.message.startswith("Stopped:")
                else "Stopped by user"
            )
            self.stats.status = "converting"
            self.stats.message = "Converting to MP4…"
            self._push_stats()
            self._emit("log", message="Converting to MP4…")
            if avc_config_changed or splice_count or reconnect_count:
                final, converted = self._convert(
                    output,
                    force_reencode=avc_config_changed,
                    validate=True,
                )
            else:
                final, converted = self._convert(output)
            self.stats.output_file = final
            stopped = stopped or self.stop_event.is_set() or abort_job
            if converted:
                self.stats.status = "stopped" if stopped else "done"
                self.stats.message = (
                    f"{stop_reason} — saved: {Path(final).name}"
                    if stopped
                    else f"Saved: {Path(final).name}"
                )
                self._push_stats()
                self._session_done(file=final)
                self._emit("log", message=f"Recording finished: {final}")
                if self.use_telegram and not stopped:
                    self._telegram_upload(final)
            else:
                # Never report a raw FLV as a successful MP4.
                self.stats.status = "error"
                self.stats.message = f"Conversion failed; raw capture kept: {Path(final).name}"
                self._push_stats()
                self._emit("error", message=self.stats.message)
                self._session_done(file=final)
        else:
            try:
                Path(output).unlink(missing_ok=True)
            except Exception:
                pass
            if self.stats.status != "stopped":
                self.stats.status = "error"
                self.stats.message = "Stream ended with no data."
                self._push_stats()

    _last_push = 0.0

    def _push_stats_throttled(self):
        now = time.time()
        if now - getattr(self, "_last_push", 0) > 0.5:
            self._last_push = now
            self._push_stats()

    def _decode_ok(self, path: str) -> bool:
        """Decode the whole MP4 and reject H.264 bitstream errors.

        A stream copy of a stream whose SPS/PPS changed mid-recording still
        exits ffmpeg successfully and has a valid moov atom, so return code and
        file size alone are not enough to call the recording healthy.
        """
        markers = (
            "error while decoding", "first_mb_in_slice", "decode_slice_header",
            "cabac decode", "concealing", "corrupted", "invalid nal",
            "non-existing pps", "out of range",
        )
        try:
            from utils.ffmpeg import resolve_ffmpeg
            proc = subprocess.run(
                [resolve_ffmpeg(self.ffmpeg_path), "-v", "error", "-i", path,
                 "-f", "null", "-"],
                stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
                timeout=900, text=True, errors="replace",
                **_no_window_kwargs(),
            )
        except Exception:
            # Validation is a safety net; inability to run it must not turn a
            # successful conversion into a failure.
            return True
        stderr = (getattr(proc, "stderr", "") or "").lower()
        if proc.returncode != 0:
            return False
        return not any(marker in stderr for marker in markers)

    def _convert(
        self, output: str, force_reencode: bool = False, validate: bool = False
    ) -> tuple[str, bool]:
        """Return (final_path, converted_ok).

        ``force_reencode`` is required when a CDN reconnect changed the H.264
        decoder configuration: MP4 stores extradata once, so stream-copy would
        keep the first SPS/PPS and every later frame would decode with the
        wrong parameters. ``validate`` decodes the result and refuses to ship
        a file that still reports H.264 errors.

        On failure the raw capture is kept under an honest .flv name so an FLV
        is never served/reported as a completed MP4.
        """
        out_mp4 = _renamed(output, ".mp4")
        try:
            from utils.ffmpeg import MISSING_FFMPEG_MESSAGE, resolve_ffmpeg
            ffmpeg = resolve_ffmpeg(self.ffmpeg_path)
            video_args = ["-c", "copy"]
            if self.bitrate or force_reencode:
                from utils.encoder import resolve_encoder, encoder_args
                enc = resolve_encoder(self.encoder, ffmpeg)
                video_args = [
                    *encoder_args(enc, bitrate=self.bitrate), "-c:a", "copy"
                ]
                if force_reencode:
                    self._emit(
                        "log",
                        message="Re-encoding video after a stream change SPS/PPS update.",
                    )
            # +faststart moves the moov index to the front so browsers can seek
            # without downloading the entire recording first. +genpts is an
            # input option, so it must precede -i; -avoid_negative_ts stays
            # on the output side.
            cmd = [ffmpeg, "-hide_banner", "-loglevel", "error",
                   "-y", "-fflags", "+genpts", "-i", output,
                   "-avoid_negative_ts", "make_zero",
                   *video_args, "-movflags", "+faststart", out_mp4]
            try:
                proc = subprocess.run(
                    cmd, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=600,
                    **_no_window_kwargs(),
                )
            except OSError as exc:
                # WinError 2 on Windows is also raised as a plain OSError in
                # some launches; FileNotFoundError is its POSIX/Python form.
                if isinstance(exc, FileNotFoundError) or getattr(exc, "winerror", None) == 2:
                    raise RuntimeError(
                        f"ffmpeg could not be launched: {MISSING_FFMPEG_MESSAGE}"
                    ) from exc
                raise
            if (
                proc.returncode != 0
                or not Path(out_mp4).exists()
                or Path(out_mp4).stat().st_size == 0
            ):
                raise RuntimeError("ffmpeg produced no usable MP4")
            stderr = getattr(proc, "stderr", "") or ""
            if isinstance(stderr, bytes):
                stderr = stderr.decode("utf-8", "replace")
            if stderr.strip():
                self._emit("log", message=f"ffmpeg conversion notes: {stderr.strip()[:400]}")
            if validate and not self._decode_ok(out_mp4):
                raise RuntimeError("converted MP4 failed decode validation")
            source = Path(output)
            raw_flv = _unique_honest_flv_path(output)
            try:
                source.unlink(missing_ok=True)
            except OSError as unlink_error:
                # Conversion succeeded, but raw `_flv.mp4` must not remain
                # listed as a second completed MP4. Preserve it honestly as
                # FLV; if that also fails, at least move it out of *.mp4.
                renamed = False
                try:
                    if source.exists():
                        source.rename(raw_flv)
                        renamed = True
                except OSError:
                    try:
                        if source.exists():
                            source.rename(source.with_name(source.name + ".partial"))
                            renamed = True
                    except OSError:
                        pass
                if source.exists() and not renamed:
                    self._emit(
                        "error",
                        message=f"Raw capture could not be renamed or removed: {source}",
                    )
                self._emit(
                    "log",
                    message=f"Raw capture removal failed; converted MP4 exists: {unlink_error}",
                )
            return out_mp4, True
        except Exception as e:
            raw_path = output
            raw_flv = _unique_honest_flv_path(output)
            source = Path(output)
            if raw_flv != source and source.exists():
                try:
                    source.rename(raw_flv)
                    raw_path = str(raw_flv)
                except OSError as rename_error:
                    # Never delete the capture to clear a misnamed file:
                    # quarantine it away from *.mp4 when possible, and
                    # otherwise leave it in place for the user to recover.
                    try:
                        quarantine = source.with_name(source.name + ".partial")
                        source.rename(quarantine)
                        raw_path = str(quarantine)
                    except OSError as cleanup_error:
                        self._emit(
                            "error",
                            message=f"Could not preserve misnamed raw capture {source}: {cleanup_error}",
                        )
                    self._emit(
                        "log",
                        message=f"Could not preserve raw FLV rename; quarantine attempted: {rename_error}",
                    )
            elif source.exists():
                # Already honestly named; keep the capture as-is.
                raw_path = str(source)
            # Decode validation failures land here too: in every failure case
            # the raw capture is kept honestly when possible, but no
            # finished-looking MP4 may remain.
            _discard_partial_outputs(out_mp4)
            self._emit("error", message=f"ffmpeg conversion failed — kept raw capture: {e}")
            return raw_path, False

    def _telegram_upload(self, file_path: str, timeout: float = 60.0):
        """Upload without blocking shutdown indefinitely.

        Telethon's upload can hang on a dead connection. Run it on a daemon
        worker, join with a bounded timeout, and honour stop requests before
        and after. A timed-out worker is left as a daemon so it cannot keep the
        process alive (Python cannot forcibly kill a thread).

        The single-upload guard is owned by *this* thread: it is acquired with
        the same bounded timeout and always released here, even when the worker
        is abandoned. A Python Lock cannot be released by a non-owner, so the
        guard is an ownership-free Semaphore from the telegram module. Each
        attempt also uses its own copy of the authorized Telethon session, so
        an abandoned worker cannot contend with a later upload's session file.
        """
        if self.stop_event.is_set():
            return
        try:
            limit = max(0.01, float(timeout))
        except (TypeError, ValueError):
            limit = 60.0

        _ensure_src_path()
        from upload import telegram as telegram_mod

        if not telegram_mod.acquire_upload_slot(limit):
            self._emit(
                "log",
                message="Telegram upload skipped: another upload is still in progress.",
            )
            return

        # A stop may have arrived while we were waiting for the shared slot.
        if self.stop_event.is_set():
            telegram_mod.release_upload_slot()
            self._emit("log", message="Telegram upload skipped: stopping.")
            return

        outcome = {}

        def _worker():
            try:
                if self.stop_event.is_set():
                    outcome["cancelled"] = True
                    return
                outcome["ok"] = _do_telegram_upload(file_path)
            except Exception as e:
                outcome["error"] = e

        self._emit("log", message="Uploading to Telegram…")
        try:
            if self.stop_event.is_set():
                self._emit("log", message="Telegram upload skipped: stopping.")
                return
            worker = threading.Thread(target=_worker, daemon=True, name="telegram-upload")
            worker.start()
            worker.join(limit)

            if self.stop_event.is_set():
                self._emit("log", message="Telegram upload skipped: stopping.")
                return
            if worker.is_alive():
                self._emit("log", message=f"Telegram upload timed out after {int(limit)}s; continuing.")
            elif "error" in outcome:
                self._emit("log", message=f"Telegram upload failed: {outcome['error']}")
            elif outcome.get("ok"):
                self._emit("log", message="Telegram upload finished.")
            else:
                self._emit("log", message="Telegram upload did not complete.")
        finally:
            # Always handed back by the parent, never left with a worker that
            # may still be stuck on a dead connection.
            telegram_mod.release_upload_slot()
