"""Backend core for the in-app video editor.

The editor cuts already recorded MP4 files into new, independent clips.  Two
trim modes are supported:

``precise``
    Input seeking (``-ss`` before ``-i``) followed by a re-encode.  This is
    frame accurate and is the default because the recorded timestamps are not
    always aligned to keyframes.
``fast``
    Input seeking with ``-c copy``.  The stream is never decoded or encoded;
    the cut lands on the nearest keyframe, which is much quicker.

Every successful trim also produces a metadata sidecar (``<clip>.json``) and a
small thumbnail (``<clip>.jpg``), matching the convention used for recordings.
No ffmpeg stderr is ever exposed through exceptions: callers get short, safe
messages suitable for returning to an API client.

This module has no dependencies outside the standard library and the existing
``utils.encoder`` helpers.
"""
from __future__ import annotations

import json
import logging
import math
import os
import queue
import subprocess
import threading
import time
import uuid
from collections import deque
from dataclasses import asdict, dataclass
from pathlib import Path
from typing import Callable

from utils.encoder import encoder_args, resolve_encoder
from utils.ffmpeg import resolve_ffmpeg, resolve_ffprobe
from utils.no_window import kwargs as _no_window_kwargs

LOG = logging.getLogger(__name__)

#: Generous upper bound for a single trim (large recordings can take a while).
TRIM_TIMEOUT = 7200
PROBE_TIMEOUT = 30
THUMB_TIMEOUT = 120
#: Only the most recent jobs are kept in memory.
MAX_JOBS = 50
#: At most this many ffmpeg trims run at once; the rest wait as ``queued``.
MAX_TRIM_WORKERS = 4


class TrimError(Exception):
    """A validation or ffmpeg failure with a message safe for API clients."""


@dataclass
class TrimJob:
    """Snapshot of one asynchronous trim request.

    ``public()`` is the only representation that should cross the API boundary.
    """

    id: str
    source: str
    output_path: str
    output_name: str
    start: float
    end: float
    mode: str
    status: str
    progress: float
    message: str
    duration: float | None
    error: str | None
    created_at: float
    finished_at: float | None

    def public(self) -> dict:
        """Return a JSON-safe dict containing every field of the job."""
        return asdict(self)


def _finite_float(value: object, label: str) -> float:
    """Convert *value* to a finite float or raise a safe ``TrimError``."""
    try:
        number = float(value)  # type: ignore[arg-type]
    except (TypeError, ValueError, OverflowError) as exc:
        raise TrimError(f"{label} must be a finite number") from exc
    if not math.isfinite(number):
        raise TrimError(f"{label} must be a finite number")
    return number


def _validate(
    source: str | Path,
    output_path: str | Path,
    start: float,
    end: float,
    mode: str,
) -> tuple[Path, Path, float, float, str]:
    """Validate all trim arguments and return normalized ``Path``/numbers.

    Kept separate from :func:`trim_clip` so the job manager can reject bad
    requests synchronously (before spawning a worker thread).
    """
    src = Path(source)
    out = Path(output_path)
    if not src.is_file():
        raise TrimError("Source file does not exist")
    if out.suffix.lower() != ".mp4":
        raise TrimError("Output file must be an .mp4 file")
    for output_file in (out, out.with_suffix(".json"), out.with_suffix(".jpg")):
        if os.path.lexists(os.fspath(output_file)) or output_file.is_symlink():
            raise TrimError("Output file or companion already exists")

    start_value = _finite_float(start, "start")
    end_value = _finite_float(end, "end")
    if start_value < 0:
        raise TrimError("Start time must be zero or greater")
    if end_value <= start_value:
        raise TrimError("End time must be greater than start time")

    normalized_mode = str(mode).strip().lower()
    if normalized_mode not in ("fast", "precise"):
        raise TrimError("Mode must be 'fast' or 'precise'")
    return src, out, start_value, end_value, normalized_mode


def _fmt(value: float) -> str:
    """Format a timestamp as a plain fixed-point decimal for ffmpeg."""
    number = float(value)
    if not math.isfinite(number):
        raise TrimError("timestamp must be finite")
    text = format(number, ".17f").rstrip("0").rstrip(".")
    if text in ("", "-0"):
        return "0"
    if "." not in text:
        text += ".0"
    return text


