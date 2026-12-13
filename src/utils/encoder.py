"""Detect a working hardware H.264 encoder and build ffmpeg arguments.

The build shipped with ffmpeg usually exposes several encoders, but only the
ones whose driver is actually installed will run. We probe with a tiny encode
once and cache the result.
"""
from __future__ import annotations

import subprocess
import threading
import time

from utils.ffmpeg import resolve_ffmpeg
from utils.no_window import kwargs as _no_window_kwargs

_CANDIDATES = ("h264_nvenc", "h264_qsv", "h264_amf", "h264_mf", "libx264")
_DETECT_CACHE: dict[str, str] = {}
# Failures are negative-cached for a bounded TTL so health polls on a
# machine with no working encoder do not re-run every probe per call.
_DETECT_FAILURE_CACHE: dict[str, float] = {}
_DETECT_FAILURE_TTL_S = 120.0
_DETECT_LOCK = threading.Lock()


def detect_encoder(ffmpeg_path: str = "ffmpeg") -> str:
    """Return the first *verified* encoder.

    Successes are cached indefinitely; failures are cached for
    ``_DETECT_FAILURE_TTL_S`` seconds so repeated health checks stay cheap
    while a fixed-up machine still recovers without a restart.
    """
    key = str(ffmpeg_path or "ffmpeg")
    with _DETECT_LOCK:
        cached = _DETECT_CACHE.get(key)
        failure_deadline = _DETECT_FAILURE_CACHE.get(key)
    if cached:
        return cached
    if failure_deadline is not None:
        if time.monotonic() < failure_deadline:
            raise RuntimeError("no working H.264 encoder")
        with _DETECT_LOCK:
            _DETECT_FAILURE_CACHE.pop(key, None)
    # Probe the binary the caller would actually run: a bare "ffmpeg" may be a
    # bundled binary discovered outside PATH. The cache key stays original.
    binary = resolve_ffmpeg(ffmpeg_path)
    for encoder in _CANDIDATES:
        try:
            proc = subprocess.run(
                [
                    binary or "ffmpeg", "-hide_banner", "-loglevel", "error",
                    "-f", "lavfi", "-i", "testsrc=size=320x240:rate=30", "-t", "1",
                    "-c:v", encoder, "-f", "null", "-",
                ],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                timeout=20,
                **_no_window_kwargs(),
            )
            if proc.returncode == 0:
                with _DETECT_LOCK:
                    _DETECT_CACHE[key] = encoder
                return encoder
        except Exception:
            continue
    with _DETECT_LOCK:
        _DETECT_FAILURE_CACHE[key] = time.monotonic() + _DETECT_FAILURE_TTL_S
    raise RuntimeError("no working H.264 encoder")


def _cache_clear() -> None:
    with _DETECT_LOCK:
        _DETECT_CACHE.clear()
        _DETECT_FAILURE_CACHE.clear()


# Backwards-compatible test/caller cache invalidation.
detect_encoder.cache_clear = _cache_clear  # type: ignore[attr-defined]


def resolve_encoder(choice: str, ffmpeg_path: str = "ffmpeg") -> str:
    """Resolve an explicit encoder choice or "auto" to a concrete encoder."""
    if choice and choice != "auto":
        return str(choice)
    return detect_encoder(ffmpeg_path or "ffmpeg")


def encoder_args(encoder: str, bitrate: str | None = None, crf: int = 23) -> list[str]:
    """ffmpeg arguments for quality-controlled encoding with the chosen encoder."""
    if encoder == "h264_nvenc":
        if bitrate:
            return ["-c:v", "h264_nvenc", "-preset", "p4", "-b:v", bitrate]
        return ["-c:v", "h264_nvenc", "-preset", "p4", "-cq", str(crf)]
    if encoder == "h264_qsv":
        if bitrate:
            return ["-c:v", "h264_qsv", "-preset", "medium", "-b:v", bitrate]
        return ["-c:v", "h264_qsv", "-preset", "medium", "-global_quality", str(crf)]
    if encoder == "h264_amf":
        if bitrate:
            return ["-c:v", "h264_amf", "-quality", "balanced", "-b:v", bitrate]
        # AMF in ffmpeg >= 7 ignores the generic -qp option; CQP quality is
        # set per frame type via qp_i/qp_p/qp_b.
        return [
            "-c:v", "h264_amf", "-quality", "balanced", "-rc", "cqp",
            "-qp_i", str(crf), "-qp_p", str(crf), "-qp_b", str(crf),
        ]
    if encoder == "h264_mf":
        return ["-c:v", "h264_mf", "-b:v", bitrate or "4M"]
    if bitrate:
        return ["-c:v", "libx264", "-preset", "veryfast", "-b:v", bitrate]
    return ["-c:v", "libx264", "-preset", "veryfast", "-crf", str(crf)]
