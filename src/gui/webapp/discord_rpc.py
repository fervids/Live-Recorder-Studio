"""Discord Rich Presence ("now playing" status) over the local IPC socket.

Discord's desktop client exposes a per-user pipe/socket
(``discord-ipc-0`` … ``discord-ipc-9``) speaking a tiny framed JSON
protocol: an 8-byte little-endian ``(opcode, length)`` header followed by
a JSON payload. Opening a connection and sending a HANDSHAKE frame with
a registered application ("Client ID") lets this process publish a
SET_ACTIVITY frame — the status friends see as *Playing …* with details,
an elapsed timer, artwork, and buttons.

No third-party dependency: on Windows the transport is asyncio's
overlapped named-pipe connection (the same mechanism pypresence uses);
POSIX uses the matching Unix-socket connection. A dedicated thread owns
the event loop, scans the pipe slots, reconnects with backoff when
Discord (re)starts, and stays quiet when Discord is not installed.

Discord only accepts handshake Client IDs belonging to a registered
application. Builds ship with the project's own Application ID
(``SHARED_CLIENT_ID`` below) so no user needs a developer app; a
per-user ID in Settings overrides it. An unregistered ID is reported
once (state ``"invalid"``) instead of retrying forever. Presence is
opt-in and off by default: it broadcasts to the user's Discord friends.
Built activities contain only public TikTok handles — never stream URLs,
filenames, or paths.
"""
from __future__ import annotations

import asyncio
import copy
import json
import os
import struct
import sys
import threading
import time
import uuid

REPO_URL = "https://github.com/fervids/TikTokLiveRecorderStudio"

# The project's own Discord application ("Live Recorder Studio"),
# registered once by the maintainer at
# https://discord.com/developers/applications with artwork assets named
# ``logo`` (and optionally ``live``) uploaded to it. An Application ID is
# a public identifier, not a secret, so it ships in the source/build:
# every user gets the status by just ticking the setting — nobody needs
# their own developer app. A per-user ID in Settings overrides this.
# Maintainers: create the app once, upload the artwork, paste its
# Application ID here.
SHARED_CLIENT_ID = "1581849652481753111"

_OP_HANDSHAKE = 0
_OP_FRAME = 1
_OP_CLOSE = 2
_OP_PING = 3
_OP_PONG = 4

_MAX_FRAME = 1 << 20  # sanity bound on one IPC payload
_PIPE_SLOTS = range(10)
_BACKOFF_START_S = 1.0
_BACKOFF_MAX_S = 15.0
_HANDSHAKE_TIMEOUT_S = 10.0

# Discord text fields are capped at 128 bytes; stay comfortably under.
_TEXT_LIMIT = 120


def _truncate(text, limit=_TEXT_LIMIT):
    text = str(text or "").strip()
    if len(text.encode("utf-8")) <= limit:
        return text
    raw = text.encode("utf-8")[: max(0, limit - 3)]  # leave room for "…"
    return raw.decode("utf-8", "ignore").rstrip() + "…"


def _canonical(activity):
    if activity is None:
        return None
    return json.dumps(activity, sort_keys=True, separators=(",", ":"))


def _timestamps(epoch):
    try:
        start = int(float(epoch) * 1000)
    except (TypeError, ValueError):
        start = 0
    return {"start": start} if start > 0 else {}


def _buttons(*buttons):
    out = []
    for label, url in buttons:
        if label and url:
            out.append({"label": _truncate(label, 32), "url": str(url)})
    return out[:2]


def _assets(small_text=None):
    assets = {
        "large_image": "logo",
        "large_text": "Live Recorder Studio",
        # Clickable artwork: viewers land on the repo from the logo too.
        # Documented Activity asset field (see
        # docs/research-discord-rich-presence-buttons.md).
        "large_url": REPO_URL,
    }
    if small_text:
        assets["small_image"] = "live"
        assets["small_text"] = _truncate(small_text, 32)
    return assets