def _claim_key(output: Path) -> str:
    """Filesystem-aware output key (case-insensitive on Windows)."""
    return os.path.normcase(os.path.realpath(os.fspath(output.resolve())))


def _cleanup(output: Path) -> None:
    """Remove a partial output and its derived files, ignoring all errors."""
    for path in (output, output.with_suffix(".json"), output.with_suffix(".jpg")):
        try:
            path.unlink(missing_ok=True)
        except OSError:
            pass


class _Progress:
    """Clamp, de-duplicate and safely dispatch progress updates."""

    def __init__(self, callback: Callable[[float], None] | None) -> None:
        self._callback = callback
        self.value = 0.0

    def update(self, percent: object) -> None:
        """Emit a 0..100 percentage that is never lower than the last one."""
        try:
            value = float(percent)  # type: ignore[arg-type]
        except (TypeError, ValueError, OverflowError):
            return
        if not math.isfinite(value):
            return
        value = min(100.0, max(0.0, value))
        if value <= self.value:
            return
        self.value = value
        if self._callback is None:
            return
        try:
            self._callback(value)
        except Exception:
            # A UI callback must never interrupt the ffmpeg read loop.
            LOG.debug("trim progress callback failed", exc_info=True)


def _parse_clock(raw: str) -> float | None:
    """Parse ``HH:MM:SS.ss`` (or ``MM:SS``/``SS``) into seconds."""
    parts = raw.split(":")
    if not 1 <= len(parts) <= 3:
        return None
    try:
        numbers = [float(part) for part in parts]
    except ValueError:
        return None
    if len(numbers) == 3:
        return numbers[0] * 3600 + numbers[1] * 60 + numbers[2]
    if len(numbers) == 2:
        return numbers[0] * 60 + numbers[1]
    return numbers[0]


def _parse_progress(line: str, duration: float) -> float | None:
    """Extract a percentage from one ffmpeg ``-progress`` line.

    ``out_time_ms`` is expressed in microseconds by ffmpeg.  Unrecognized,
    malformed and negative values are silently ignored.
    """
    if not line or "=" not in line or duration <= 0:
        return None
    key, _, raw = line.partition("=")
    key = key.strip().lower()
    raw = raw.strip()
    try:
        if key == "out_time_ms":
            seconds = float(raw) / 1_000_000.0
        elif key == "out_time":
            parsed = _parse_clock(raw)
            if parsed is None:
                return None
            seconds = parsed
        else:
            return None
    except (TypeError, ValueError, OverflowError):
        return None
    if not math.isfinite(seconds) or seconds < 0:
        return None
    return seconds / duration * 100.0


def _ffprobe_path(ffmpeg_path: str) -> str:
    """Return ffprobe for *ffmpeg_path* (kept for backwards compatibility).

    The shared resolver preserves explicit sibling paths verbatim and handles
    discovered binaries/PATH lookups.  Bare defaults keep the historical
    ``ffprobe`` command name so callers that stub it by name still work;
    :func:`probe_video` resolves the ffmpeg binary first and passes the result
    here so real preview runs benefit from discovery.
    """
    raw = str(ffmpeg_path or "")
    if raw in ("", "ffmpeg", "ffprobe"):
        return "ffprobe"
    return resolve_ffprobe(raw)


