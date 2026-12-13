"""Anonymous, opt-out-able telemetry for Live Recorder Studio.

What is sent (and nothing else)
-------------------------------
Each event is built field-by-field from an allowlist in this module:

    event_id, install_id, session_id, type, ts, app_version, os, arch
    duration_sec, recording_seconds, file_size_mb, automatic (0/1),
    concurrent_recordings, account_count, error_kind, error_stage,
    error_detail, cdn_index/cdn_count, plus an optional snapshot of aggregate counters,
    categorical settings and coarse hardware info (CPU model/cores, RAM
    total/available, GPU model/VRAM, OS version, uptime, timezone offset —
    see SNAPSHOT_* allowlists below) on
    heartbeats — numbers/short tokens only, never paths or free text

``install_id`` is a random UUID generated once and stored in
``telemetry_state.json`` next to the other per-user app data. ``session_id``
is a fresh random UUID per launch. Error events carry a coarse
``error_kind`` category derived from keywords, an ``error_stage``, and a
short ``error_detail`` slug built only from codes (exception class name,
HTTP/OS/curl error numbers, fixed phrase codes) — never the raw message,
because messages can contain usernames, URLs or file paths.

Collected: TikTok usernames of tracked creators (public handles only, sent
so the dashboard can show per-creator recording activity), and coarse
hardware info (CPU/GPU model names, core counts, RAM totals, GPU VRAM,
OS version/build, system uptime, timezone offset) so the admin dashboard
can tell a weak test machine from a software bug — clear from the
Settings disclosure. The client never sends an IP address; the collector
*server* sees the connecting public IP (that is how HTTPS reaches it) and
stores the last-seen public IP + country code on the installation row,
visible only in the authenticated admin dashboard and erased by the same
forget/opt-out request as everything else (rate-limit counters separately
keep only a salted hash, transiently). Never collected: TikTok credentials
or cookies, stream or profile URLs, room IDs, recording filenames or
paths, account notes/tags, hostname, OS account name, local/LAN IP or MAC
address, or any recording content.

Safety properties
-----------------
* stdlib only, one daemon worker thread; recording code only enqueues.
* Every network call has a short timeout and every failure is swallowed
  (logged at debug level at most) — telemetry can never break or slow a
  recording.
* Events are persisted to a bounded on-disk queue (500 max, oldest dropped)
  and retried with backoff when offline.
* ``TLR_TELEMETRY=0`` disables telemetry regardless of settings;
  ``TLR_TELEMETRY_ENDPOINT`` overrides the collector URL (self-hosting/tests).
* Telemetry is also suppressed in CI environments (``CI=true``, set by
  GitHub Actions & friends) and under pytest (``PYTEST_CURRENT_TEST``):
  test suites and build machines must never phone the production collector
  (``scripts/build.bat`` runs the whole test suite as a preflight).
* Turning telemetry off clears the local queue and best-effort asks the
  server to forget this installation's data.
"""
from __future__ import annotations

import json
import logging
import os
import platform
import re
import subprocess
import threading
import time
import urllib.error
import urllib.request
import uuid
from datetime import datetime, timezone
from pathlib import Path

_LOG = logging.getLogger(__name__)

__all__ = [
    "DEFAULT_ENDPOINT",
    "ERROR_KINDS",
    "ERROR_STAGES",
    "EVENT_TYPES",
    "SNAPSHOT_TEXT_FIELDS",
    "TelemetryClient",
    "classify_error",
    "collect_system_info",
    "default_endpoint",
    "env_disabled",
]

# Production collector (the maintainer's deployment, see admin/README.md).
# Self-hosters can point installs at their own deployment with
# TLR_TELEMETRY_ENDPOINT or the telemetry_endpoint setting.
DEFAULT_ENDPOINT = "https://telemetry.ianlab.net.eu.org"
ENDPOINT_ENV = "TLR_TELEMETRY_ENDPOINT"
ENABLED_ENV = "TLR_TELEMETRY"

HEARTBEAT_INTERVAL_S = 300.0   # 5 minutes while the app is running
FLUSH_INTERVAL_S = 30.0
MAX_QUEUE_EVENTS = 500
BATCH_SIZE = 20
# The collector rejects bodies over 64 KiB (admin/worker validate.ts); a
# heartbeat carrying 200 tracked usernames serializes to several KiB, so a
# plain 20-event batch can exceed the limit and then poison the queue head
# forever. Split batches at event boundaries well under that cap instead.
MAX_PAYLOAD_BYTES = 60_000
NETWORK_TIMEOUT_S = 5.0
ERROR_DEDUPE_S = 60.0

EVENT_TYPES = {
    "app_started",
    "app_shutdown",
    "heartbeat",
    "recording_started",
    "recording_completed",
    "recording_failed",
    "app_error",
}

# Coarse error categories. Free-text messages are never sent: they can embed
# usernames, URLs and paths. classify_error() maps keywords to one of these
# plus a short machine-generated detail slug (exception class name, HTTP /
# OS / curl error code, or a fixed phrase code — see _error_detail()).
ERROR_KINDS = {
    "ffmpeg_missing",
    "network",
    "timeout",
    "disk_full",
    "stream_unavailable",
    "stream_stalled",
    "conversion_failed",
    "live_detection_failed",
    "storage_failed",
    "blocked_or_challenge",
    "rate_limited",
    "http_error",
    "file_in_use",
    "permission_denied",
    "cookie_failed",
    "invalid_response",
    "telegram_failed",
    "other",
}

# Detail slugs are codes, never message text: lowercase token characters only.
ERROR_DETAIL_RE = re.compile(r"^[a-z0-9_-]{1,48}$")

ERROR_STAGES = {"startup", "recording", "conversion", "preview", "storage", "app"}

# Numeric payload fields a caller may attach to an event, with sane bounds.
_NUMERIC_FIELDS = {
    "duration_sec": (0.0, 7 * 24 * 3600.0),
    "recording_seconds": (0.0, 7 * 24 * 3600.0),
    "file_size_mb": (0.0, 1024 * 1024.0),
    "automatic": (0.0, 1.0),
    "concurrent_recordings": (0.0, 64.0),
    "account_count": (0.0, 100000.0),
    "cdn_index": (0.0, 64.0),
    "cdn_count": (0.0, 64.0),
}

