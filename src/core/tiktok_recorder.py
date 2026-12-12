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


class TikTokRecorder:
    def __init__(self, config: RecorderConfig):
        self.use_tikrec = bool(getattr(config, "use_tikrec", True))
        # Optional browser identity/pacing settings from config are passed on
        # to the single HttpClient owned by TikTokAPI.
        self._profile = getattr(config, "profile", None)
        self._pacing = getattr(config, "pacing", None)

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

    def _new_api(self):
        """Build an isolated API with this recorder's browser/proxy settings."""
        return TikTokAPI(
            proxy=getattr(self, "_api_proxy", self._proxy),
            cookies=self._cookies,
            use_tikrec=self.use_tikrec,
            profile=self._profile,
            pacing=self._pacing,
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
        self._setup()

        if self.mode == Mode.MANUAL:
            self.manual_mode()

        elif self.mode == Mode.AUTOMATIC:
            self.automatic_mode()

        elif self.mode == Mode.FOLLOWERS:
            self.followers_mode()

    def manual_mode(self):
        alive, _payload, streams = self.tiktok.resolve_stream(self.room_id, user=self.user)
        if not alive:
            raise UserLiveError(f"@{self.user}: {TikTokError.USER_NOT_CURRENTLY_LIVE}")

        self.start_recording(self.user, self.room_id, live_urls=streams)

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

            except (ConnectionError, RequestException, HTTPException):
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

            except (ConnectionError, RequestException, HTTPException):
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
        filename = (
            f"TK_{safe_user}_{time.strftime('%Y.%m.%d_%H-%M-%S', time.localtime())}_flv.mp4"
        )
        if Path(filename).name != filename:
            raise UnsafeUsernameError(f"Unsafe output filename: {filename!r}")
        assert Path(filename).name == filename  # never allow a directory component
        if self.output:
            # Same per-creator layout as the GUI recorder.
            return str(Path(self.output) / safe_user / filename)
        return filename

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
        urls = [
            s.get("url")
            for s in (live_urls or [])
            if isinstance(s, dict) and s.get("url")
        ]
        if not urls:
            raise LiveNotFound(TikTokError.RETRIEVE_LIVE_URL)
        live_urls = urls

        output = self._build_output_path(user)

        # Imported lazily: core must not depend on the GUI at import time, but
        # both capture paths need the same FLV reconnect/splice handling.
        from gui.recorder_service import FlvTimestampNormalizer, _reconnect_delay

        min_stream_bytes = 4096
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

            logger.info("[PRESS CTRL + C ONCE TO STOP]")
            Path(output).parent.mkdir(parents=True, exist_ok=True)
            with open(output, "wb" if index == 1 else "ab") as out_file:
                stop_recording = False
                stream_ended = False
                while not stop_recording:
                    try:
                        # Keep the username: restricted rooms can be confirmed
                        # live only through the /@user/live fallback.
                        if not api.resolve_stream(room_id, user=user)[0]:
                            logger.info("User is no longer live. Stopping recording.")
                            break

                        for chunk in api.download_live_stream(live_url):
                            fixed = normalizer.feed(chunk)
                            buffer.extend(fixed)
                            session_bytes_written += len(fixed)
                            if chunk:
                                network_retries = 0
                            if len(buffer) >= buffer_size:
                                out_file.write(buffer)
                                buffer.clear()

                            elapsed_time = time.time() - start_time
                            if self.duration and elapsed_time >= self.duration:
                                stop_recording = True
                                break
                        else:
                            stream_ended = True

                        if stream_ended and session_bytes_written - bytes_before < min_stream_bytes:
                            break

                    except ConnectionError:
                        # Always back off: without this the retry loop spins as
                        # fast as the CPU allows and hammers the CDN. The first
                        # retry is almost immediate (the liveness resolve at the
                        # top of the loop already paces us); failures back off.
                        network_retries += 1
                        if self.mode == Mode.AUTOMATIC:
                            logger.error(Error.CONNECTION_CLOSED_AUTOMATIC)
                            time.sleep(TimeOut.CONNECTION_CLOSED * TimeOut.ONE_MINUTE)
                        else:
                            logger.warning("Connection closed — reconnecting…")
                            time.sleep(_reconnect_delay(network_retries))

                    except (RequestException, HTTPException) as ex:
                        network_retries += 1
                        logger.warning(f"Network hiccup, retrying: {ex}")
                        time.sleep(_reconnect_delay(network_retries))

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
                        tail = normalizer.finish()
                        if tail:
                            buffer.extend(tail)
                        if buffer:
                            out_file.write(buffer)
                            buffer.clear()
                        out_file.flush()

            # A stop request (Ctrl+C, duration limit, fatal stream error) ends
            # the whole job. Otherwise a short capture would silently move on
            # to the next CDN and keep recording after the user asked it to stop.
            if stop_recording:
                break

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
        VideoManagement.convert_flv_to_mp4(
            output, self.bitrate, self.ffmpeg_path,
            force_reencode=avc_config_changed,
        )
        if self.use_telegram:
            final = output.replace("_flv.mp4", ".mp4")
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