def build_activity(*, recordings=(), converting=(), watching=None,
                   live_count=0, max_concurrent=9, boot_at=0.0, now=None):
    """Build the SET_ACTIVITY payload for the current Studio state.

    ``recordings``/``converting`` are ``(username, started_at, status)``
    triples for running jobs; ``watching`` is ``(username, since)`` for
    an active preview or ``None``. Priority: recording, converting,
    watching, any creators live, idle. The elapsed timer Discord shows
    comes from ``timestamps.start``, so it is kept stable for as long as
    the underlying state lasts.
    """
    now = float(now or time.time())
    github = ("GitHub repository", REPO_URL)

    def _base(details, state, details_url):
        # type 0 (Playing) is the documented SET_ACTIVITY default other
        # clients send explicitly; status_display_type 2 puts `details`
        # (the clickable line) in the member-list status text instead of
        # the plain app name. details_url/state_url make the text itself
        # link out, which also covers surfaces where custom buttons do
        # not render (they never show on the owner's own profile).
        # `details` may be None (idle): Discord already shows the app
        # name ("Live Recorder Studio"), so repeating it as details only
        # clutters the card.
        activity = {
            "type": 0,
            "status_display_type": 2,
            "state": _truncate(state),
            "state_url": REPO_URL,
            "instance": False,
        }
        if details:
            activity["details"] = _truncate(details)
            activity["details_url"] = details_url
        return activity

    def _sorted(items):
        return sorted(items, key=lambda item: float(item[1] or 0) or now)

    def _tiktok(username):
        return f"https://www.tiktok.com/@{username}"

    rec = _sorted(recordings)
    if rec:
        username, started, _status = rec[0]
        if len(rec) == 1:
            activity = _base(
                f"Recording @{username}", "Capturing the stream", _tiktok(username)
            )
            activity["buttons"] = _buttons(
                github,
                (f"View @{username} on TikTok", _tiktok(username)),
            )
        else:
            activity = _base(
                f"Recording {len(rec)} creators",
                "Multi-recording session",
                REPO_URL,
            )
            activity["buttons"] = _buttons(github)
            activity["party"] = {
                "id": "tiktok-live-recorder-recordings",
                "size": [len(rec), max(len(rec), int(max_concurrent or len(rec)))],
            }
        activity.update({
            "timestamps": _timestamps(started or now),
            "assets": _assets("Recording"),
        })
        return activity

    conv = _sorted(converting)
    if conv:
        username, started, _status = conv[0]
        activity = _base(
            f"Converting @{username}'s recording",
            "Finishing the MP4",
            _tiktok(username),
        )
        activity.update({
            "timestamps": _timestamps(started or now),
            "assets": _assets("Converting"),
            "buttons": _buttons(github),
        })
        return activity

    if watching:
        username, since = watching
        activity = _base(f"Watching @{username}", "Live preview", _tiktok(username))
        activity.update({
            "timestamps": _timestamps(since or now),
            "assets": _assets(),
            "buttons": _buttons(
                github,
                (f"View @{username} on TikTok", _tiktok(username)),
            ),
        })
        return activity

    if live_count:
        state = (
            f"{live_count} creator live now" if live_count == 1
            else f"{live_count} creators live now"
        )
    else:
        state = "Browsing the Studio"
    # Idle: app name line + state only, no details repeat and no elapsed
    # timer (there is nothing playing yet). Member list shows the state.
    activity = _base(None, state, None)
    activity["status_display_type"] = 1
    activity.update({
        "assets": _assets(),
        "buttons": _buttons(github),
    })
    return activity


def _pipe_paths():
    if sys.platform == "win32":
        return [rf"\\.\pipe\discord-ipc-{i}" for i in _PIPE_SLOTS]
    runtime = os.environ.get("XDG_RUNTIME_DIR") or "/tmp"
    return [os.path.join(runtime, f"discord-ipc-{i}") for i in _PIPE_SLOTS]


def _set_activity_payload(activity):
    return {
        "cmd": "SET_ACTIVITY",
        "args": {"pid": os.getpid(), "activity": activity},
        "nonce": str(uuid.uuid4()),
    }


def _frame_bytes(opcode, payload_bytes):
    return struct.pack("<II", opcode, len(payload_bytes)) + payload_bytes


class _Protocol(asyncio.Protocol):
    """Parses framed IPC messages and feeds them to the client."""

    def __init__(self, client, conn):
        self._client = client
        self._conn = conn
        self._buffer = bytearray()
        self.transport = None

    def connection_made(self, transport):
        self.transport = transport
        self._conn["transport"] = transport

    def data_received(self, data):
        self._buffer += data
        while len(self._buffer) >= 8:
            opcode, length = struct.unpack_from("<II", self._buffer, 0)
            if length > _MAX_FRAME:
                if not self._conn["lost"].done():
                    self._conn["lost"].set_result(None)
                if self.transport:
                    self.transport.close()
                return
            if len(self._buffer) < 8 + length:
                return
            payload = bytes(self._buffer[8:8 + length])
            del self._buffer[:8 + length]
            self._client._on_frame(self._conn, opcode, payload)

    def connection_lost(self, _exc):
        if not self._conn["lost"].done():
            self._conn["lost"].set_result(None)