# Extended snapshot attached to heartbeats/app_started: aggregate counters
# and categorical settings only. The same filtering rules as top-level
# fields apply (unknown keys dropped here, rejected server-side).
SNAPSHOT_NUMERIC_FIELDS = {
    "poll_interval_sec": (0.0, 86400.0),
    "max_concurrent_setting": (0.0, 64.0),
    "check_concurrency_setting": (0.0, 64.0),
    "grid_max_tiles_setting": (0.0, 64.0),
    "retention_days_setting": (0.0, 36500.0),
    "min_free_gb_setting": (0.0, 100000.0),
    "auto_record_enabled": (0.0, 1.0),
    "rate_saver_enabled": (0.0, 1.0),
    "update_check_enabled": (0.0, 1.0),
    "use_tikrec_enabled": (0.0, 1.0),
    "ffmpeg_available": (0.0, 1.0),
    "accounts_tracked": (0.0, 100000.0),
    "accounts_live_now": (0.0, 100000.0),
    "accounts_recording_now": (0.0, 100000.0),
    "accounts_auto_record": (0.0, 100000.0),
    "cookie_profile_count": (0.0, 10000.0),
    "recordings_local_count": (0.0, 1000000.0),
    "recordings_local_size_mb": (0.0, 104857600.0),
    "output_free_gb": (0.0, 1048576.0),
    "local_total_sessions": (0.0, 10000000.0),
    "local_total_recording_seconds": (0.0, 1000000000.0),
    "session_recordings_completed": (0.0, 1000000.0),
    "session_recordings_failed": (0.0, 1000000.0),
    "session_errors": (0.0, 1000000.0),
    "checks_full_total": (0.0, 10000000.0),
    "checks_skipped_total": (0.0, 10000000.0),
    "rate_limit_hits_total": (0.0, 10000000.0),
    "p95_latency_ms": (0.0, 3600000.0),
    # Coarse hardware (collect_system_info below). Static fields are probed
    # once per launch; RAM available / uptime are refreshed per heartbeat.
    "cpu_logical_cores": (0.0, 1024.0),
    "cpu_physical_cores": (0.0, 1024.0),
    "ram_total_gb": (0.0, 1048576.0),
    "ram_available_gb": (0.0, 1048576.0),
    "ram_used_pct": (0.0, 100.0),
    "gpu_count": (0.0, 16.0),
    "gpu_vram_mb": (0.0, 1048576.0),
    "output_total_gb": (0.0, 1048576.0),
    "system_uptime_sec": (0.0, 1000000000.0),
    "tz_offset_minutes": (-840.0, 840.0),
}
SNAPSHOT_ENUM_FIELDS = {
    "encoder_setting",
    "preview_quality",
    "theme",
    "fingerprint_profile",
    "os_release",
    "python_version",
    "locale_primary",
}
# Short human-readable hardware names (CPU/GPU model). These are the only
# free-ish text snapshot fields: _clean_hardware_text() strips them to a
# strict character set (no paths, separators, '@' or ':'), and the Worker
# re-validates with the same regex before storage.
SNAPSHOT_TEXT_FIELDS = {"cpu_model", "gpu_model"}
_SNAPSHOT_TEXT_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9 ()+.,-]{0,63}$")
_SNAPSHOT_OS_VERSION_RE = re.compile(r"^[0-9][0-9.]{0,19}$")
USERNAME_RE = re.compile(r"^[A-Za-z0-9._-]{1,64}$")
_SNAPSHOT_TOKEN_RE = re.compile(r"^[a-z0-9_-]{1,32}$")
_SNAPSHOT_VERSION_RE = re.compile(r"^[0-9][0-9.]{0,15}$")
_SNAPSHOT_LOCALE_RE = re.compile(r"^[a-z]{2,3}$")

_FALSEY = {"0", "false", "no", "off", ""}

# Keyword priority matters: classify_error() returns the FIRST kind whose
# needles match, so specific subsystems come before generic network/timeout.
_ERROR_KEYWORDS = (
    ("ffmpeg_missing", ("ffmpeg was not found", "ffmpeg not found", "no such file or directory", "filenotfounderror", "winerror 2")),
    ("disk_full", ("no space left", "disk full", "gb free", "not enough free", "low disk space", "out of disk")),
    ("file_in_use", ("winerror 32", "being used by another process", "in use by another", "sharing violation", "file is locked", "locked by another")),
    ("permission_denied", ("permission denied", "access is denied", "winerror 5", "winerror 13", "errno 13")),
    ("rate_limited", ("429", "rate limit", "rate-limit", "rate_limit", "too many requests")),
    ("blocked_or_challenge", ("captcha", "blocked", "challenge", "403", "waf", "country")),
    ("cookie_failed", ("cookie expired", "cookies expired", "invalid cookie", "cookie invalid", "cookie profile not found", "no cookie profile", "session expired", "sessionid", "cookies are needed")),
    ("telegram_failed", ("telegram upload failed", "telegram failed", "telegram upload timed out")),
    ("conversion_failed", ("conversion failed", "could not optimize", "could not repair", "ffmpeg failed", "returncode", "exit code", "invalid data found", "conversion", "convert")),
    ("stream_stalled", ("stream ended with no data", "ended with no data", "no data for", "returned only", "no bytes received", "stream stalled", "stalled")),
    ("storage_failed", ("could not persist", "could not be saved", "saved to disk", "backup failed", "state load failed", "database", "sqlite", "check storage")),
    ("stream_unavailable", ("stream unavailable", "not live", "offline", "no stream", "no live stream", "live url", "room not found", "user not found", "account not found", "stream not found", "room")),
    ("live_detection_failed", ("live check", "check failed", "could not check", "resolve", "could not resolve")),
    ("invalid_response", ("invalid json", "jsondecode", "malformed", "decode error", "parse error", "invalid response", "unexpected response", "empty response", "no html")),
    ("timeout", ("timed out", "timeout", "timedout")),
    ("network", ("curlerror", "curl error", "failed to connect", "connection refused", "connection aborted", "connection", "network", "ssl", "tls", "reset by peer", "name or service", "unreachable", "dns", "eof occurred", "broken pipe")),
    ("http_error", ("http error", "client error", "server error")),
)

