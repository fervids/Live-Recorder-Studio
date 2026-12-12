"""Polite outbound pacing helpers.

Every delay in this module is a *calculation*: callers decide when (or
whether) to sleep. Keeping the maths separate from ``time.sleep`` makes the
behaviour deterministic under injected clocks/RNGs and lets all request paths
share one pacer, so independent bursts cannot multiply into a rate-limit storm.

No mechanism here evades CAPTCHAs, bans or server-side rate limits: it only
spaces requests, adds human-like jitter, and honours the server's own
``Retry-After`` signal.
"""
from __future__ import annotations

import hashlib
import math
import random
import re
import threading
import time
from collections import deque
from dataclasses import dataclass
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime
from typing import Any, Callable

__all__ = ["PacingPolicy", "RequestPacer", "retry_after_seconds"]

_HISTORY = 200
_ACTIVE_HOURS_RE = re.compile(r"^\s*(\d{1,2})\s*-\s*(\d{1,2})\s*$")


def percentile(values, q: float) -> float:
    """Nearest-rank percentile of *values* (the one AIMD decision threshold).

    Kept as a module-level helper so the metrics facade can compute its
    *display-only* p95 lazily in ``snapshot()`` without maintaining a second
    percentile implementation.
    """
    if not values:
        return 0.0
    ordered = sorted(values)
    index = min(len(ordered) - 1, max(0, math.ceil(q * len(ordered)) - 1))
    return float(ordered[index])


def slow_sample_threshold(sample_count: int, q: float = 0.95) -> int:
    """Minimum count of samples above the slow threshold for p95 > threshold.

    ``percentile(values, 0.95) > T`` is equivalent to at least
    ``n - ceil(0.95 * n) + 1`` samples being greater than T.  Comparing a
    running counter against this number avoids sorting the whole history on
    every response while preserving the AIMD decision exactly.
    """
    if sample_count <= 0:
        return 1
    return sample_count - math.ceil(q * sample_count) + 1

# AIMD: a small multiplicative penalty for negative signals, and a slow
# additive recovery so single mistakes do not permanently cripple throughput.
_ADAPTIVE_MULTIPLIER = 1.5
_ADAPTIVE_ADDITIVE = 0.05
_ADAPTIVE_MAX = 8.0
_P95_SLOW_MS = 5_000.0
_CLEAN_BEFORE_RECOVERY = 2

# A 403 ("forbidden"/sustained scraping signal) deserves a longer breather
# than a plain 429; both are still bounded by retry_after_cap_s.
_BACKOFF_FLOOR_429_S = 5.0
_BACKOFF_FLOOR_403_S = 30.0


@dataclass
class PacingPolicy:
    """Tunable politeness knobs; defaults favour safety over throughput."""

    enabled: bool = True
    min_gap_ms: int = 500
    gap_jitter_ms: int = 700
    jitter_profile: str = "lognormal"
    jitter_cv: float = 0.35
    jitter_min_s: float = 3.0
    jitter_max_s: float = 25.0
    # Related requests fired together by one user action (room lookup, then
    # room info) cluster like a page load: follow-ups inside this window use
    # the short burst gap instead of the full between-actions gap. Cold gaps
    # are lognormal around the configured mean, with an occasional longer
    # reading/thinking pause.
    burst_window_s: float = 1.5
    burst_gap_ms: int = 180
    reading_pause_probability: float = 0.04
    reading_pause_max_s: float = 8.0
    respect_retry_after: bool = True
    adaptive_enabled: bool = True
    retry_after_cap_s: float = 1800.0
    max_detect_delay_s: float = 120.0
    human_window_enabled: bool = False
    active_hours: str = "09-23"
    quiet_hours_scale: float = 3.0
    idle_probability: float = 0.1
    idle_max_s: float = 180.0
    # Compatibility mode for the metrics facade: penalise each individually
    # slow response (the historical metrics behaviour) instead of using the
    # rolling p95 transition. Default False preserves the pacer's semantics.
    penalty_per_response: bool = False