def probe_video(path: str | Path, ffmpeg_path: str = "ffmpeg") -> dict:
    """Probe a video file, returning safe defaults when ffprobe fails.

    The result always contains ``duration`` (float), ``fps`` (float),
    ``width`` (int), ``height`` (int), ``has_audio`` (bool) and ``codec``
    (str).  No exception escapes this function.
    """
    result: dict = {
        "duration": 0.0,
        "fps": 0.0,
        "width": 0,
        "height": 0,
        "has_audio": False,
        "codec": "",
    }
    try:
        ffprobe = _ffprobe_path(resolve_ffmpeg(ffmpeg_path))
        proc = subprocess.run(
            [
                ffprobe,
                "-v", "error",
                "-show_entries",
                "stream=codec_name,codec_type,width,height,r_frame_rate,avg_frame_rate,duration",
                "-show_entries", "format=duration",
                "-of", "json",
                str(Path(path)),
            ],
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=PROBE_TIMEOUT,
            **_no_window_kwargs(),
        )
        stdout = proc.stdout
        payload = stdout.decode("utf-8", "replace") if isinstance(stdout, bytes) else str(stdout or "")
        data = json.loads(payload or "{}")
        streams = data.get("streams") or []
        if not isinstance(streams, list):
            streams = []
        video = next(
            (
                stream for stream in streams
                if isinstance(stream, dict) and stream.get("codec_type") == "video"
            ),
            None,
        )
        result["has_audio"] = any(
            isinstance(stream, dict) and stream.get("codec_type") == "audio"
            for stream in streams
        )
        raw_duration = None
        if video is not None:
            result["codec"] = str(video.get("codec_name") or "")
            result["width"] = int(video.get("width") or 0)
            result["height"] = int(video.get("height") or 0)
            for rate_value in (video.get("avg_frame_rate"), video.get("r_frame_rate")):
                rate = str(rate_value or "")
                try:
                    if "/" in rate:
                        numerator, _, denominator = rate.partition("/")
                        den = float(denominator)
                        fps = float(numerator) / den if den else 0.0
                    else:
                        fps = float(rate) if rate else 0.0
                except (ValueError, OverflowError, TypeError):
                    continue
                if math.isfinite(fps) and fps > 0:
                    result["fps"] = round(fps, 4)
                    break
            raw_duration = video.get("duration")
        if raw_duration in (None, "", "N/A"):
            raw_duration = (data.get("format") or {}).get("duration")
        result["duration"] = float(raw_duration or 0)
        if not math.isfinite(result["duration"]):
            result["duration"] = 0.0
    except Exception:
        LOG.debug("ffprobe failed for %s", path, exc_info=True)
    return result


def _read_sidecar(path: Path) -> dict:
    """Read a JSON sidecar, returning ``{}`` when missing or corrupt."""
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        return data if isinstance(data, dict) else {}
    except Exception:
        return {}


def _finalize(
    source: Path,
    output: Path,
    duration: float,
    start: float,
    end: float,
    mode: str,
    ffmpeg_path: str,
) -> None:
    """Write the clip sidecar and thumbnail; thumbnail errors are non-fatal."""
    data = _read_sidecar(source.with_suffix(".json"))
    try:
        size = output.stat().st_size
    except OSError:
        size = 0
    data.update(
        {
            "duration": float(duration),
            "bytes": int(size),
            "file": output.name,
            "source": str(source),
            "trim_start": float(start),
            "trim_end": float(end),
            "trim_mode": mode,
        }
    )
    try:
        output.with_suffix(".json").write_text(
            json.dumps(data, indent=2, ensure_ascii=False), encoding="utf-8"
        )
    except OSError as exc:
        LOG.warning("Could not write sidecar for %s: %s", output.name, exc)

    # Pick a timestamp that is always inside the new clip.
    thumb_at = min(1.0, max(0.0, float(duration) / 2.0))
    thumb = output.with_suffix(".jpg")
    cmd = [
        ffmpeg_path, "-y", "-loglevel", "error",
        "-ss", _fmt(thumb_at), "-i", str(output),
        "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "4", str(thumb),
    ]
    try:
        proc = subprocess.run(
            cmd,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            timeout=THUMB_TIMEOUT,
            **_no_window_kwargs(),
        )
        if getattr(proc, "returncode", 1) != 0:
            thumb.unlink(missing_ok=True)
    except Exception as exc:
        # A missing thumbnail must not discard a successfully trimmed clip.
        try:
            thumb.unlink(missing_ok=True)
        except OSError:
            pass
        LOG.debug("Thumbnail skipped for %s: %s", output.name, exc)