_HTTP_STATUS_RE = re.compile(
    r"\bhttp(?: error)?[:\s]*([1-5]\d\d)\b"
    r"|\bstatus(?: code)?[:\s]*([1-5]\d\d)\b"
    r"|\b([1-5]\d\d)\s+(?:client error|server error|forbidden|not found|too many requests|bad gateway|service unavailable|gateway timeout|unauthorized)\b"
)
_WINERROR_RE = re.compile(r"winerror\s*(\d+)")
_ERRNO_RE = re.compile(r"errno\s*(\d+)")
_CURL_CODE_RE = re.compile(r"curl[:\s]*\((\d+)\)")
_EXIT_CODE_RE = re.compile(r"(?:returncode|exit code|exited with code)[:\s]*(-?\d+)")
_EXCEPTION_SLUGS = {
    "permissionerror": "permission_error",
    "filenotfounderror": "file_not_found",
    "timeouterror": "timeout",
    "connectionerror": "connection_error",
    "connectionreseterror": "connection_reset",
    "brokenpipeerror": "broken_pipe",
    "httperror": "http_error",
    "curlerror": "curl_error",
    "requestserror": "requests_error",
    "jsondecodeerror": "json_decode_error",
    "calledprocesserror": "process_failed",
    "socketerror": "socket_error",
    "sslerror": "ssl_error",
    "gaierror": "dns_error",
    "oserror": "os_error",
    "runtimeerror": "runtime_error",
    "valueerror": "value_error",
    "keyerror": "key_error",
    "websocketerror": "websocket_error",
    "connecttimeout": "connect_timeout",
    "readtimeout": "read_timeout",
}
_GENERIC_EXCEPTION_RE = re.compile(r"\b([a-z]{4,24}(?:error|exception))\b")
_DETAIL_PHRASES = (
    ("stream ended with no data", "stream_ended_no_data"),
    ("ended with no data", "stream_ended_no_data"),
    ("no data for", "no_data_stall"),
    ("returned only", "short_stream"),
    ("could not optimize", "optimize_failed"),
    ("could not repair", "repair_failed"),
    ("backup failed", "backup_failed"),
    ("could not be saved", "save_failed"),
    ("telegram upload failed", "telegram_upload_failed"),
    ("conversion failed", "conversion_failed"),
    ("reset by peer", "connection_reset"),
    ("connection refused", "connection_refused"),
    ("name or service not known", "dns_lookup_failed"),
    ("could not resolve", "dns_lookup_failed"),
    ("no space left", "no_space_left"),
    ("timed out", "timed_out"),
    ("check failed", "live_check_failed"),
    ("live check", "live_check_failed"),
)


def _error_detail(text: str, kind: str) -> str:
    """Derive a short detail slug from lowered message text.

    Only codes and fixed vocabulary are extracted (OS/HTTP/curl error
    numbers, exception class names, curated phrases) — never substrings of
    the raw message beyond those patterns, so usernames, URLs, and paths
    cannot leak into the slug.
    """
    match = _WINERROR_RE.search(text)
    if match:
        return f"winerror_{match.group(1)}"
    match = _HTTP_STATUS_RE.search(text)
    if match:
        return f"http_{next(g for g in match.groups() if g)}"
    match = _CURL_CODE_RE.search(text)
    if match:
        return f"curl_{match.group(1)}"
    match = _EXIT_CODE_RE.search(text)
    if match:
        code = match.group(1)
        return f"exit_neg{code[1:]}" if code.startswith("-") else f"exit_{code}"
    for name, slug in _EXCEPTION_SLUGS.items():
        if re.search(rf"\b{name}\b", text):
            return slug
    match = _ERRNO_RE.search(text)
    if match:
        return f"errno_{match.group(1)}"
    match = _GENERIC_EXCEPTION_RE.search(text)
    if match:
        return match.group(1)
    for needle, slug in _DETAIL_PHRASES:
        if needle in text:
            return slug
    return kind if kind != "other" else "unclassified"


def env_disabled() -> bool:
    """True when the environment disables telemetry (opt-out or CI/test).

    ``TLR_TELEMETRY`` is the explicit user switch. ``CI`` (set by GitHub
    Actions and most other hosted CI) and pytest's ``PYTEST_CURRENT_TEST``
    suppress telemetry unconditionally: test runs exercise
    ``AppState.start()/shutdown()`` and would otherwise flush lifecycle and
    error events to the production collector from build machines.
    """
    raw = os.environ.get(ENABLED_ENV)
    if raw is not None and raw.strip().lower() in _FALSEY:
        return True
    ci = (os.environ.get("CI") or "").strip().lower()
    if ci in {"1", "true", "yes", "on"}:
        return True
    if os.environ.get("PYTEST_CURRENT_TEST"):
        return True
    return False


def default_endpoint() -> str:
    return (os.environ.get(ENDPOINT_ENV) or DEFAULT_ENDPOINT).strip()


def classify_error(message, stage: str = "app") -> tuple[str, str, str]:
    """Map free text to a (kind, stage, detail) triple; never returns raw text.

    ``detail`` is a short slug (see _error_detail) that says *which* error
    it was — an HTTP/OS/curl code, an exception class, or a fixed phrase —
    so an otherwise-coarse kind like "other" stays debuggable without ever
    transmitting the message itself.
    """
    if stage not in ERROR_STAGES:
        stage = "app"
    text = str(message or "").lower()
    for kind, needles in _ERROR_KEYWORDS:
        if any(needle in text for needle in needles):
            return kind, stage, _error_detail(text, kind)
    kind = "http_error" if _HTTP_STATUS_RE.search(text) else "other"
    return kind, stage, _error_detail(text, kind)


_VERSION_RE = re.compile(r"^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$")
_OS_RE = re.compile(r"^[a-z0-9_-]{1,32}$")
_ARCH_RE = re.compile(r"^[a-z0-9_-]{1,32}$")


def _normalize_os() -> str:
    name = (platform.system() or "").strip().lower()
    return name if _OS_RE.match(name) else "other"


def _normalize_arch() -> str:
    raw = (platform.machine() or "").strip().lower()
    aliases = {"amd64": "x86_64", "x64": "x86_64", "arm64": "aarch64"}
    arch = aliases.get(raw, raw)
    return arch if _ARCH_RE.match(arch) else "other"


def _finite_number(value, low: float, high: float) -> float | None:
    try:
        number = float(value)
    except (TypeError, ValueError, OverflowError):
        return None
    if number != number or number in (float("inf"), float("-inf")):
        return None
    return max(low, min(high, number))