def retry_after_seconds(value: Any, *, now: float | None = None) -> float | None:
    """Parse a ``Retry-After`` header into seconds.

    Accepts delta-seconds (ints, floats, numeric strings) and RFC 7231 HTTP
    dates. ``now`` is an epoch timestamp used as the reference for dates; when
    omitted wall-clock time is used. Returns ``None`` for garbage, so callers
    can fall back to local backoff instead of trusting nonsense.
    """
    if value is None or isinstance(value, bool):
        return None

    if isinstance(value, (int, float)):
        seconds = float(value)
        return max(0.0, seconds) if math.isfinite(seconds) else None

    if isinstance(value, bytes):
        try:
            value = value.decode("ascii")
        except (UnicodeDecodeError, AttributeError):
            return None
    if not isinstance(value, str):
        return None

    text = value.strip()
    if not text:
        return None

    try:
        seconds = float(text)
    except (TypeError, ValueError):
        seconds = None
    if seconds is not None:
        return max(0.0, seconds) if math.isfinite(seconds) else None

    try:
        when = parsedate_to_datetime(text)
        if when is None:
            return None
        if when.tzinfo is None:
            # HTTP dates are GMT; a naive value is treated as UTC for safety.
            when = when.replace(tzinfo=timezone.utc)
        reference_epoch = time.time() if now is None else float(now)
        delta = when.timestamp() - reference_epoch
    except (TypeError, ValueError, IndexError, OverflowError, OSError):
        return None
    return max(0.0, delta) if math.isfinite(delta) else None