def _run_ffmpeg(cmd: list[str], duration: float, progress: _Progress) -> None:
    """Run ffmpeg, streaming ``-progress`` output into *progress*.

    The process is bounded by :data:`TRIM_TIMEOUT`.  stdout is read on a
    daemon thread and handed to this thread through a queue, because a direct
    ``for line in proc.stdout`` blocks indefinitely when ffmpeg stalls without
    emitting a line — the deadline check in the loop body would never run.
    The process is killed on any failure, including a read that never finishes.
    Raw stderr is logged locally but never included in a raised exception.
    """
    deadline = time.monotonic() + TRIM_TIMEOUT
    proc = None
    try:
        proc = subprocess.Popen(
            cmd,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
            **_no_window_kwargs(),
        )
    except (OSError, ValueError) as exc:
        raise TrimError("Could not launch ffmpeg") from exc
    assert proc is not None
    lines: queue.Queue[tuple[str, object]] = queue.Queue()
    stderr_lines: deque[str] = deque(maxlen=500)

    def read_progress() -> None:
        """Never let a blocked stdout keep the trim alive past its deadline."""
        try:
            if proc.stdout is not None:
                for line in proc.stdout:
                    lines.put(("line", line))
        except Exception as exc:  # pragma: no cover - defensive against fakes
            lines.put(("error", exc))
        finally:
            lines.put(("eof", None))

    def read_stderr() -> None:
        """Concurrently drain stderr; retain only a bounded diagnostic tail."""
        try:
            if proc.stderr is not None:
                for line in proc.stderr:
                    stderr_lines.append(line)
        except Exception:
            pass

    reader = threading.Thread(
        target=read_progress, name="trim-progress", daemon=True
    )
    stderr_reader = threading.Thread(
        target=read_stderr, name="trim-stderr", daemon=True
    )
    reader_started = False
    stderr_started = False
    try:
        reader.start()
        reader_started = True
        stderr_reader.start()
        stderr_started = True
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise subprocess.TimeoutExpired(cmd, TRIM_TIMEOUT)
            try:
                kind, value = lines.get(timeout=remaining)
            except queue.Empty:
                raise subprocess.TimeoutExpired(cmd, TRIM_TIMEOUT) from None
            if kind == "line":
                percent = _parse_progress(str(value), duration)
                if percent is not None:
                    progress.update(percent)
            elif kind == "error":
                raise TrimError("Lost contact with the ffmpeg encoder") from value
            else:  # eof
                break
        remaining = max(0.0, deadline - time.monotonic())
        returncode = proc.wait(timeout=remaining)
        stderr_reader.join(timeout=1.0)
        stderr = "".join(stderr_lines)
        if stderr:
            LOG.debug("ffmpeg stderr: %s", stderr[-500:].replace("\n", " "))
        if returncode != 0:
            raise TrimError(f"ffmpeg failed while trimming (exit code {returncode})")
    except subprocess.TimeoutExpired as exc:
        raise TrimError("Timed out while trimming the clip") from exc
    except (OSError, ValueError) as exc:
        raise TrimError("Lost contact with the ffmpeg encoder") from exc
    finally:
        try:
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)
        except Exception:
            pass
        for pipe in (proc.stdout, proc.stderr):
            try:
                if pipe is not None:
                    pipe.close()
            except Exception:
                pass
        # Daemon readers unblock when killed; never wait indefinitely here.
        if reader_started:
            reader.join(timeout=1.0)
        if stderr_started:
            stderr_reader.join(timeout=1.0)