def _clean_hardware_text(value) -> str | None:
    """Sanitize a CPU/GPU model string to the snapshot text allowlist.

    Anything carrying path/URL/identity markers (``\\``, ``/``, ``@``, ``:``)
    is rejected outright rather than scrubbed into a mangled lookalike, so a
    caller mistake can never smuggle a username, path or hostname into a
    hardware field. Trademark decorations ("(R)", "(TM)", ®/™) are dropped
    so e.g. ``Intel(R) Core(TM) i7-12700K`` reads as ``Intel Core i7-12700K``.
    """
    text = str(value or "")
    if any(marker in text for marker in ("\\", "/", "@", ":")):
        return None
    text = text.replace("®", "").replace("™", "").replace("©", "")
    text = re.sub(r"\(\s*(?:r|tm|c)\s*\)", "", text, flags=re.IGNORECASE)
    text = re.sub(r"[^A-Za-z0-9 ()+.,-]", "", text)
    text = " ".join(text.split()).strip(" -.,")[:64].strip(" -.,")
    return text if text and _SNAPSHOT_TEXT_RE.match(text) else None


# --------------------------------------------------------------------------
# Hardware snapshot collection (stdlib only, best-effort, never raises).
#
# Static facts (CPU/GPU model, core counts, OS version) are probed once per
# process and cached — on macOS the GPU probe shells out to system_profiler,
# which can take a couple of seconds. RAM available / uptime / timezone are
# cheap reads and are refreshed on every heartbeat. Every probe is wrapped:
# a missing tool or permission simply means the field is omitted.
# --------------------------------------------------------------------------

_SYSTEM_INFO_LOCK = threading.Lock()
_SYSTEM_INFO_STATIC: dict | None = None

_GB = 1024.0 ** 3


def _run_probe(args, timeout: float = 2.0) -> str:
    try:
        try:
            from utils.no_window import kwargs as _no_window_kwargs

            extra = _no_window_kwargs()
        except Exception:
            extra = {}
        proc = subprocess.run(
            args, capture_output=True, text=True, timeout=timeout, **extra
        )
        return proc.stdout or "" if proc.returncode == 0 else ""
    except Exception:
        return ""


def _read_text_file(path: str) -> str:
    try:
        return Path(path).read_text(encoding="utf-8", errors="ignore")
    except Exception:
        return ""


def _cpu_logical_cores() -> int | None:
    try:
        count = len(os.sched_getaffinity(0))  # type: ignore[attr-defined]
    except Exception:
        try:
            count = os.cpu_count()
        except Exception:
            count = None
    return int(count) if count and 1 <= int(count) <= 1024 else None


def _cpu_physical_cores(logical: int | None) -> int | None:
    cores: int | None = None
    try:
        if os.name == "nt":
            return None  # no cheap stdlib probe; logical count still sent
        if platform.system() == "Darwin":
            out = _run_probe(["sysctl", "-n", "hw.physicalcpu"])
            cores = int(out.strip()) if out.strip().isdigit() else None
        else:
            by_package: dict[str, set[str]] = {}
            package, core_id = "", ""
            for line in _read_text_file("/proc/cpuinfo").splitlines():
                if ":" not in line:
                    continue
                key, _, val = line.partition(":")
                key, val = key.strip().lower(), val.strip()
                if key == "physical id":
                    package = val
                elif key == "core id":
                    core_id = val
                    if package:
                        by_package.setdefault(package, set()).add(core_id)
            if by_package:
                cores = sum(len(ids) for ids in by_package.values())
    except Exception:
        cores = None
    if cores and 1 <= cores <= 1024 and (logical is None or cores <= logical):
        return cores
    return None


def _cpu_model() -> str | None:
    raw = ""
    try:
        if os.name == "nt":
            import winreg

            with winreg.OpenKey(
                winreg.HKEY_LOCAL_MACHINE,
                r"HARDWARE\DESCRIPTION\System\CentralProcessor\0",
            ) as key:
                raw = str(winreg.QueryValueEx(key, "ProcessorNameString")[0] or "")
        elif platform.system() == "Darwin":
            raw = _run_probe(["sysctl", "-n", "machdep.cpu.brand_string"]).strip()
        else:
            for line in _read_text_file("/proc/cpuinfo").splitlines():
                if line.lower().startswith("model name") and ":" in line:
                    raw = line.split(":", 1)[1].strip()
                    break
        if not raw:
            raw = str(platform.processor() or "")
    except Exception:
        raw = ""
    return _clean_hardware_text(raw)


# Virtual-display adapters (remote-desktop / capture drivers) are not the
# machine's GPU; reporting one as such would mislead the dashboard.
_VIRTUAL_GPU_HINTS = (
    "microsoft basic",
    "microsoft remote",
    "remote display",
    "virtual display",
    "idd",
    "parsec",
    "sunshine",
    "gameviewer",
    "todesk",
    "anydesk",
    "oray",
    "vmware inc. svga",
)


def _gpu_info_windows() -> tuple[str | None, int, float | None]:
    import winreg

    class_key = (
        r"SYSTEM\CurrentControlSet\Control\Class"
        r"\{4d36e968-e325-11ce-bfc1-08002be10318}"
    )
    models: list[str] = []
    vram_mb: float | None = None
    with winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, class_key) as base:
        sub_count = winreg.QueryInfoKey(base)[0]
        for index in range(min(int(sub_count), 16)):
            try:
                with winreg.OpenKey(base, f"{index:04d}") as adapter:
                    name = _clean_hardware_text(
                        str(winreg.QueryValueEx(adapter, "DriverDesc")[0] or "")
                    )
                    if not name or any(h in name.lower() for h in _VIRTUAL_GPU_HINTS):
                        continue
                    if name not in models:
                        models.append(name)
                    if vram_mb is None:
                        for value_name in ("qwMemorySize", "MemorySize"):
                            try:
                                raw_vram = winreg.QueryValueEx(adapter, value_name)[0]
                            except Exception:
                                continue
                            if isinstance(raw_vram, int) and raw_vram > 0:
                                vram_mb = round(raw_vram / (1024 * 1024), 1)
                                break
            except Exception:
                continue
    return (models[0] if models else None), len(models), vram_mb


def _gpu_info_linux() -> tuple[str | None, int, float | None]:
    models: list[str] = []
    out = _run_probe(["lspci", "-nn"])
    for line in out.splitlines():
        if not any(
            marker in line
            for marker in ("VGA compatible controller", "3D controller", "Display controller")
        ):
            continue
        brackets = [b.strip() for b in re.findall(r"\[([^\]]+)\]", line)]
        candidate = ""
        for bracket in reversed(brackets):
            if not re.fullmatch(r"[0-9a-fA-F]{4}", bracket):  # skip PCI class code
                candidate = bracket
                break
        if not candidate and ": " in line:
            candidate = line.split(": ", 1)[1].strip()
        cleaned = _clean_hardware_text(candidate)
        if cleaned and cleaned not in models and not any(
            h in cleaned.lower() for h in _VIRTUAL_GPU_HINTS
        ):
            models.append(cleaned)
    return (models[0] if models else None), len(models), None