class RequestPacer:
    """Thread-safe, process-shareable pacing for all outbound requests.

    ``clock``/``sleep``/``rng`` are injectable so tests can be deterministic.
    The clock is monotonic for gap accounting, with an epoch anchor for HTTP
    date parsing. Constructing a pacer never sleeps.
    """

    def __init__(
        self,
        policy: PacingPolicy | None = None,
        *,
        clock: Callable[[], float] | None = None,
        sleep: Callable[[float], None] | None = None,
        rng: random.Random | None = None,
        on_outcome: Callable[[str, Any, float], None] | None = None,
    ) -> None:
        self.policy = policy if policy is not None else PacingPolicy()
        self._clock = clock if clock is not None else time.monotonic
        self._sleep = sleep if sleep is not None else time.sleep
        self._rng = rng if rng is not None else random.Random()
        self._on_outcome = on_outcome

        # One lock guards every mutable field (including the RNG, which is not
        # guaranteed thread-safe) so concurrent callers cannot race a burst.
        self._lock = threading.RLock()
        self._last_call: dict[str, float] = {}
        self._last_returned: dict[str, float] = {}
        # Next allowed monotonic time for each context. Slots are claimed
        # under the lock at decision time so concurrent callers get distinct
        # wake-up times instead of waking together.
        self._next_allowed: dict[str, float] = {}
        self._latencies: deque[float] = deque(maxlen=_HISTORY)
        self._statuses: deque[int] = deque(maxlen=_HISTORY)
        self._rate_limit_hits = 0
        self._adaptive = 1.0
        self._clean_streak = 0
        # True once the multiplicative slow-p95 penalty has been applied;
        # it is charged only on the transition into the slow state.
        self._slow_p95 = False
        # Running count of latencies above _P95_SLOW_MS. Let us decide the
        # AIMD transition without sorting the bounded history each response.
        self._slow_latency_count = 0
        self._cooldown_until = 0.0

        self._wall_anchor = time.time()
        self._mono_anchor = self._clock()

    # ------------------------------------------------------------------
    # Internal helpers
    # ------------------------------------------------------------------
    def _now_epoch(self) -> float:
        """Translate the injected monotonic clock into epoch seconds."""
        return self._wall_anchor + (self._clock() - self._mono_anchor)

    @staticmethod
    def _percentile(values: deque[float], q: float) -> float:
        """Back-compatible alias for the shared :func:`percentile` helper."""
        return percentile(values, q)

    @staticmethod
    def _is_active_hour(hour: int, active_hours: str) -> bool:
        match = _ACTIVE_HOURS_RE.match(active_hours or "")
        if not match:
            return True
        start, end = (int(match.group(1)) % 24, int(match.group(2)) % 24)
        if start == end:
            return True
        if start < end:
            return start <= hour < end
        # Overnight window, e.g. "22-06".
        return hour >= start or hour < end

    @staticmethod
    def _retry_after_header(headers: Any) -> Any:
        if not headers:
            return None
        try:
            value = headers.get("Retry-After")
            if value is not None:
                return value
        except (AttributeError, TypeError):
            pass
        try:
            for key, value in headers.items():
                if str(key).lower() == "retry-after":
                    return value
        except (AttributeError, TypeError):
            pass
        return None

    def _set_cooldown(self, delay: float) -> None:
        with self._lock:
            self._cooldown_until = max(
                self._cooldown_until, self._clock() + max(0.0, delay)
            )

    def _cooldown_locked(self) -> float:
        """Non-locking variant of :meth:`cooldown_remaining` (caller holds lock)."""
        return max(0.0, self._cooldown_until - self._clock())

    @staticmethod
    def _finite(value: Any, default: float) -> float:
        """Coerce policy/config floats, rejecting NaN/inf and bad types."""
        try:
            number = float(value)
        except (TypeError, ValueError, OverflowError):
            return float(default)
        return number if math.isfinite(number) else float(default)

    def _lognormal_locked(self, mean_s: float, cv: float, lo: float, hi: float) -> float:
        """Lognormal sample with the given mean, clamped to [lo, hi] (lock held)."""
        mean = max(0.0, self._finite(mean_s, 0.0))
        lo = max(0.0, self._finite(lo, 0.0))
        hi = max(lo, self._finite(hi, lo))
        if mean <= 0:
            return lo
        cv = min(max(0.0, self._finite(cv, 0.35)), 10.0)
        try:
            sigma = math.sqrt(math.log1p(cv * cv))
            mu = math.log(max(mean, 1e-9)) - (sigma * sigma) / 2.0
            sample = math.exp(mu + sigma * self._rng.gauss(0.0, 1.0))
        except (OverflowError, ValueError):
            sample = mean
        return min(hi, max(lo, sample))

    def _gap_duration_locked(self, context: str = "api") -> float:
        """Jittered, adaptive base gap in seconds (caller holds the lock).

        Two regimes, mirroring how a person actually drives a page:

        * **Burst** — a follow-up request arriving shortly after the previous
          one (one user action firing its related calls) waits only a short,
          tightly-jittered gap.
        * **Cold** — the first request after a lull waits a lognormal gap
          around the configured mean (most waits near it, a natural long
          tail), occasionally stretched by a reading/thinking pause.
        """
        policy = self.policy
        min_gap_ms = max(0.0, self._finite(policy.min_gap_ms, 500))
        jitter_ms = max(0.0, self._finite(policy.gap_jitter_ms, 700))
        if jitter_ms <= 0:
            # Explicitly configured fixed spacing: no jitter, no burst or
            # reading-pause variation (deterministic slot arithmetic).
            return min((min_gap_ms / 1000.0) * self._adaptive, 30.0)
        now = self._clock()
        last = self._last_call.get(context)
        burst_window = max(0.0, self._finite(policy.burst_window_s, 1.5))
        burst_mean_s = max(0.0, self._finite(policy.burst_gap_ms, 180)) / 1000.0
        if (
            burst_window > 0
            and burst_mean_s > 0
            and last is not None
            and 0.0 <= (now - last) < burst_window
        ):
            gap = self._lognormal_locked(burst_mean_s, 0.6, 0.05, 0.6)
            return min(gap * self._adaptive, 10.0)
        mean_s = (min_gap_ms + jitter_ms / 2.0) / 1000.0
        lo = (min_gap_ms * 0.8) / 1000.0
        hi = mean_s * 5.0 + jitter_ms / 1000.0
        gap = self._lognormal_locked(
            mean_s, self._finite(policy.jitter_cv, 0.35), lo, hi
        )
        probability = min(
            max(0.0, self._finite(policy.reading_pause_probability, 0.04)), 1.0
        )
        if probability > 0 and self._rng.random() < probability:
            gap *= self._rng.uniform(1.8, 3.5)
            gap = min(gap, max(hi, self._finite(policy.reading_pause_max_s, 8.0)))
        return min(max(0.0, gap * self._adaptive), 30.0)

    def _claim_slot_locked(self, context: str, gap: float) -> float:
        """Claim a unique slot and return the delay until it (lock held).

        If the previously claimed slot is still in the future we queue behind
        it; once it has passed we anchor to the real current time. This keeps
        spacing correct for sequential callers and prevents concurrent ones
        from waking together.
        """
        now = self._clock()
        prior = self._next_allowed.get(context)
        if prior is None:
            # No reservation yet: this caller owns the whole requested gap.
            slot = now + max(0.0, gap)
            self._next_allowed[context] = slot
            return max(0.0, gap)
        slot = max(now, prior) + max(0.0, gap)
        self._next_allowed[context] = slot
        return max(0.0, slot - now)

    # ------------------------------------------------------------------
    # Public API
    # ------------------------------------------------------------------
    def phase_offset(self, key: str) -> float:
        """Return a stable ``[0, 1)`` offset for staggering periodic work.

        Uses SHA-256 rather than Python's salted ``hash`` so the same account
        gets the same phase across processes and runs.
        """
        digest = hashlib.sha256(str(key).encode("utf-8", "replace")).digest()
        return int.from_bytes(digest[:8], "big") / float(1 << 64)

    def adaptive_factor(self) -> float:
        """Current AIMD slowdown multiplier (``1.0`` means no slowdown)."""
        with self._lock:
            return self._adaptive

    def outcome_hook(self):
        """Return the hook fed by :meth:`record_outcome` (may be ``None``)."""
        with self._lock:
            return self._on_outcome

    def set_outcome_hook(self, hook) -> None:
        """Replace the outcome hook so one pacer can feed the metrics facade.

        This makes the pacer the single source of truth for AIMD: observers
        receive outcomes through this hook instead of recomputing the factor.
        """
        with self._lock:
            self._on_outcome = hook

    def cooldown_remaining(self) -> float:
        """Seconds left in the cooldown established by a retry signal."""
        with self._lock:
            return max(0.0, self._cooldown_until - self._clock())

    def next_gap(self, context: str = "api") -> float:
        """Seconds to wait before the next call to ``context`` (never sleeps).

        Spacing is per context (typically a host), so requests to different
        services do not needlessly slow each other down. The very first call
        needs no gap because there is no preceding request to space from.
        A pending ``Retry-After`` cooldown is always included.
        """
        if not self.policy.enabled:
            return self.cooldown_remaining() if self.policy.respect_retry_after else 0.0
        with self._lock:
            now = self._clock()
            last = self._last_call.get(context)
            previous_delay = self._last_returned.get(context, 0.0)
            # Measure the gap (burst vs cold) against the *previous* call
            # before stamping this decision as the new last-call time.
            gap = self._gap_duration_locked(context)
            self._last_call[context] = now
            cooldown = self._cooldown_locked() if self.policy.respect_retry_after else 0.0

        if last is None:
            result = cooldown
        elif previous_delay > 0 and (now - last) >= previous_delay - 1e-9:
            # The caller actually slept the previously returned delay, so the
            # request happened around ``now``. Space from the request rather
            # than from the earlier decision (which produced zero-gap pairs).
            result = gap + cooldown
        else:
            result = max(0.0, gap - (now - last)) + cooldown
        with self._lock:
            self._last_returned[context] = result
        return result

    def reserve(self, context: str = "api") -> float:
        """Atomically claim the next slot and return its delay (never sleeps).

        Unlike :meth:`next_gap`, this reserves the slot now rather than
        recording a decision-time timestamp: two callers that arrive together
        get consecutive slots and cannot fire as a burst.
        """
        if not self.policy.enabled:
            return self.cooldown_remaining() if self.policy.respect_retry_after else 0.0
        with self._lock:
            gap = self._gap_duration_locked(context)
            cooldown = self._cooldown_locked() if self.policy.respect_retry_after else 0.0
            if context not in self._next_allowed:
                # First call has no predecessor to space from.
                self._next_allowed[context] = self._clock()
                return cooldown
            return self._claim_slot_locked(context, gap) + cooldown

    def commit(self, context: str = "api", sent_at: float | None = None) -> None:
        """Re-anchor a claimed slot to when the request was actually sent.

        ``sent_at`` uses the same monotonic clock as the pacer; omit it to use
        the current time. A later slot already claimed by another caller is
        never overwritten.
        """
        with self._lock:
            when = self._clock() if sent_at is None else self._finite(sent_at, self._clock())
            self._last_call[context] = when
            current = self._next_allowed.get(context)
            if current is None or when >= current:
                self._next_allowed[context] = when

    def wait_turn(self, context: str = "api", sleep: Callable[[float], None] | None = None) -> None:
        """Sleep for the claimed slot's delay, if any."""
        delay = self.next_gap(context)
        if delay <= 0:
            return
        # Claim a distinct slot atomically so concurrent waiters wake in turn.
        with self._lock:
            slot_delay = self._claim_slot_locked(context, delay)
        (sleep or self._sleep)(slot_delay)
        # The turn actually began after the wait; re-anchor so the *next*
        # caller measures spacing from the request, not from the decision.
        with self._lock:
            self._last_call[context] = self._clock()

    def next_delay(self, base_seconds: float, kind: str = "api") -> float:
        """Jitter a caller-supplied base delay into a human-like interval.

        Lognormal jitter keeps the mean near ``base`` while producing the
        occasional longer pause typical of a person browsing. Detection
        loops (``live``/``auto_record``) are capped so staleness is bounded.
        """
        policy = self.policy
        # nan/inf (or unvalidated policy floats) must not reach the lognormal
        # maths: previous versions could raise OverflowError here.
        base = min(max(0.0, self._finite(base_seconds, 0.0)), 1e9)
        if not policy.enabled:
            return base

        with self._lock:
            cv = min(max(0.0, self._finite(policy.jitter_cv, 0.35)), 100.0)
            low = min(max(0.0, self._finite(policy.jitter_min_s, 3.0)), 1e9)
            high = max(low, min(max(0.0, self._finite(policy.jitter_max_s, 25.0)), 1e9))
            try:
                if str(policy.jitter_profile).lower() == "uniform":
                    half = base * cv
                    sample = self._rng.uniform(max(0.0, base - half), base + half)
                else:
                    sigma = math.sqrt(math.log1p(cv * cv))
                    # Median is shifted so E[X] ~= base for the given CV.
                    mu = math.log(max(base, 1e-6)) - (sigma * sigma) / 2.0
                    sample = math.exp(mu + sigma * self._rng.gauss(0.0, 1.0))
                delay = min(high, max(low, sample))
            except (OverflowError, ValueError, ZeroDivisionError):
                delay = min(high, max(low, base))
            delay *= self._adaptive

            if policy.human_window_enabled:
                try:
                    hour = datetime.fromtimestamp(self._now_epoch()).hour
                except (OverflowError, OSError, ValueError):
                    hour = 12
                if not self._is_active_hour(hour, policy.active_hours):
                    delay *= max(1.0, self._finite(policy.quiet_hours_scale, 3.0))
                idle_probability = min(
                    max(0.0, self._finite(policy.idle_probability, 0.1)), 1.0
                )
                if idle_probability > 0 and self._rng.random() < idle_probability:
                    delay += self._rng.uniform(
                        0.0, max(0.0, self._finite(policy.idle_max_s, 180.0))
                    )
            cooldown = self._cooldown_locked() if policy.respect_retry_after else 0.0

        if kind in ("live", "auto_record"):
            delay = min(
                delay, max(0.0, self._finite(policy.max_detect_delay_s, 120.0))
            )
        return max(0.0, delay) + cooldown

    def retry_delay(self, status: Any, headers: Any = None, attempt: int = 0) -> float:
        """Seconds to wait before retrying, honouring the server if it speaks.

        A valid ``Retry-After`` wins and is capped (never ignored or extended).
        Otherwise use exponential backoff with full jitter, with a longer
        floor for 403 than 429, scaled by the adaptive factor.
        """
        policy = self.policy
        try:
            code = int(status)
        except (TypeError, ValueError):
            code = 0

        raw = self._retry_after_header(headers)
        if policy.respect_retry_after and raw is not None:
            parsed = retry_after_seconds(raw, now=self._now_epoch())
            if parsed is not None:
                cap = max(0.0, self._finite(policy.retry_after_cap_s, 1800.0))
                delay = min(max(0.0, parsed), cap)
                self._set_cooldown(delay)
                return delay

        cap = max(0.0, self._finite(policy.retry_after_cap_s, 1800.0))
        floor = min(_BACKOFF_FLOOR_403_S if code == 403 else _BACKOFF_FLOOR_429_S, cap)
        try:
            shift = min(max(int(attempt), 0), 30)
        except (TypeError, ValueError):
            shift = 0
        ceiling = min(float(1 << shift), cap)
        ceiling = max(ceiling, floor)
        with self._lock:
            delay = self._rng.uniform(floor, ceiling) * self._adaptive
        delay = min(delay, cap)
        self._set_cooldown(delay)
        return max(0.0, delay)

    def record_outcome(
        self,
        kind: str,
        status: Any,
        latency_ms: float,
        retry_after: Any = None,
    ) -> None:
        """Feed one response into the bounded history and adapt accordingly.

        Rate-limit statuses (and a high p95) trigger multiplicative slowdown;
        clean outcomes allow slow additive recovery. ``on_outcome`` is invoked
        outside the lock so a hook may safely call back into the pacer.
        """
        try:
            latency = float(latency_ms)
        except (TypeError, ValueError):
            latency = 0.0
        if not math.isfinite(latency):
            latency = 0.0
        try:
            code = int(status)
        except (TypeError, ValueError):
            code = 0

        with self._lock:
            # Keep the bounded history, but decide the p95 threshold with an
            # O(1) running counter instead of sorting up to 200 floats on
            # every response. The comparison is exactly equivalent to
            # ``percentile(self._latencies, 0.95) > _P95_SLOW_MS``.
            latencies = self._latencies
            if len(latencies) == latencies.maxlen:
                evicted = latencies[0]
                if evicted > _P95_SLOW_MS:
                    self._slow_latency_count -= 1
            latencies.append(latency)
            if latency > _P95_SLOW_MS:
                self._slow_latency_count += 1
            self._statuses.append(code)
            throttled = code in (429, 403)
            if self.policy.penalty_per_response:
                # Legacy metrics compatibility: only the offending slow
                # response is penalised, independent of the rolling p95.
                slow = (not throttled) and latency > _P95_SLOW_MS
            else:
                slow = (not throttled) and (
                    self._slow_latency_count
                    >= slow_sample_threshold(len(latencies))
                )
            # Charge the multiplicative penalty only once when entering the
            # slow-p95 state; otherwise it compounds on every clean outcome
            # and saturates at _ADAPTIVE_MAX within a handful of calls.
            # penalty_per_response is the legacy metrics facade's compatibility
            # mode and is False for every real pacer.
            penalise = throttled or (
                slow and (self.policy.penalty_per_response or not self._slow_p95)
            )
            if throttled:
                self._rate_limit_hits += 1
            if penalise:
                self._clean_streak = 0
                if self.policy.adaptive_enabled:
                    self._adaptive = min(
                        _ADAPTIVE_MAX, self._adaptive * _ADAPTIVE_MULTIPLIER
                    )
            else:
                self._clean_streak += 1
                if (
                    self.policy.adaptive_enabled
                    and self._adaptive > 1.0
                    and self._clean_streak >= _CLEAN_BEFORE_RECOVERY
                ):
                    self._adaptive = max(1.0, self._adaptive - _ADAPTIVE_ADDITIVE)
            if slow and not self._slow_p95:
                self._slow_p95 = True
            elif not slow:
                self._slow_p95 = False
            if retry_after is not None:
                parsed = retry_after_seconds(retry_after, now=self._now_epoch())
                if parsed is not None:
                    cap = max(0.0, self._finite(self.policy.retry_after_cap_s, 1800.0))
                    self._cooldown_until = max(
                        self._cooldown_until,
                        self._clock() + min(max(0.0, parsed), cap),
                    )

        hook = self._on_outcome
        if hook is not None:
            try:
                hook(kind, code, latency)
            except Exception:
                # Metrics must never break the request path.
                pass