def trim_clip(
    source: str | Path,
    output_path: str | Path,
    start: float,
    end: float,
    *,
    ffmpeg_path: str = "ffmpeg",
    encoder: str = "auto",
    mode: str = "precise",
    progress_cb: Callable[[float], None] | None = None,
) -> dict:
    """Cut [start, end) from *source* into a new MP4 at *output_path*.

    Blocking.  On success returns ``{"path": str, "duration": float,
    "size": int}``.  On any failure raises :class:`TrimError` and removes the
    partial output together with its sidecar and thumbnail.  The source file
    is never modified.
    """
    src, out, start_value, end_value, mode = _validate(
        source, output_path, start, end, mode
    )
    duration = end_value - start_value
    # Resolve once: every subprocess below (trim, thumbnail and probe) and the
    # encoder probe must use the same binary.  Explicit paths stay verbatim.
    ffmpeg = resolve_ffmpeg(str(ffmpeg_path or "ffmpeg"))
    common = [
        ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
        "-ss", _fmt(start_value), "-i", str(src), "-t", _fmt(duration),
    ]
    tail = [
        "-movflags", "+faststart", "-progress", "pipe:1", "-nostats", str(out),
    ]
    if mode == "precise":
        try:
            chosen = resolve_encoder(encoder, ffmpeg)
        except Exception as exc:
            raise TrimError("No working H.264 encoder") from exc
        cmd = [
            *common,
            *encoder_args(chosen, crf=20),
            "-c:a", "aac", "-b:a", "192k",
            *tail,
        ]
    else:
        cmd = [
            *common,
            "-c", "copy", "-avoid_negative_ts", "make_zero",
            *tail,
        ]

    try:
        out.parent.mkdir(parents=True, exist_ok=True)
    except OSError as exc:
        raise TrimError("Could not create the output directory") from exc

    progress = _Progress(progress_cb)
    try:
        _run_ffmpeg(cmd, duration, progress)
        try:
            output_ready = out.is_file() and out.stat().st_size > 0
        except OSError as exc:
            raise TrimError("Could not inspect ffmpeg output") from exc
        if not output_ready:
            raise TrimError("ffmpeg produced an empty output file")
    except Exception:
        _cleanup(out)
        raise

    probe = probe_video(out, ffmpeg)
    actual = float(probe.get("duration") or 0)
    if not math.isfinite(actual) or actual <= 0:
        actual = duration
    try:
        _finalize(src, out, actual, start_value, end_value, mode, ffmpeg)
    except Exception:
        # Metadata is nice to have; the trimmed video itself was successful.
        LOG.debug("Could not finalize metadata for %s", out.name, exc_info=True)

    progress.update(100.0)
    try:
        output_size = out.stat().st_size
    except OSError as exc:
        raise TrimError("Could not inspect output size") from exc
    return {"path": str(out), "duration": actual, "size": output_size}


def _short_message(error: BaseException) -> str:
    """Return a bounded, single-line message safe for API responses."""
    text = " ".join(str(error).split())
    return (text[:300] + "...") if len(text) > 300 else (text or "Trim failed")


