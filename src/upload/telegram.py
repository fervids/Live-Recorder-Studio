import asyncio
import os
import shutil
import tempfile
import threading
import time
from pathlib import Path

from telethon import TelegramClient

from utils.logger_manager import logger
from utils.utils import read_telegram_config


FREE_USER_MAX_FILE_SIZE = 2 * 1024 * 1024 * 1024
PREMIUM_USER_MAX_FILE_SIZE = 4 * 1024 * 1024 * 1024

_SESSION_NAME = "tiktok_live_recorder_session"
_SESSION_FILE = f"{_SESSION_NAME}.session"


# A freshly created temp session can be briefly locked by a concurrent
# antivirus scan (common on Windows CI runners), so one attempt may race the
# scanner. Retry a few times before giving up; the delays stay in the
# sub-second range and the first attempt normally succeeds outright.
_COPY_ATTEMPTS = 3
_COPY_DELAY_S = (0.1, 0.4)


def _remove_session_artifacts(path) -> None:
    """Best-effort removal of SQLite session + journal/WAL sidecars."""
    if not path:
        return
    base = os.fspath(path)
    for attempt in range(_COPY_ATTEMPTS):
        remaining = []
        for suffix in ("", "-journal", "-wal", "-shm"):
            candidate = base + suffix
            try:
                os.unlink(candidate)
            except FileNotFoundError:
                pass
            except OSError:
                remaining.append(candidate)
        if not remaining:
            return
        if attempt + 1 < _COPY_ATTEMPTS:
            time.sleep(_COPY_DELAY_S[min(attempt, len(_COPY_DELAY_S) - 1)])


def _shared_session_path() -> Path:
    """Authorized shared session in app-data, with legacy checkout fallback."""
    try:
        from gui.webapp.paths import telegram_path

        app_data = telegram_path().parent
    except Exception:
        app_data = Path(".")
    preferred = app_data / _SESSION_FILE
    if preferred.is_file():
        return preferred
    legacy = Path(_SESSION_FILE)
    if legacy.is_file():
        return legacy.resolve()
    return preferred

# Telethon persists auth state in a single SQLite session file. Two open
# connections to that file can lock or corrupt it. A Semaphore has no owner,
# unlike threading.Lock: the *parent* thread that starts an upload worker can
# release it even when that worker was abandoned after a timeout. The guard is
# therefore acquired/released around the worker join, never inside upload().
_UPLOAD_GUARD = threading.Semaphore(1)


def acquire_upload_slot(timeout: float) -> bool:
    """Take the single upload slot in the parent thread with a bounded wait."""
    try:
        wait = max(0.0, float(timeout))
    except (TypeError, ValueError):
        wait = 0.0
    try:
        return bool(_UPLOAD_GUARD.acquire(timeout=wait))
    except Exception:
        return False


def release_upload_slot() -> None:
    """Release the upload slot from any thread, including the parent."""
    try:
        _UPLOAD_GUARD.release()
    except ValueError:
        # A Semaphore is not owner-tracked; an over-release just means the
        # guard was already free. Never propagate that into the recorder.
        pass


def _attempt_session_path() -> str:
    """Return a fresh session file seeded from the authorized shared session.

    Each attempt gets its own copy, so a timed-out daemon worker still holding
    its Telethon connection cannot lock or corrupt the session used by a later
    upload. Authorization still comes from the one session the user was told
    to authorize interactively; this only isolates the per-attempt connection.
    """
    fd, path = tempfile.mkstemp(prefix="tiktok_upload_", suffix=".session")
    os.close(fd)
    try:
        os.unlink(path)  # let SQLite create the database from scratch
    except OSError:
        pass
    last_error = None
    for attempt in range(_COPY_ATTEMPTS):
        try:
            source = _shared_session_path()
            if os.path.isfile(source):
                shutil.copyfile(source, path)
        except Exception as e:
            # Never return a known-poisoned/partial SQLite session: remove the
            # partial copy and retry; a brief lock from a scanner clears fast.
            last_error = e
            _remove_session_artifacts(path)
            if attempt + 1 < _COPY_ATTEMPTS:
                time.sleep(_COPY_DELAY_S[min(attempt, len(_COPY_DELAY_S) - 1)])
        else:
            last_error = None  # recovered on a later attempt: the copy is good
            break

    if last_error is not None:
        logger.warning(f"Could not copy Telegram session for upload: {last_error}")
        if os.path.lexists(path):
            # A cleanly removed absent per-attempt session simply takes "not
            # authorized"; a leftover here is an explicit construction error,
            # not something to silently upload from.
            raise RuntimeError("Could not remove partial Telegram session") from last_error
        # With no destination bytes, Telethon creates a clean session which
        # simply takes the existing non-interactive unauthorized path.
    return path