class DiscordRpc:
    """Thread-safe Rich Presence publisher with auto-reconnect.

    ``configure``/``update``/``shutdown`` may be called from any thread;
    all socket work happens on the owned event-loop thread. ``log`` is
    called as ``log(level, message)`` for notable transitions only.
    """

    def __init__(self, log=None):
        self._log = log or (lambda level, message: None)
        self._lock = threading.Lock()
        self._enabled = False
        self._client_id = ""
        self._desired = None          # activity dict or None (cleared)
        self._desired_key = None      # canonical JSON of _desired
        self._sent_key = None         # canonical JSON last sent here
        self._state = "off"           # off|no-id|searching|connecting|connected|invalid
        self._invalid_id = ""
        self._thread = None
        self._loop = None
        self._stop = threading.Event()
        self._changed = None          # asyncio.Event, created in _run

    # ------------------------------------------------------------ public API
    def configure(self, enabled, client_id):
        enabled = bool(enabled)
        client_id = str(client_id or "").strip()
        with self._lock:
            changed = (enabled, client_id) != (self._enabled, self._client_id)
            self._enabled = enabled
            self._client_id = client_id
            if not enabled:
                self._state = "off"
            elif not client_id:
                self._state = "no-id"
            elif client_id == self._invalid_id:
                self._state = "invalid"
            elif self._state in ("off", "no-id", "invalid"):
                self._state = "searching"
            thread = self._thread
        if changed and enabled and client_id and (thread is None or not thread.is_alive()):
            self._stop.clear()
            thread = threading.Thread(
                target=self._run, daemon=True, name="discord-rpc"
            )
            with self._lock:
                self._thread = thread
            thread.start()
        elif changed:
            self._wake()

    def update(self, activity):
        """Queue a new desired activity dict (or None to clear)."""
        key = _canonical(activity)
        with self._lock:
            if key == self._desired_key:
                return
            self._desired_key = key
            self._desired = copy.deepcopy(activity) if activity else None
        self._wake()

    def status(self):
        with self._lock:
            return {
                "state": self._state,
                "enabled": self._enabled,
                "has_client_id": bool(self._client_id),
                "connected": self._state == "connected",
            }

    def shutdown(self):
        self._stop.set()
        self._wake()
        thread = self._thread
        if thread is not None and thread.is_alive() \
                and thread is not threading.current_thread():
            thread.join(timeout=4.0)
        with self._lock:
            self._thread = None
            self._state = "off"

    # ------------------------------------------------------------ internals
    def _wake(self):
        loop, changed = self._loop, self._changed
        if loop is None or changed is None:
            return
        try:
            loop.call_soon_threadsafe(changed.set)
        except RuntimeError:
            pass

    def _config(self):
        with self._lock:
            return self._enabled, self._client_id

    def _set_state(self, state):
        with self._lock:
            self._state = state

    def _note(self, level, message):
        try:
            self._log(level, message)
        except Exception:
            pass

    def _run(self):
        loop = asyncio.new_event_loop()
        asyncio.set_event_loop(loop)
        with self._lock:
            self._loop = loop
        self._changed = asyncio.Event()
        try:
            loop.run_until_complete(self._main())
        except Exception:
            pass
        finally:
            try:
                loop.close()
            except Exception:
                pass
            with self._lock:
                if self._loop is loop:
                    self._loop = None
                self._changed = None

    async def _wait_changed(self, timeout=1.0):
        try:
            await asyncio.wait_for(self._changed.wait(), timeout)
        except asyncio.TimeoutError:
            pass
        self._changed.clear()

    async def _main(self):
        backoff = _BACKOFF_START_S
        while not self._stop.is_set():
            enabled, client_id = self._config()
            if not enabled or not client_id:
                await self._wait_changed(1.0)
                continue
            with self._lock:
                invalid = client_id == self._invalid_id
            if invalid:
                self._set_state("invalid")
                await self._wait_changed(1.0)
                continue
            outcome = await self._connect_once(client_id)
            if self._stop.is_set():
                break
            if outcome == "invalid":
                await self._wait_changed(1.0)
                continue
            if outcome == "connected":
                backoff = _BACKOFF_START_S
            backoff = min(backoff * 1.6, _BACKOFF_MAX_S)
            await self._wait_changed(backoff)

    async def _connect_once(self, client_id):
        """One connection attempt; returns 'connected'/'invalid'/''."""
        loop = asyncio.get_running_loop()
        conn = {
            "transport": None,
            "ready": loop.create_future(),
            "lost": loop.create_future(),
            "close": None,
        }

        def factory():
            return _Protocol(self, conn)

        transport = None
        for path in _pipe_paths():
            if self._stop.is_set() or self._config() != (True, client_id):
                return ""
            try:
                if sys.platform == "win32":
                    found, _proto = await asyncio.wait_for(
                        loop.create_pipe_connection(factory, path), timeout=3.0
                    )
                else:
                    found, _proto = await asyncio.wait_for(
                        loop.create_unix_connection(factory, path), timeout=3.0
                    )
            except (OSError, asyncio.TimeoutError, RuntimeError):
                continue
            transport = found
            # connection_made may not have run yet on pipe transports;
            # the returned transport is authoritative for writing.
            conn["transport"] = found
            break
        if transport is None:
            self._set_state("searching")
            return ""

        self._set_state("connecting")
        with self._lock:
            self._sent_key = None
        self._write(conn, _OP_HANDSHAKE, {
            "v": 1, "client_id": client_id,
        })
        try:
            ready = bool(await asyncio.wait_for(
                conn["ready"], timeout=_HANDSHAKE_TIMEOUT_S
            ))
        except (asyncio.TimeoutError, asyncio.CancelledError):
            ready = False
        if not ready:
            close = conn["close"] or {}
            code = close.get("code")
            message = str(close.get("message") or "")
            invalid = code == 4000 or "invalid" in message.lower()
            self._close_transport(conn)
            if invalid:
                with self._lock:
                    self._invalid_id = client_id
                    self._state = "invalid"
                self._note(
                    "warn",
                    "Discord rejected the Application ID — check "
                    "Settings → Discord Application ID.",
                )
                return "invalid"
            return ""

        self._set_state("connected")
        self._note("info", "Connected to Discord — Rich Presence is on.")
        await self._send_desired(conn, force=True)

        # Pump until the connection drops, we are stopped, or the
        # configuration (enabled / client id) changes under us.
        while not conn["lost"].done():
            if self._stop.is_set() or self._config() != (True, client_id):
                break
            await self._wait_changed(0.5)
            if conn["lost"].done():
                break
            if self._stop.is_set() or self._config() != (True, client_id):
                break
            await self._send_desired(conn)

        connected_still = not conn["lost"].done()
        if connected_still:
            # Disabling/shutdown/new id: clear so Discord drops the
            # status immediately, then close.
            self._send_activity(conn, None)
        self._close_transport(conn)
        with self._lock:
            self._sent_key = None
            if self._state == "connected":
                self._state = "searching" if self._enabled else "off"
        return "connected" if connected_still else ""

    async def _send_desired(self, conn, force=False):
        with self._lock:
            desired, key = self._desired, self._desired_key
            sent = self._sent_key
        if not force and key == sent:
            return
        if desired is None and sent is None:
            return
        if self._send_activity(conn, desired):
            with self._lock:
                self._sent_key = key

    def _send_activity(self, conn, activity):
        transport = conn.get("transport")
        if transport is None or conn["lost"].done():
            return False
        try:
            self._write(conn, _OP_FRAME, _set_activity_payload(activity))
            return True
        except Exception:
            return False

    def _write(self, conn, opcode, obj):
        transport = conn.get("transport")
        if transport is None or transport.is_closing():
            return False
        body = json.dumps(obj).encode("utf-8")
        try:
            transport.write(_frame_bytes(opcode, body))
            return True
        except Exception:
            return False

    def _on_frame(self, conn, opcode, payload):
        if opcode == _OP_PING:
            transport = conn.get("transport")
            if transport is not None and not transport.is_closing():
                try:
                    transport.write(_frame_bytes(_OP_PONG, payload))
                except Exception:
                    pass
            return
        if opcode == _OP_CLOSE:
            try:
                conn["close"] = json.loads(payload.decode("utf-8", "ignore"))
            except Exception:
                conn["close"] = {}
            if not conn["lost"].done():
                conn["lost"].set_result(None)
            if not conn["ready"].done():
                conn["ready"].set_result(False)
            return
        if opcode != _OP_FRAME:
            return
        try:
            obj = json.loads(payload.decode("utf-8", "ignore"))
        except Exception:
            return
        if obj.get("evt") == "READY" or obj.get("cmd") == "DISPATCH":
            if not conn["ready"].done():
                conn["ready"].set_result(True)

    @staticmethod
    def _close_transport(conn):
        transport = conn.get("transport")
        if transport is not None:
            try:
                transport.close()
            except Exception:
                pass
        conn["transport"] = None