class TrimJobManager:
    """Thread-safe registry and executor for background trim jobs."""

    def __init__(self) -> None:
        self._jobs: dict[str, TrimJob] = {}
        self._order: deque[str] = deque()
        self._lock = threading.RLock()
        self._workers = threading.Semaphore(MAX_TRIM_WORKERS)
        # Output paths claimed by queued/running jobs.  Two requests for the
        # same target must never both spawn ffmpeg (single flight).
        self._claimed: set[str] = set()

    def start(
        self,
        source: str | Path,
        output_path: str | Path,
        start: float,
        end: float,
        *,
        output_name: str,
        ffmpeg_path: str = "ffmpeg",
        encoder: str = "auto",
        mode: str = "precise",
        on_complete: Callable[[TrimJob], None] | None = None,
    ) -> TrimJob:
        """Validate and queue a trim, then return its initial job snapshot.

        Validation happens here so callers can turn a ``TrimError`` into an
        immediate HTTP 400 instead of silently failing a background task.

        ``on_complete`` is an optional, keyword-only hook invoked exactly once
        with the finished job when it reaches ``done`` or ``error``.  The server
        uses it to broadcast an SSE ``recordings`` refresh once the new clip is
        published.  The callback runs outside the state lock and errors raised
        by it are swallowed, so a broken listener cannot fail the trim.  The
        argument is optional, keeping earlier callers source compatible.
        """
        src, out, start_value, end_value, mode = _validate(
            source, output_path, start, end, mode
        )
        job = TrimJob(
            id=uuid.uuid4().hex,
            source=str(src),
            output_path=str(out),
            output_name=str(output_name),
            start=start_value,
            end=end_value,
            mode=mode,
            status="queued",
            progress=0.0,
            message="Queued",
            duration=None,
            error=None,
            created_at=time.time(),
            finished_at=None,
        )
        claim = _claim_key(out)
        with self._lock:
            if claim in self._claimed:
                raise TrimError("That output file is already being trimmed")
            self._claimed.add(claim)
            self._jobs[job.id] = job
            self._order.append(job.id)
            # Evict finished jobs first, even if older running queued jobs are
            # still in front: dropping a non-terminal job would orphan its
            # worker and free its output path for a duplicate trim.
            while len(self._order) > MAX_JOBS:
                removed = False
                for index, job_id in enumerate(self._order):
                    existing = self._jobs.get(job_id)
                    if existing is None or existing.status in ("done", "error"):
                        del self._order[index]
                        self._jobs.pop(job_id, None)
                        removed = True
                        break
                if not removed:
                    break

        threading.Thread(
            target=self._run,
            args=(job, src, out, start_value, end_value, str(output_name),
                  str(ffmpeg_path or "ffmpeg"), encoder, mode, on_complete),
            name=f"trim-{job.id}",
            daemon=True,
        ).start()
        return job

    def _finish(
        self,
        job: TrimJob,
        on_complete: Callable[[TrimJob], None] | None,
        **fields: object,
    ) -> None:
        """Publish a terminal state and notify the optional listener once."""
        fields.setdefault("finished_at", time.time())
        self._update(job, **fields)
        if on_complete is None:
            return
        try:
            on_complete(job)
        except Exception:
            LOG.debug("trim completion callback failed for %s", job.id, exc_info=True)

    def _run(
        self,
        job: TrimJob,
        src: Path,
        out: Path,
        start: float,
        end: float,
        output_name: str,
        ffmpeg_path: str,
        encoder: str,
        mode: str,
        on_complete: Callable[[TrimJob], None] | None = None,
    ) -> None:
        """Worker entry point; translates the trim result into job state."""
        del output_name  # stored on the job for API consumers
        # Bounded concurrency: extra jobs stay ``queued`` until a worker slot
        # frees up.  The semaphore is always released below, including on
        # unexpected exceptions, so a failed trim cannot starve the manager.
        self._workers.acquire()
        try:
            self._update(job, status="running", message="Trimming clip")
            try:
                result = trim_clip(
                    src, out, start, end,
                    ffmpeg_path=ffmpeg_path,
                    encoder=encoder,
                    mode=mode,
                    progress_cb=lambda value: self._update(job, progress=value),
                )
            except TrimError as exc:
                self._finish(
                    job, on_complete,
                    status="error",
                    message="Trim failed",
                    error=_short_message(exc),
                )
                return
            except Exception:
                LOG.exception("Unexpected error in trim job %s", job.id)
                self._finish(
                    job, on_complete,
                    status="error",
                    message="Trim failed",
                    error="Unexpected trim error",
                )
                return
            self._finish(
                job, on_complete,
                status="done",
                progress=100.0,
                message="Clip ready",
                duration=float(result.get("duration") or 0),
                error=None,
            )
        finally:
            with self._lock:
                self._claimed.discard(_claim_key(out))
            self._workers.release()

    def _update(self, job: TrimJob, **fields: object) -> None:
        """Apply field updates under the lock, keeping progress monotonic."""
        with self._lock:
            for name, value in fields.items():
                if name == "progress":
                    try:
                        number = min(100.0, max(0.0, float(value)))  # type: ignore[arg-type]
                    except (TypeError, ValueError, OverflowError):
                        continue
                    if number <= job.progress:
                        continue
                    value = number
                setattr(job, name, value)

    def get(self, job_id: str) -> TrimJob | None:
        """Return a job by id, or ``None`` when it is unknown/evicted."""
        with self._lock:
            return self._jobs.get(str(job_id))

    def list(self) -> list[TrimJob]:
        """Return the retained jobs, most recently started first."""
        with self._lock:
            return [
                self._jobs[job_id]
                for job_id in reversed(self._order)
                if job_id in self._jobs
            ]


#: Shared process-wide registry used by the web API.
JOBS = TrimJobManager()