def _gpu_info_macos() -> tuple[str | None, int, float | None]:
    models: list[str] = []
    vram_mb: float | None = None
    out = _run_probe(["system_profiler", "SPDisplaysDataType"], timeout=3.0)
    for line in out.splitlines():
        stripped = line.strip()
        if stripped.startswith("Chipset Model:"):
            cleaned = _clean_hardware_text(stripped.split(":", 1)[1])
            if cleaned and not any(h in cleaned.lower() for h in _VIRTUAL_GPU_HINTS):
                if cleaned not in models:
                    models.append(cleaned)
        elif vram_mb is None and stripped.startswith("VRAM (Total):"):
            match = re.search(r"([\d.]+)\s*(GB|MB)", stripped)
            if match:
                amount = float(match.group(1))
                vram_mb = round(amount * 1024 if match.group(2) == "GB" else amount, 1)
    return (models[0] if models else None), len(models), vram_mb


def _gpu_info() -> tuple[str | None, int, float | None]:
    try:
        if os.name == "nt":
            return _gpu_info_windows()
        if platform.system() == "Darwin":
            return _gpu_info_macos()
        return _gpu_info_linux()
    except Exception:
        return None, 0, None


def _ram_bytes() -> tuple[int | None, int | None]:
    """(total, available) physical RAM in bytes; either may be None."""
    total: int | None = None
    available: int | None = None
    try:
        if os.name == "nt":
            import ctypes

            class _MemStatus(ctypes.Structure):
                _fields_ = [
                    ("dwLength", ctypes.c_ulong),
                    ("dwMemoryLoad", ctypes.c_ulong),
                    ("ullTotalPhys", ctypes.c_ulonglong),
                    ("ullAvailPhys", ctypes.c_ulonglong),
                    ("ullTotalPageFile", ctypes.c_ulonglong),
                    ("ullAvailPageFile", ctypes.c_ulonglong),
                    ("ullTotalVirtual", ctypes.c_ulonglong),
                    ("ullAvailVirtual", ctypes.c_ulonglong),
                    ("ullAvailExtendedVirtual", ctypes.c_ulonglong),
                ]

            status = _MemStatus()
            status.dwLength = ctypes.sizeof(_MemStatus)
            if ctypes.windll.kernel32.GlobalMemoryStatusEx(ctypes.byref(status)):
                total = int(status.ullTotalPhys) or None
                available = int(status.ullAvailPhys) or None
            return total, available
        if platform.system() == "Linux":
            for line in _read_text_file("/proc/meminfo").splitlines():
                parts = line.split()
                if len(parts) >= 2 and parts[0] in ("MemTotal:", "MemAvailable:"):
                    value = int(parts[1]) * 1024  # meminfo reports KiB
                    if parts[0] == "MemTotal:":
                        total = value
                    else:
                        available = value
            if total:
                return total, available
        # macOS and other Unix: sysconf page counts.
        if hasattr(os, "sysconf"):
            page_size = os.sysconf("SC_PAGESIZE")  # type: ignore[attr-defined]
            total = os.sysconf("SC_PHYS_PAGES") * page_size  # type: ignore[attr-defined]
            for name in ("SC_AVPHYS_PAGES", "SC_PHYS_PAGES"):
                try:
                    available = os.sysconf(name) * page_size  # type: ignore[attr-defined]
                    break
                except Exception:
                    continue
    except Exception:
        return None, None
    return (int(total) if total else None), (int(available) if available else None)


def _system_uptime_sec() -> float | None:
    try:
        if platform.system() == "Linux":
            token = _read_text_file("/proc/uptime").split()
            return float(token[0]) if token else None
        if os.name == "nt":
            import ctypes

            return ctypes.windll.kernel32.GetTickCount64() / 1000.0
        if platform.system() == "Darwin":
            out = _run_probe(["sysctl", "-n", "kern.boottime"])
            match = re.search(r"sec\s*=\s*(\d+)", out)
            if match:
                return max(0.0, time.time() - int(match.group(1)))
    except Exception:
        return None
    return None