class Telegram:
    def __init__(self):
        config = read_telegram_config()
        if not config.get("api_id") or not str(config.get("api_hash") or "").strip():
            raise RuntimeError(
                "Telegram is not configured: api_id and api_hash are required; "
                "put them in %LOCALAPPDATA%\\TikTokLiveRecorder\\telegram.json"
            )

        self.api_id = config["api_id"]
        self.api_hash = config["api_hash"]
        self.chat_id = config["chat_id"]

        self._session_path = _attempt_session_path()
        try:
            self.client = TelegramClient(
                self._session_path,
                api_id=self.api_id,
                api_hash=self.api_hash,
            )
        except Exception:
            _remove_session_artifacts(self._session_path)
            raise

    def upload(self, file_path: str) -> bool:
        """
        Upload a file to the user's Saved Messages via Telethon.

        Returns True only when the file was actually sent, so callers can
        report an honest result instead of claiming success after an error.

        No guard is taken here: callers run this on a daemon worker that may be
        abandoned after a timeout, and a Python Lock must be released by its
        owner. The parent owns the guard around the worker's bounded join.
        """

        async def _upload():
            sent = False
            try:
                await self.client.connect()

                if not await self.client.is_user_authorized():
                    # Uploads run on a daemon thread with no terminal attached;
                    # client.start() would block forever waiting for input.
                    logger.warning(
                        "Telegram session is not authorized; skipping upload. "
                        "Authorize the shared Telethon session "
                        "('tiktok_live_recorder_session') once from an "
                        "interactive terminal, then retry."
                    )
                    return False

                me = await self.client.get_me()
                is_premium = me.premium
                max_size = (
                    PREMIUM_USER_MAX_FILE_SIZE
                    if is_premium
                    else FREE_USER_MAX_FILE_SIZE
                )

                file_size = Path(file_path).stat().st_size
                logger.info(
                    f"File to upload: {Path(file_path).name} "
                    f"({round(file_size / (1024 * 1024))} MB)"
                )

                if file_size > max_size:
                    logger.warning(
                        "The file is too large to be uploaded "
                        "with this type of account."
                    )
                    return False

                logger.info(
                    "Uploading video on Telegram... "
                    "This may take a while depending on file size."
                )

                await self.client.send_file(
                    entity=self.chat_id,
                    file=file_path,
                    caption=(
                        "🎥 <b>Video recorded via "
                        '<a href="https://github.com/Michele0303/'
                        'tiktok-live-recorder">'
                        "TikTok Live Recorder</a></b>"
                    ),
                    parse_mode="html",
                    force_document=True,
                )

                sent = True
                logger.info("File successfully uploaded to Telegram.\n")

            except Exception as e:
                logger.error(f"Error during Telegram upload: {e}\n", exc_info=True)

            finally:
                try:
                    await self.client.disconnect()
                except Exception as e:
                    logger.error(f"Error disconnecting Telegram: {e}\n")
                # This is a per-attempt copy, not the user's authorized session.
                session_path = getattr(self, "_session_path", None)
                if session_path:
                    _remove_session_artifacts(session_path)
            return sent

        return asyncio.run(_upload())
