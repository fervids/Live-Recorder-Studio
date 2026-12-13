import os
import re
import time
from http.client import HTTPException
from pathlib import Path
from threading import Thread

from requests import RequestException

from core.tiktok_api import TikTokAPI
from utils.logger_manager import logger
from utils.recorder_config import RecorderConfig
from utils.video_management import VideoManagement
from utils.custom_exceptions import (
    ArgsParseError,
    LiveNotFound,
    UserLiveError,
    TikTokRecorderError,
)
from utils.enums import Mode, Error, TimeOut, TikTokError


class UnsafeUsernameError(ValueError, ArgsParseError):
    """A username that cannot safely become part of an output filename."""


def _renamed(path: str, extension: str) -> str:
    """Change only the final `_flv.mp4` suffix, never parent components."""
    p = Path(path)
    name = p.name
    if name.endswith("_flv.mp4"):
        base = name[: -len("_flv.mp4")]
    else:
        base = p.stem
    return str(p.with_name(base + extension))


def _extract_stream_urls(streams, *, flv_only: bool = True) -> list[str]:
    if not isinstance(streams, list):
        return []
    urls = []
    for stream in streams:
        if not isinstance(stream, dict) or not stream.get("url"):
            continue
        url = stream.get("url")
        if not isinstance(url, str) or not url:
            continue
        if flv_only and (stream.get("format") or "flv") != "flv":
            continue
        urls.append(url)
    return urls


def _pick_fresh_url(current: str, fresh: list[str]) -> str:
    if not fresh:
        return current
    for url in fresh:
        if url != current:
            return url
    return fresh[0]


def _is_transient_check_error(exc: BaseException) -> bool:
    return isinstance(
        exc,
        (
            ConnectionError,
            RequestException,
            HTTPException,
            TimeoutError,
            OSError,
            TikTokRecorderError,
        ),
    )