def _tz_offset_minutes() -> int | None:
    try:
        offset = datetime.now(timezone.utc).astimezone().utcoffset()
        return int(offset.total_seconds() // 60) if offset is not None else None
    except Exception:
        return None


def _static_system_info() -> dict:
    """Process-lifetime-cached static hardware facts. Never raises."""
    global _SYSTEM_INFO_STATIC
    with _SYSTEM_INFO_LOCK:
        if _SYSTEM_INFO_STATIC is not None:
            return dict(_SYSTEM_INFO_STATIC)
        info: dict = {}
        try:
            logical = _cpu_logical_cores()
            if logical:
                info["cpu_logical_cores"] = logical
            physical = _cpu_physical_cores(logical)
            if physical:
                info["cpu_physical_cores"] = physical
            model = _cpu_model()
            if model:
                info["cpu_model"] = model
            gpu_model, gpu_count, gpu_vram_mb = _gpu_info()
            if gpu_model:
                info["gpu_model"] = gpu_model
            if gpu_count:
                info["gpu_count"] = gpu_count
            if gpu_vram_mb:
                info["gpu_vram_mb"] = gpu_vram_mb
            os_version = str(platform.version() or "").strip()
            if _SNAPSHOT_OS_VERSION_RE.match(os_version):
                info["os_version"] = os_version
        except Exception:
            pass
        _SYSTEM_INFO_STATIC = info
        return dict(info)


def collect_system_info() -> dict:
    """Coarse hardware snapshot fields for heartbeats. Never raises.

    Returned keys are a subset of the SNAPSHOT_* allowlists (the telemetry
    client re-filters anyway). Static facts come from the per-process cache;
    RAM available/used, uptime and timezone offset are measured fresh.
    """
    info = _static_system_info()
    try:
        total, available = _ram_bytes()
        if total:
            info["ram_total_gb"] = round(total / _GB, 2)
        if available is not None:
            info["ram_available_gb"] = round(available / _GB, 2)
            if total:
                used_pct = 100.0 * (1.0 - available / total)
                info["ram_used_pct"] = round(max(0.0, min(100.0, used_pct)), 1)
        uptime = _system_uptime_sec()
        if uptime:
            info["system_uptime_sec"] = round(uptime, 1)
        tz_offset = _tz_offset_minutes()
        if tz_offset is not None:
            info["tz_offset_minutes"] = tz_offset
    except Exception:
        pass
    return info


def _payload_bytes(events) -> int:
    """Serialized size of one flush payload, as the transport sends it."""
    return len(json.dumps({"events": events}).encode("utf-8"))


def _default_transport(url: str, payload: dict, timeout: float):
    """POST JSON via urllib; True on 2xx, 413 on Payload Too Large, else
    False. Never raises. The 413 status is surfaced (instead of a plain
    False) so flush_sync can split the batch rather than requeue it."""
    try:
        body = json.dumps(payload).encode("utf-8")
        request = urllib.request.Request(
            url,
            data=body,
            method="POST",
            headers={
                "Content-Type": "application/json",
                "User-Agent": "LiveRecorderStudio-Telemetry/1",
            },
        )
        with urllib.request.urlopen(request, timeout=max(0.1, float(timeout))) as response:
            status = getattr(response, "status", 200)
            try:
                response.read(1024)
            except Exception:
                pass
            return 200 <= int(status) < 300
    except urllib.error.HTTPError as exc:
        _LOG.debug("Telemetry send failed: HTTP %s", getattr(exc, "code", "?"))
        return 413 if getattr(exc, "code", None) == 413 else False
    except Exception as exc:  # network down, DNS, HTTP error — all the same
        _LOG.debug("Telemetry send failed: %s", type(exc).__name__)
        return False


def _valid_uuid(value) -> bool:
    try:
        uuid.UUID(str(value))
        return True
    except Exception:
        return False


class TelemetryClient:
    """Background telemetry sender with a persistent install id + offline queue."""

    def __init__(
        self,
        *,
        data_dir=None,
        endpoint: str | None = None,
        enabled: bool = True,
        app_version: str | None = None,
        transport=None,
        clock=None,
        session_id: str | None = None,
    ):
        self._lock = threading.RLock()
        self._send_lock = threading.Lock()
        self._wake = threading.Event()
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._transport = transport or _default_transport
        self._clock = clock or time.time
        if app_version is None:
            try:
                from utils.enums import Info

                app_version = str(Info.VERSION)
            except Exception:
                app_version = "0.0.0"
        self._app_version = app_version if _VERSION_RE.match(str(app_version)) else "0.0.0"
        self._os = _normalize_os()
        self._arch = _normalize_arch()
        self._session_id = session_id if _valid_uuid(session_id) else str(uuid.uuid4())
        self._started_at = float(self._clock())
        self._enabled = bool(enabled) and not env_disabled()
        # An empty endpoint means "use the built-in collector" (the
        # telemetry_endpoint setting defaults to ""); disabling is done via
        # telemetry_enabled / TLR_TELEMETRY, never via an empty URL.
        raw_endpoint = endpoint if endpoint is not None else default_endpoint()
        self._endpoint = str(raw_endpoint).strip() or default_endpoint()
        self._state_path = self._resolve_state_path(data_dir)
        self._install_id, self._queue = self._load_state()
        # Persist a freshly generated install id immediately, so two clients
        # created back-to-back can never mint two ids for one installation.
        self._save_locked()
        # Monotonic-ish dedupe for app_error: {(kind, stage): wall-clock ts}
        self._error_seen: dict[tuple[str, str], float] = {}
        self._backoff_s = 0.0
        self._snapshot_provider = None

    # ------------------------------------------------------------- identity
    @staticmethod
    def _resolve_state_path(data_dir) -> Path:
        if data_dir is not None:
            return Path(data_dir) / "telemetry_state.json"
        try:
            from gui.webapp.paths import telemetry_state_path

            return telemetry_state_path()
        except Exception:
            return Path.home() / ".local" / "share" / "TikTokLiveRecorder" / "telemetry_state.json"

    @property
    def install_id(self) -> str:
        return self._install_id

    @property
    def session_id(self) -> str:
        return self._session_id

    @property
    def enabled(self) -> bool:
        return bool(self._enabled and not env_disabled() and self._endpoint)

    @property
    def queued(self) -> int:
        with self._lock:
            return len(self._queue)

    @property
    def endpoint(self) -> str:
        return self._endpoint

    def _load_state(self) -> tuple[str, list[dict]]:
        install_id = str(uuid.uuid4())
        queue: list[dict] = []
        try:
            raw = json.loads(self._state_path.read_text(encoding="utf-8"))
            if isinstance(raw, dict):
                if _valid_uuid(raw.get("install_id")):
                    install_id = str(raw["install_id"])
                saved = raw.get("queue")
                if isinstance(saved, list):
                    queue = [
                        event for event in saved
                        if isinstance(event, dict) and event.get("type") in EVENT_TYPES
                    ][-MAX_QUEUE_EVENTS:]
        except Exception:
            pass
        return install_id, queue

    def _save_locked(self) -> None:
        """Persist install id + queue atomically. Caller holds ``_lock``."""
        try:
            self._state_path.parent.mkdir(parents=True, exist_ok=True)
            tmp = self._state_path.with_name(
                f"{self._state_path.name}.tmp-{uuid.uuid4().hex[:8]}"
            )
            tmp.write_text(
                json.dumps(
                    {"install_id": self._install_id, "queue": list(self._queue)},
                    ensure_ascii=False,
                ),
                encoding="utf-8",
            )
            os.replace(tmp, self._state_path)
        except Exception as exc:
            _LOG.debug("Could not persist telemetry queue: %s", type(exc).__name__)

    # ------------------------------------------------------------ lifecycle
    def refresh(self, *, enabled: bool | None = None, endpoint: str | None = None) -> None:
        """Apply a settings change (enable/disable or new endpoint)."""
        was_enabled = self.enabled
        with self._lock:
            if endpoint is not None:
                self._endpoint = str(endpoint).strip() or default_endpoint()
            if enabled is not None:
                self._enabled = bool(enabled) and not env_disabled()
            turning_off = was_enabled and not self.enabled
            if turning_off:
                self._queue = []
                self._save_locked()
        if turning_off:
            # Best-effort erasure request; never block the settings save.
            threading.Thread(target=self._forget_best_effort, daemon=True, name="telemetry-forget").start()
        elif enabled and self.enabled:
            self.start()
            self.heartbeat()

    def set_enabled(self, value: bool) -> None:
        self.refresh(enabled=bool(value))

    def start(self) -> None:
        """Start the background worker (idempotent)."""
        with self._lock:
            if self._thread is not None and self._thread.is_alive():
                return
            if not self.enabled:
                return
            self._stop.clear()
            self._save_locked()  # persist a freshly generated install id now
            self._thread = threading.Thread(
                target=self._worker, daemon=True, name="telemetry"
            )
            self._thread.start()

    def stop(self, *, flush_timeout_s: float = 2.0) -> None:
        """Stop the worker after a bounded best-effort flush. Never raises."""
        try:
            if self.enabled and self.queued:
                self.flush_sync(timeout_s=flush_timeout_s)
        except Exception:
            pass
        self._stop.set()
        self._wake.set()
        thread = self._thread
        if thread is not None and thread is not threading.current_thread():
            thread.join(timeout=1.0)

    def _forget_best_effort(self) -> None:
        self.forget(timeout_s=2.0)

    @staticmethod
    def _transport_outcome(result) -> str:
        """Classify a transport result as "ok", "too_large", or "fail".

        Transports return True/False historically; the default transport
        now also returns the integer 413 status so an oversize batch can
        be split instead of being requeued forever. (bool is an int
        subclass, so it must be checked first.)
        """
        if result is True:
            return "ok"
        if isinstance(result, int) and not isinstance(result, bool):
            if 200 <= result < 300:
                return "ok"
            if result == 413:
                return "too_large"
            return "fail"
        return "ok" if result else "fail"

    @staticmethod
    def _exception_is_too_large(exc: BaseException) -> bool:
        for attr in ("code", "status"):
            value = getattr(exc, attr, None)
            try:
                if value is not None and int(value) == 413:
                    return True
            except (TypeError, ValueError, OverflowError):
                continue
        return False

    def forget(self, *, timeout_s: float = NETWORK_TIMEOUT_S) -> bool:
        """Ask the server to delete this installation's data. Best effort."""
        if not self._endpoint:
            return False
        try:
            return self._transport_outcome(
                self._transport(
                    self._url("/api/telemetry/forget"),
                    {"install_id": self._install_id},
                    max(0.1, float(timeout_s)),
                )
            ) == "ok"
        except Exception:
            return False

    # -------------------------------------------------------------- events
    def _url(self, suffix: str) -> str:
        return self._endpoint.rstrip("/") + suffix

    def _event(self, event_type: str, fields: dict) -> dict:
        try:
            stamp = datetime.fromtimestamp(float(self._clock()), tz=timezone.utc)
            ts = stamp.strftime("%Y-%m-%dT%H:%M:%SZ")
        except Exception:
            ts = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        event = {
            "event_id": str(uuid.uuid4()),
            "install_id": self._install_id,
            "session_id": self._session_id,
            "type": event_type,
            "ts": ts,
            "app_version": self._app_version,
            "os": self._os,
            "arch": self._arch,
        }
        event.update(fields)
        return event

    def set_snapshot_provider(self, provider) -> None:
        """Register a zero-arg callable returning the heartbeat snapshot dict."""
        self._snapshot_provider = provider if callable(provider) else None

    def _provider_snapshot(self) -> dict:
        if self._snapshot_provider is None:
            return {}
        try:
            value = self._snapshot_provider()
            return value if isinstance(value, dict) else {}
        except Exception:
            return {}

    def _clean_snapshot(self, snapshot) -> dict:
        clean: dict = {}
        if not isinstance(snapshot, dict):
            return clean
        tracked = snapshot.get("tracked_usernames")
        if isinstance(tracked, (list, tuple)):
            usernames: list[str] = []
            for value in tracked:
                name = str(value or "").strip().lstrip("@").lower()
                if name and USERNAME_RE.match(name) and name.strip("._-") and name not in usernames:
                    usernames.append(name)
                if len(usernames) >= 200:
                    break
            if usernames:
                clean["tracked_usernames"] = usernames
        for key, (low, high) in SNAPSHOT_NUMERIC_FIELDS.items():
            if key in snapshot:
                value = _finite_number(snapshot[key], low, high)
                if value is not None:
                    clean[key] = round(value, 3)
        for key in SNAPSHOT_ENUM_FIELDS:
            if key not in snapshot:
                continue
            value = str(snapshot[key] or "").strip().lower()
            if key == "python_version":
                if _VERSION_RE.match(value) or _SNAPSHOT_VERSION_RE.match(value):
                    clean[key] = value[:16]
            elif key == "locale_primary":
                if _SNAPSHOT_LOCALE_RE.match(value):
                    clean[key] = value
            elif _SNAPSHOT_TOKEN_RE.match(value):
                clean[key] = value
        for key in SNAPSHOT_TEXT_FIELDS:
            if key in snapshot:
                cleaned_text = _clean_hardware_text(snapshot[key])
                if cleaned_text:
                    clean[key] = cleaned_text
        if "os_version" in snapshot:
            version_value = str(snapshot["os_version"] or "").strip()
            if _SNAPSHOT_OS_VERSION_RE.match(version_value):
                clean["os_version"] = version_value
        return clean

    def track(self, event_type: str, **fields) -> bool:
        """Enqueue one allowlisted event. Returns False when dropped/disabled."""
        if event_type not in EVENT_TYPES or not self.enabled:
            return False
        snapshot = fields.pop("snapshot", None)
        clean: dict = {}
        raw_username = fields.pop("username", None)
        if isinstance(raw_username, str):
            username = raw_username.strip().lstrip("@").lower()
            if username and USERNAME_RE.match(username) and username.strip("._-"):
                clean["username"] = username
        for key, (low, high) in _NUMERIC_FIELDS.items():
            if key in fields:
                value = _finite_number(fields[key], low, high)
                if value is not None:
                    clean[key] = int(value) if key in ("automatic", "concurrent_recordings", "account_count", "cdn_index", "cdn_count") else round(value, 3)
        clean_snapshot = self._clean_snapshot(snapshot)
        if clean_snapshot:
            clean["snapshot"] = clean_snapshot
        if fields.get("error_kind") in ERROR_KINDS:
            clean["error_kind"] = fields["error_kind"]
        if fields.get("error_stage") in ERROR_STAGES:
            clean["error_stage"] = fields["error_stage"]
        detail = fields.get("error_detail")
        if isinstance(detail, str) and ERROR_DETAIL_RE.match(detail):
            clean["error_detail"] = detail
        event = self._event(event_type, clean)
        with self._lock:
            self._queue.append(event)
            overflow = len(self._queue) - MAX_QUEUE_EVENTS
            if overflow > 0:
                del self._queue[:overflow]
            self._save_locked()
            if len(self._queue) >= BATCH_SIZE:
                self._wake.set()
        return True

    def app_started(self, snapshot=None) -> bool:
        self._started_at = float(self._clock())
        if snapshot is None:
            snapshot = self._provider_snapshot()
        return self.track("app_started", snapshot=snapshot)

    def app_shutdown(self) -> bool:
        duration = max(0.0, float(self._clock()) - float(self._started_at))
        return self.track("app_shutdown", duration_sec=duration)

    def heartbeat(self, snapshot=None) -> bool:
        duration = max(0.0, float(self._clock()) - float(self._started_at))
        if snapshot is None:
            snapshot = self._provider_snapshot()
        return self.track("heartbeat", duration_sec=duration, snapshot=snapshot)

    def recording_started(self, *, automatic=False, concurrent_recordings=0, account_count=0, username=None) -> bool:
        return self.track(
            "recording_started",
            automatic=1 if automatic else 0,
            concurrent_recordings=concurrent_recordings,
            account_count=account_count,
            username=username,
        )

    def recording_completed(self, *, duration_sec=0.0, size_bytes=0, cdn_index=0, cdn_count=0, username=None) -> bool:
        file_size_mb = max(0.0, float(size_bytes or 0)) / (1024 * 1024)
        return self.track(
            "recording_completed",
            duration_sec=duration_sec,
            recording_seconds=duration_sec,
            file_size_mb=file_size_mb,
            cdn_index=cdn_index,
            cdn_count=cdn_count,
            username=username,
        )

    def recording_failed(self, *, duration_sec=0.0, error_kind="other", error_stage="recording", error_detail=None, cdn_index=0, cdn_count=0, username=None) -> bool:
        if error_kind not in ERROR_KINDS:
            error_kind = "other"
        if error_stage not in ERROR_STAGES:
            error_stage = "recording"
        if not (isinstance(error_detail, str) and ERROR_DETAIL_RE.match(error_detail)):
            error_detail = None
        return self.track(
            "recording_failed",
            duration_sec=duration_sec,
            recording_seconds=duration_sec,
            error_kind=error_kind,
            error_stage=error_stage,
            error_detail=error_detail,
            cdn_index=cdn_index,
            cdn_count=cdn_count,
            username=username,
        )

    def app_error(self, *, error_kind="other", error_stage="app", error_detail=None) -> bool:
        """Track a coarse error, deduped to one per (kind, stage, detail) per minute."""
        if error_kind not in ERROR_KINDS:
            error_kind = "other"
        if error_stage not in ERROR_STAGES:
            error_stage = "app"
        if not (isinstance(error_detail, str) and ERROR_DETAIL_RE.match(error_detail)):
            error_detail = None
        now = float(self._clock())
        key = (error_kind, error_stage, error_detail)
        with self._lock:
            last = self._error_seen.get(key, 0.0)
            if now - last < ERROR_DEDUPE_S:
                return False
            self._error_seen[key] = now
        return self.track("app_error", error_kind=error_kind, error_stage=error_stage, error_detail=error_detail)

    # --------------------------------------------------------------- sending
    def _take_batch_locked(self, size: int) -> list[dict]:
        """Take up to ``size`` events, staying under MAX_PAYLOAD_BYTES.

        A single event larger than the cap is still taken alone (at least
        one event per batch); flush_sync drops it if the collector keeps
        answering 413, rather than letting it block the queue head forever.
        """
        batch: list[dict] = []
        for event in list(self._queue[:size]):
            if batch and _payload_bytes(batch + [event]) > MAX_PAYLOAD_BYTES:
                break
            batch.append(event)
        del self._queue[:len(batch)]
        return batch

    def _requeue_front_locked(self, batch: list[dict]) -> None:
        self._queue = list(batch) + self._queue
        overflow = len(self._queue) - MAX_QUEUE_EVENTS
        if overflow > 0:
            del self._queue[:overflow]

    def flush_sync(self, *, timeout_s: float = NETWORK_TIMEOUT_S, max_batches: int = 10) -> int:
        """Send queued events now (bounded). Returns number accepted.

        Batches are split at event boundaries under MAX_PAYLOAD_BYTES.
        A 413 splits the current chunk into smaller ones (and drops a
        single event that is still too large) instead of requeueing the
        same oversize head batch forever; any other failure requeues the
        unsent events in order and stops, as before.
        """
        if not self.enabled:
            return 0
        accepted = 0
        with self._send_lock:
            for _ in range(max(1, int(max_batches))):
                with self._lock:
                    if not self._queue:
                        break
                    batch = self._take_batch_locked(BATCH_SIZE)
                todo = [batch]
                failed = False
                while todo:
                    current = todo.pop(0)
                    try:
                        outcome = self._transport_outcome(
                            self._transport(
                                self._url("/api/telemetry"),
                                {"events": current},
                                max(0.1, float(timeout_s)),
                            )
                        )
                    except Exception as exc:
                        outcome = (
                            "too_large" if self._exception_is_too_large(exc) else "fail"
                        )
                    if outcome == "ok":
                        accepted += len(current)
                        with self._lock:
                            self._backoff_s = 0.0
                            self._save_locked()
                        continue
                    if outcome == "too_large":
                        if len(current) > 1:
                            mid = (len(current) + 1) // 2
                            todo = [current[:mid], current[mid:]] + todo
                            continue
                        _LOG.debug(
                            "Dropping single telemetry event over the collector size limit"
                        )
                        continue
                    pending = list(current)
                    for part in todo:
                        pending.extend(part)
                    with self._lock:
                        self._requeue_front_locked(pending)
                        self._save_locked()
                    failed = True
                    break
                if failed:
                    break
        return accepted

    def _worker(self) -> None:
        next_heartbeat = time.monotonic() + HEARTBEAT_INTERVAL_S
        while not self._stop.is_set():
            timeout = FLUSH_INTERVAL_S
            remaining = next_heartbeat - time.monotonic()
            if remaining <= 0:
                try:
                    self.heartbeat()
                except Exception:
                    pass
                next_heartbeat = time.monotonic() + HEARTBEAT_INTERVAL_S
                remaining = HEARTBEAT_INTERVAL_S
            timeout = min(timeout, max(0.5, remaining))
            self._wake.wait(timeout=timeout)
            self._wake.clear()
            if self._stop.is_set():
                break
            if not self.enabled:
                continue
            sent = 0
            try:
                sent = self.flush_sync()
            except Exception:
                sent = 0
            if sent:
                self._backoff_s = 0.0
            elif self.queued:
                self._backoff_s = min(300.0, max(5.0, self._backoff_s * 2 or 5.0))
                self._stop.wait(timeout=self._backoff_s)