class TikTokRecorder:
    def __init__(self, config: RecorderConfig):
        self.use_tikrec = bool(getattr(config, "use_tikrec", True))
        # Optional browser identity/pacing settings from config are passed on
        # to the single HttpClient owned by TikTokAPI. Build conservative
        # shared objects from RecorderConfig when callers did not supply any.
        self._profile = getattr(config, "profile", None)
        self._pacing = getattr(config, "pacing", None)
        self._default_timeout = self._request_timeout(config)
        if self._profile is None:
            self._profile = self._build_profile(config)
        if self._pacing is None:
            self._pacing = self._build_pacing(config)

        self.url = config.url
        self.user = config.user
        self.room_id = config.room_id
        self.mode = config.mode
        self.automatic_interval = config.automatic_interval
        self.duration = config.duration
        self.output = config.output
        self.bitrate = config.bitrate
        self.ffmpeg_path = config.ffmpeg_path
        self.use_telegram = config.use_telegram
        self._proxy = config.proxy
        self._cookies = config.cookies
        # Effective proxy of the current self.tiktok. After _setup() switches
        # downloads to a direct connection this becomes None, so freshly
        # spawned per-thread APIs inherit the very same transport settings.
        self._api_proxy = config.proxy
        self.tiktok = self._new_api()

    @staticmethod
    def _request_timeout(config) -> float:
        try:
            value = float(getattr(config, "request_timeout_s", 15) or 15)
        except (TypeError, ValueError, OverflowError):
            value = 15.0
        return max(1.0, min(120.0, value)) if value == value else 15.0

    @staticmethod
    def _build_profile(config):
        try:
            from http_utils.fingerprint import BrowserProfile
        except Exception:
            return None
        name = str(getattr(config, "fingerprint_profile", "chrome136") or "chrome136")
        version = name[6:] if name.lower().startswith("chrome") else name
        version = version or "136"
        try:
            return BrowserProfile(
                version=version,
                locale=str(getattr(config, "locale", "en-US") or "en-US"),
                impersonate=f"chrome{version}",
                http2_enabled=bool(getattr(config, "http2_enabled", True)),
                tls_version=str(getattr(config, "tls_version", "auto") or "auto"),
                device_id=None,
            )
        except Exception:
            try:
                return BrowserProfile()
            except Exception:
                return None

    @staticmethod
    def _build_pacing(config):
        try:
            from http_utils.pacing import PacingPolicy, RequestPacer
        except Exception:
            return None
        try:
            policy = PacingPolicy(
                enabled=True,
                min_gap_ms=max(0, int(getattr(config, "min_request_gap_ms", 500) or 0)),
                gap_jitter_ms=max(0, int(getattr(config, "gap_jitter_ms", 700) or 0)),
                jitter_profile=str(getattr(config, "jitter_profile", "lognormal") or "lognormal"),
                jitter_cv=max(0.0, float(getattr(config, "jitter_cv", 0.35) or 0.0)),
                jitter_min_s=max(0.0, float(getattr(config, "jitter_min_s", 3.0) or 0.0)),
                jitter_max_s=max(0.0, float(getattr(config, "jitter_max_s", 25.0) or 0.0)),
                respect_retry_after=bool(getattr(config, "respect_retry_after", True)),
                adaptive_enabled=bool(getattr(config, "adaptive_enabled", True)),
                max_detect_delay_s=max(65.0, float(getattr(config, "max_detect_delay_s", 120) or 65)),
                human_window_enabled=bool(getattr(config, "human_window_enabled", False)),
            )
            return RequestPacer(policy)
        except Exception:
            try:
                return RequestPacer()
            except Exception:
                return None

    def _new_api(self):
        """Build an isolated API with this recorder's browser/proxy settings."""
        return TikTokAPI(
            proxy=getattr(self, "_api_proxy", self._proxy),
            cookies=self._cookies,
            use_tikrec=self.use_tikrec,
            profile=getattr(self, "_profile", None),
            pacing=getattr(self, "_pacing", None),
            default_timeout=getattr(self, "_default_timeout", 15.0),
        )

    @staticmethod
    def _close_api(api):
        """Close an API defensively (test doubles need not implement close)."""
        if api is None:
            return
        close = getattr(api, "close", None)
        if callable(close):
            try:
                close()
            except Exception as e:
                logger.warning(f"Failed to close API session: {e}")

    def shutdown(self):
        """Release the HTTP sessions owned by the recorder's API."""
        self._close_api(getattr(self, "tiktok", None))

    def close(self):
        """Alias for shutdown(), for callers that use a context-manager name."""
        self.shutdown()

    def _setup(self):
        """Resolve user/room data and validate prerequisites via network calls."""
        if self.mode == Mode.FOLLOWERS:
            self.check_country_blacklisted()

            self.sec_uid = self.tiktok.get_sec_uid()
            if self.sec_uid is None:
                raise TikTokRecorderError("Failed to retrieve sec_uid.")

            logger.info("Followers mode activated\n")
        else:
            if self.url:
                self.user, self.room_id = self.tiktok.get_room_and_user_from_url(
                    self.url
                )

            if not self.user:
                self.user = self.tiktok.get_user_from_room_id(self.room_id)

            if not self.room_id:
                self.room_id = self.tiktok.get_room_id_from_user(self.user)

            self.check_country_blacklisted()

            logger.info(f"USERNAME: {self.user}" + ("\n" if not self.room_id else ""))
            if self.room_id:
                logger.info(
                    f"ROOM_ID:  {self.room_id}"
                    + ("\n" if not self.tiktok.is_room_alive(self.room_id) else "")
                )

        # If proxy was used for the initial checks, switch to a direct connection
        # for the actual stream download to avoid proxy bottlenecks
        if self._proxy:
            old = self.tiktok
            self._api_proxy = None
            self.tiktok = self._new_api()
            self._close_api(old)

    def run(self):
        """
        Resolves prerequisites and runs the recorder in the selected mode.

        If the mode is MANUAL, it checks if the user is currently live and
        if so, starts recording.

        If the mode is AUTOMATIC, it continuously checks if the user is live
        and if not, waits for the specified timeout before rechecking.
        If the user is live, it starts recording.

        if the mode is FOLLOWERS, it continuously checks the followers of
        the authenticated user. If any follower is live, it starts recording
        their live stream in a separate process.
        """
        if self.mode == Mode.AUTOMATIC:
            self._setup_automatic()
            self.automatic_mode()
            return

        self._setup()

        if self.mode == Mode.MANUAL:
            self.manual_mode()

        elif self.mode == Mode.FOLLOWERS:
            self.followers_mode()

        elif self.mode == Mode.FOLLOWERS:
            self.followers_mode()

    def manual_mode(self):
        alive, _payload, streams = self.tiktok.resolve_stream(self.room_id, user=self.user)
        if not alive:
            raise UserLiveError(f"@{self.user}: {TikTokError.USER_NOT_CURRENTLY_LIVE}")

        self.start_recording(self.user, self.room_id, live_urls=streams)

    def _setup_automatic(self):
        """Resolve prerequisites with the same transient retry policy."""
        while True:
            try:
                self._setup()
                return
            except ArgsParseError:
                raise
            except (UserLiveError, LiveNotFound):
                raise
            except Exception as ex:
                message = str(ex).lower()
                permanent_markers = (
                    "captcha required or country blocked",
                    "automatic mode is available only",
                    "followers mode is available only",
                    "country blocked",
                    "invalid username",
                    "invalid redirect",
                )
                if any(marker in message for marker in permanent_markers):
                    raise
                if not isinstance(
                    ex,
                    (
                        ConnectionError,
                        RequestException,
                        HTTPException,
                        TimeoutError,
                        TikTokRecorderError,
                    ),
                ):
                    raise
                logger.error(f"Error while checking liveness: {ex}")
                time.sleep(self.automatic_interval * TimeOut.ONE_MINUTE)

    def automatic_mode(self):
        while True:
            try:
                self.room_id = self.tiktok.get_room_id_from_user(self.user)
                self.manual_mode()

            except (UserLiveError, LiveNotFound) as ex:
                logger.info(ex)
                logger.info(
                    f"Waiting {self.automatic_interval} minutes before recheck\n"
                )
                time.sleep(self.automatic_interval * TimeOut.ONE_MINUTE)

            except (
                ConnectionError,
                RequestException,
                HTTPException,
                TimeoutError,
                OSError,
            ):
                logger.error(Error.CONNECTION_CLOSED_AUTOMATIC)
                time.sleep(TimeOut.CONNECTION_CLOSED * TimeOut.ONE_MINUTE)

            except TikTokRecorderError as ex:
                # A rate limit or other API refusal is transient: back off and
                # keep monitoring instead of killing the automatic job.
                logger.error(f"Error while checking liveness: {ex}")
                time.sleep(self.automatic_interval * TimeOut.ONE_MINUTE)

    def followers_mode(self):
        active_recordings = {}  # follower -> Thread

        while True:
            try:
                followers = self.tiktok.get_followers_list(self.sec_uid)

                for follower in followers:
                    if follower in active_recordings:
                        if not active_recordings[follower].is_alive():
                            logger.info(f"Recording of @{follower} finished.")
                            del active_recordings[follower]
                        else:
                            continue

                    try:
                        room_id = self.tiktok.get_room_id_from_user(follower)
                        alive, _payload, streams = (
                            self.tiktok.resolve_stream(room_id, user=follower)
                            if room_id
                            else (False, {}, [])
                        )
                        if not alive:
                            continue

                        logger.info(f"@{follower} is live. Starting recording...")

                        # One API (and one HTTP session) per recording thread:
                        # sharing self.tiktok across threads is not safe.
                        api = self._new_api()
                        try:
                            thread = Thread(
                                target=self.start_recording,
                                args=(follower, room_id, streams),
                                kwargs={"api": api},
                                daemon=True,
                            )
                            thread.start()
                        except Exception:
                            self._close_api(api)
                            raise
                        active_recordings[follower] = thread

                        time.sleep(2.5)

                    except TikTokRecorderError as e:
                        logger.error(f"Error while processing @{follower}: {e}")
                        continue

                    except Exception as e:
                        logger.error(
                            f"Unexpected error processing @{follower}: {e}",
                            exc_info=True,
                        )
                        continue

                print()
                logger.info(
                    f"Waiting {self.automatic_interval} minutes for the next check..."
                )
                time.sleep(self.automatic_interval * TimeOut.ONE_MINUTE)

            except (UserLiveError, LiveNotFound) as ex:
                logger.info(ex)
                logger.info(
                    f"Waiting {self.automatic_interval} minutes before recheck\n"
                )
                time.sleep(self.automatic_interval * TimeOut.ONE_MINUTE)

            except (
                ConnectionError,
                RequestException,
                HTTPException,
                TimeoutError,
                OSError,
            ):
                logger.error(Error.CONNECTION_CLOSED_AUTOMATIC)
                time.sleep(TimeOut.CONNECTION_CLOSED * TimeOut.ONE_MINUTE)

            except TikTokRecorderError as ex:
                # RateLimitedError and other TikTokRecorderError siblings are
                # not fatal here: back off and check followers again.
                logger.error(f"Error while checking followers: {ex}")
                time.sleep(self.automatic_interval * TimeOut.ONE_MINUTE)

    @staticmethod
    def _safe_user_component(user) -> str:
        """Reduce a TikTok username to a safe single filename component."""
        raw = str(user or "").strip()
        if not raw or ".." in raw or "/" in raw or "\\" in raw or "\x00" in raw:
            raise UnsafeUsernameError(f"Unsafe username for output path: {user!r}")
        safe = re.sub(r"[^A-Za-z0-9_.]", "", raw)
        if not safe or safe in (".", ".."):
            raise UnsafeUsernameError(f"Unsafe username for output path: {user!r}")
        return safe

    def _build_output_path(self, user: str) -> str:
        safe_user = self._safe_user_component(user)
        stamp = time.strftime('%Y.%m.%d_%H-%M-%S', time.localtime())
        root = Path(self.output) if self.output else Path(".")
        if self.output:
            # Same per-creator layout as the GUI recorder.
            root = Path(self.output) / safe_user
            root.mkdir(parents=True, exist_ok=True)
        base = f"TK_{safe_user}_{stamp}"
        suffix = 0
        while True:
            extra = "" if suffix == 0 else f"_{suffix}"
            filename = f"{base}{extra}_flv.mp4"
            if Path(filename).name != filename:
                raise UnsafeUsernameError(f"Unsafe output filename: {filename!r}")
            raw = root / filename
            final = Path(_renamed(str(raw), ".mp4"))
            honest = Path(_renamed(str(raw), ".flv"))
            artifacts = (
                raw, final, honest, final.with_suffix(".json"), final.with_suffix(".jpg"),
            )
            if any(os.path.lexists(os.fspath(p)) or p.is_symlink() for p in artifacts):
                suffix += 1
                continue
            try:
                fd = os.open(os.fspath(raw), os.O_CREAT | os.O_EXCL | os.O_WRONLY)
                os.close(fd)
            except FileExistsError:
                suffix += 1
                continue
            return str(raw) if self.output else filename

    def start_recording(self, user, room_id, live_urls=None, api=None):
        """
        Start recording live. Pass `live_urls` from a prior resolve_stream()
        call to avoid fetching room info a second time. A follower thread
        supplies its own `api`; manual/automatic modes keep using self.tiktok.
        """
        owned_api = api is not None and api is not self.tiktok
        try:
            return self._start_recording(user, room_id, live_urls, api or self.tiktok)
        finally:
            if owned_api:
                self._close_api(api)

    def _start_recording(self, user, room_id, live_urls, api):
        if live_urls is None:
            _alive, _payload, live_urls = api.resolve_stream(room_id, user=user)
        urls = _extract_stream_urls(live_urls, flv_only=True)
        if not urls:
            raise LiveNotFound(TikTokError.RETRIEVE_LIVE_URL)
        live_urls = urls

        output = self._build_output_path(user)

        # Imported lazily: core must not depend on the GUI at import time, but
        # both capture paths need the same FLV reconnect/splice handling.
        from gui.recorder_service import FlvTimestampNormalizer, _reconnect_delay

        min_stream_bytes = 4096
        # Mirror gui.recorder_service._MAX_NETWORK_RETRIES: consecutive
        # transport failures tolerated on one CDN before rotating to the
        # next candidate (or finishing). The counter is per-CDN and only a
        # substantial segment resets it, never a single tiny chunk, so the
        # reconnect backoff actually progresses.
        max_network_retries = 5
        avc_config_changed = False
        # One normalizer (and one output file) for the whole recording:
        # rotating CDNs appends the next segment instead of truncating the
        # frames already captured from the previous one.
        normalizer = FlvTimestampNormalizer()
        session_bytes_written = 0
        # The duration covers the whole recording, including CDN rotation:
        # resetting this per CDN would give every replacement URL a fresh
        # window and let a recording run N times the requested length.
        start_time = time.time()
        for index, live_url in enumerate(live_urls, start=1):
            if self.duration:
                logger.info(
                    f"Started recording for {self.duration} seconds "
                    f"(stream {index}/{len(live_urls)})"
                )
            else:
                logger.info(f"Started recording (stream {index}/{len(live_urls)})...")

            buffer_size = 128 * 1024  # flush capture blocks promptly to disk
            buffer = bytearray()
            bytes_before = session_bytes_written
            network_retries = 0
            consecutive_unknown_checks = 0
            retry_cap_hit = False
            # Set when an iteration ends without an in-loop duration check
            # (chunkless error or unknown live check) so the next iteration
            # checks duration at the top instead of skipping it forever.
            # Chunkful iterations already checked duration inline.
            duration_check_pending = False

            logger.info("[PRESS CTRL + C ONCE TO STOP]")
            Path(output).parent.mkdir(parents=True, exist_ok=True)
            with open(output, "wb" if index == 1 else "ab") as out_file:
                stop_recording = False
                stream_ended = False
                write_failed = False
                attempt_bytes_before = session_bytes_written
                chunk_checked_duration = False
                while not stop_recording:
                    try:
                        if duration_check_pending and self.duration and (
                            time.time() - start_time >= self.duration
                        ):
                            stop_recording = True
                            break
                        duration_check_pending = False
                        chunk_checked_duration = False
                        # Per-attempt baseline: a clean EOF is judged on what
                        # THIS download delivered, not on the CDN/session
                        # cumulative total (which can never fall below the
                        # threshold again after one substantial segment).
                        attempt_bytes_before = session_bytes_written
                        stream_ended = False
                        # Keep the username: restricted rooms can be confirmed
                        # live only through the /@user/live fallback. UNKNOWN
                        # checks retry; only verified offline breaks.
                        check_unknown = False
                        try:
                            check_result = api.resolve_stream(room_id, user=user)
                        except Exception as check_error:
                            if not _is_transient_check_error(check_error):
                                raise
                            check_unknown = True
                            check_result = None
                            logger.warning(f"Live check unknown, retrying: {check_error}")
                        check_result = check_result or (False, {}, [])
                        if check_unknown or check_result[0] is None:
                            # UNKNOWN (transient error or explicit None):
                            # bounded retries with a pause, like the GUI
                            # stall checks, instead of spinning forever (the
                            # None case previously had no sleep at all).
                            consecutive_unknown_checks += 1
                            if consecutive_unknown_checks >= max_network_retries:
                                logger.warning(
                                    "Live check stayed unknown — "
                                    "trying another stream…"
                                )
                                break
                            duration_check_pending = True
                            try:
                                time.sleep(2)
                            except KeyboardInterrupt:
                                logger.info("Recording stopped by user.")
                                stop_recording = True
                            continue
                        consecutive_unknown_checks = 0
                        if not check_result[0]:
                            logger.info("User is no longer live. Stopping recording.")
                            break
                        fresh_urls = _extract_stream_urls(check_result[2], flv_only=True)
                        if fresh_urls:
                            live_urls = fresh_urls
                            if live_url not in fresh_urls:
                                live_url = _pick_fresh_url(live_url, fresh_urls)

                        for chunk in api.download_live_stream(live_url):
                            if not chunk:
                                continue
                            fixed = normalizer.feed(chunk)
                            buffer.extend(fixed)
                            session_bytes_written += len(fixed)
                            if (
                                session_bytes_written - attempt_bytes_before
                                >= min_stream_bytes
                            ):
                                # Only a substantial segment proves this CDN
                                # healthy again; resetting on any tiny chunk
                                # would keep the backoff at zero forever.
                                network_retries = 0
                            if len(buffer) >= buffer_size:
                                try:
                                    out_file.write(buffer)
                                    buffer.clear()
                                except Exception:
                                    write_failed = True
                                    raise

                            elapsed_time = time.time() - start_time
                            chunk_checked_duration = True
                            if self.duration and elapsed_time >= self.duration:
                                stop_recording = True
                                break
                        else:
                            stream_ended = True

                        # Per-attempt, not per-CDN: after one substantial
                        # download the cumulative session total can never be
                        # < min_stream_bytes again, which previously made a
                        # later chunkless EOF re-download the same URL forever.
                        if (
                            stream_ended
                            and session_bytes_written - attempt_bytes_before
                            < min_stream_bytes
                        ):
                            break

                    except ConnectionError:
                        # Always back off; refresh CDN URLs/tokens and prefer a
                        # replacement over stale `live_url` when available.
                        # Without a backoff the retry loop spins as fast as the
                        # CPU allows and hammers the CDN.
                        network_retries += 1
                        duration_check_pending = not chunk_checked_duration
                        try:
                            fresh_result = api.resolve_stream(room_id, user=user)
                            fresh_urls = _extract_stream_urls(fresh_result[2], flv_only=True) if fresh_result[0] else []
                            if fresh_urls:
                                live_urls = fresh_urls
                                live_url = _pick_fresh_url(live_url, fresh_urls)
                        except Exception:
                            pass
                        if network_retries >= max_network_retries:
                            logger.warning(
                                f"Connection closed {network_retries} times — "
                                "trying another stream…"
                            )
                            retry_cap_hit = True
                            break
                        if self.mode == Mode.AUTOMATIC:
                            logger.error(Error.CONNECTION_CLOSED_AUTOMATIC)
                            sleep_for = TimeOut.CONNECTION_CLOSED * TimeOut.ONE_MINUTE
                        else:
                            logger.warning("Connection closed \u2014 reconnecting\u2026")
                            sleep_for = _reconnect_delay(network_retries)
                        try:
                            time.sleep(sleep_for)
                        except KeyboardInterrupt:
                            logger.info("Recording stopped by user.")
                            stop_recording = True

                    except (RequestException, HTTPException) as ex:
                        network_retries += 1
                        duration_check_pending = not chunk_checked_duration
                        logger.warning(f"Network hiccup, retrying: {ex}")
                        try:
                            fresh_result = api.resolve_stream(room_id, user=user)
                            fresh_urls = _extract_stream_urls(fresh_result[2], flv_only=True) if fresh_result[0] else []
                            if fresh_urls:
                                live_urls = fresh_urls
                                live_url = _pick_fresh_url(live_url, fresh_urls)
                        except Exception:
                            pass
                        if network_retries >= max_network_retries:
                            logger.warning(
                                f"Network hiccup {network_retries} times — "
                                "trying another stream…"
                            )
                            retry_cap_hit = True
                            break
                        try:
                            time.sleep(_reconnect_delay(network_retries))
                        except KeyboardInterrupt:
                            logger.info("Recording stopped by user.")
                            stop_recording = True

                    except KeyboardInterrupt:
                        logger.info("Recording stopped by user.")
                        stop_recording = True

                    except Exception as ex:
                        logger.error(
                            f"Unexpected error during recording: {ex}",
                            exc_info=True,
                        )
                        stop_recording = True

                    finally:
                        if not write_failed:
                            try:
                                tail = normalizer.finish()
                                if tail:
                                    buffer.extend(tail)
                                if buffer:
                                    out_file.write(buffer)
                                    buffer.clear()
                                out_file.flush()
                            except Exception as flush_error:
                                write_failed = True
                                stop_recording = True
                                logger.error(f"Output write failed: {flush_error}", exc_info=True)
                        buffer.clear()
                        if write_failed:
                            stop_recording = True

            # A stop request (Ctrl+C, duration limit, fatal stream error) ends
            # the whole job. Otherwise a short capture would silently move on
            # to the next CDN and keep recording after the user asked it to stop.
            avc_config_changed = avc_config_changed or normalizer.avc_config_changed
            if stop_recording:
                break

            if retry_cap_hit:
                # This CDN exhausted its transport retry budget. Rotate to
                # the next candidate like the GUI recorder (its segment is
                # appended to the same capture); after the last candidate
                # the for-else block below saves what was captured.
                continue

            avc_config_changed = avc_config_changed or normalizer.avc_config_changed
            cdn_bytes_written = session_bytes_written - bytes_before
            if cdn_bytes_written >= min_stream_bytes:
                break

            logger.warning(
                f"Stream {index}/{len(live_urls)} returned only {cdn_bytes_written} bytes. "
                "Trying another CDN/quality..."
            )
        else:
            # Every CDN came up short individually, but the appended capture
            # may still hold usable footage; convert what exists instead of
            # deleting it.
            try:
                captured_bytes = Path(output).stat().st_size if Path(output).exists() else 0
            except OSError:
                captured_bytes = 0
            if captured_bytes < min_stream_bytes:
                Path(output).unlink(missing_ok=True)
                raise LiveNotFound(TikTokError.RETRIEVE_LIVE_URL)

        logger.info(f"Recording finished: {Path(output).resolve()}\n")
        converted = VideoManagement.convert_flv_to_mp4(
            output, self.bitrate, self.ffmpeg_path,
            force_reencode=avc_config_changed,
        )
        if not converted:
            # convert_flv_to_mp4 already preserved the raw capture under an
            # honest .flv name; do not upload (or claim) an MP4 that was
            # never produced.
            logger.warning(
                "Conversion to MP4 did not complete; "
                "raw recording preserved as FLV (see conversion log above)."
            )
        if self.use_telegram and converted:
            final = _renamed(output, ".mp4")
            if Path(final).exists():
                try:
                    from upload.telegram import Telegram

                    if Telegram().upload(final):
                        logger.info("Uploaded recording to Telegram.")
                    else:
                        logger.warning("Telegram upload did not complete.")
                except Exception as e:
                    logger.error(f"Telegram upload failed: {e}")

    def check_country_blacklisted(self):
        is_blacklisted = self.tiktok.is_country_blacklisted()
        if not is_blacklisted:
            return False

        # Check the mode first: FOLLOWERS never resolves a room_id, so the old
        # room_id guard made every mode-specific message unreachable.
        if self.mode == Mode.FOLLOWERS:
            raise TikTokRecorderError(TikTokError.COUNTRY_BLACKLISTED_FOLLOWERS_MODE)
        if self.mode == Mode.AUTOMATIC:
            raise TikTokRecorderError(TikTokError.COUNTRY_BLACKLISTED_AUTO_MODE)
        if self.room_id is None:
            raise TikTokRecorderError(TikTokError.COUNTRY_BLACKLISTED)

        return is_blacklisted
