"""Embedded SQLite persistence for the webapp application state.

This module is the embedded database the app uses to persist the same payload
that used to live in ``gui_state.json``: accounts, settings, per-account stats
and the sessions log.  It depends only on the standard library plus the local
``paths`` helper, so it can be imported and unit tested without starting the
web server or any of the app's other services.

Persistence model
-----------------
The public API speaks in *payload dicts* with exactly the same keys as the old
JSON file::

    {
        "schema_version": 1,
        "settings": {"key": <json value>, ...},
        "order": ["lowercase-username", ...],
        "stats": {"username": {"samples": [[ts, viewers], ...],
                               "sessions": int, "seconds": float}, ...},
        "sessions_log": [<session dict>, ...],
        "accounts": [{"username", "auto_record", "added", "room_id",
                      "cookie_profile", "tags", "notes", "priority"}, ...],
    }

Internally that payload is normalised into real tables (``meta``, ``settings``,
``accounts``, ``stats``, ``sessions``).  Nested / variable-shape values are
stored as JSON text, so no field is lost and secrets-capable fields such as
``cookie_profile`` are preserved verbatim.

Thread safety and atomicity
---------------------------
``AppState`` calls save() from several worker threads.  A single connection is
opened with ``check_same_thread=False`` and every operation is guarded by an
``RLock``.  save() replaces the whole state inside one ``BEGIN IMMEDIATE``
transaction, so readers never observe a half-written state and concurrent
writers are serialised (no torn writes).

Robustness
----------
* A missing/unreadable database yields safe empty defaults, but transient
  SQLite errors (busy, locked, read-only, I/O) are retried and never treated as
  corruption.  Only a genuine file-format failure (bad header / failed
  ``PRAGMA quick_check``) triggers quarantine.
* Quarantine **renames** the database and its sidecars to
  ``<name>.corrupt-<timestamp>-<token>``; nothing is unlinked, so a user can
  recover data manually.
* Tables with an unexpected shape are rebuilt in place, keeping the original
  as a ``<table>_backup_*`` table and copying compatible columns; unrelated
  tables are untouched.
* ``save()`` refuses to overwrite a non-empty database with an empty payload
  unless ``allow_empty=True`` is passed explicitly, so a failed load can never
  silently erase real state.  It also refuses to write when the stored schema
  version is newer than this build understands.

Integration
-----------
``AppState`` (``src/gui/webapp/state.py``) owns one instance, e.g.::

    self.storage = StateStorage()          # <app data>/gui_state.sqlite3
    raw = self.storage.load()              # in _load()
    self.storage.save(payload)             # in save()
    self.storage.close()                   # in shutdown()
"""
from __future__ import annotations

import json
import logging
import sqlite3
import threading
import time
import uuid
from datetime import datetime, timezone
from pathlib import Path

from gui.webapp.paths import state_db_path

__all__ = [
    "CURRENT_SCHEMA_VERSION",
    "DEFAULT_PATH",
    "StateStorage",
    "StateStorageError",
    "StateSchemaTooNew",
    "default_payload",
]

_LOG = logging.getLogger(__name__)

DEFAULT_PATH = state_db_path()

# Version 1 is the baseline (the payload written by the JSON implementation).
# Bump this and extend _upgrade() when the on-disk layout changes.
CURRENT_SCHEMA_VERSION = 1

_SQLITE_HEADER = b"SQLite format 3\x00"
_BUSY_TIMEOUT_S = 5.0
_BUSY_RETRIES = 3
_RETRY_DELAYS = (0.05, 0.15)
_CORRUPT_MARKERS = (
    "file is not a database",
    "not a database",
    "database disk image is malformed",
    "malformed database",
)

_TABLE_DDL = {
    "meta": (
        "CREATE TABLE IF NOT EXISTS meta ("
        "key TEXT PRIMARY KEY, value TEXT NOT NULL)"
    ),
    "settings": (
        "CREATE TABLE IF NOT EXISTS settings ("
        "key TEXT PRIMARY KEY, value TEXT NOT NULL)"
    ),
    "accounts": (
        "CREATE TABLE IF NOT EXISTS accounts ("
        "username TEXT PRIMARY KEY, sort_order INTEGER NOT NULL DEFAULT 0, "
        "payload TEXT NOT NULL)"
    ),
    "stats": (
        "CREATE TABLE IF NOT EXISTS stats ("
        "username TEXT PRIMARY KEY, payload TEXT NOT NULL)"
    ),
    "sessions": (
        "CREATE TABLE IF NOT EXISTS sessions ("
        "id INTEGER PRIMARY KEY AUTOINCREMENT, payload TEXT NOT NULL)"
    ),
}
_EXPECTED_COLUMNS = {
    "meta": ("key", "value"),
    "settings": ("key", "value"),
    "accounts": ("username", "sort_order", "payload"),
    "stats": ("username", "payload"),
    "sessions": ("id", "payload"),
}

_REQUIRED_COLUMNS = {
    "meta": ("key", "value"),
    "settings": ("key", "value"),
    "accounts": ("username", "payload"),
    "stats": ("username", "payload"),
    "sessions": ("payload",),
}

_KNOWN_KEYS = (
    "schema_version", "settings", "order", "stats", "sessions_log", "accounts",
)


class StateStorageError(RuntimeError):
    """Raised when a write would be unsafe (e.g. clobbering real state)."""


class StateSchemaTooNew(StateStorageError, ValueError):
    """Raised when the on-disk schema is newer than this build understands."""


def default_payload() -> dict:
    """Return a fresh, empty payload in the canonical JSON shape."""
    return {
        "schema_version": CURRENT_SCHEMA_VERSION,
        "settings": {},
        "order": [],
        "stats": {},
        "sessions_log": [],
        "accounts": [],
    }


def _encode(value) -> str:
    """JSON-encode a value for storage; never fail on odd app values."""
    try:
        return json.dumps(value, ensure_ascii=False, default=str)
    except (TypeError, ValueError):
        return json.dumps(str(value), ensure_ascii=False)


def _decode(text, fallback):
    """JSON-decode a stored value, returning ``fallback`` on any bad data."""
    try:
        return json.loads(text)
    except (TypeError, ValueError):
        return fallback


def _version(value) -> int:
    """Normalise a schema version (bad/missing values mean the baseline)."""
    try:
        return int(value)
    except (TypeError, ValueError):
        return CURRENT_SCHEMA_VERSION


def _is_busy(exc: BaseException) -> bool:
    message = str(exc).lower()
    return "locked" in message or "busy" in message


def _stamp() -> str:
    return datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + uuid.uuid4().hex[:8]


class StateStorage:
    """Thread-safe SQLite-backed replacement for ``gui_state.json``.

    Args:
        path: Database file location.  Defaults to the app-data
            ``gui_state.sqlite3``; tests can pass a temporary path.

    All public methods are safe to call from multiple threads.  The connection
    is created lazily, so constructing an instance performs no I/O.
    """

    def __init__(self, path=None):
        self._path = Path(path) if path is not None else Path(DEFAULT_PATH)
        self._lock = threading.RLock()
        self._conn: sqlite3.Connection | None = None
        self.last_load_error: Exception | None = None

    # ------------------------------------------------------------------ public
    @property
    def path(self) -> Path:
        """Path to the SQLite database file."""
        return self._path

    def load(self) -> dict:
        """Read the persisted state and return it in the canonical payload shape.

        A genuinely missing/corrupt database yields safe defaults.  Transient
        errors are retried in ``_open()``; if one still escapes, defaults are
        returned but **no** destructive file operation is performed.
        """
        with self._lock:
            try:
                conn = self._open()
                version = self._version(conn)
                self._upgrade(conn, version)
                # Report the version actually left on disk (an upgrade may
                # have advanced the marker during this load).
                payload = self._read_payload(conn, self._version(conn))
                self.last_load_error = None
                return payload
            except sqlite3.DatabaseError as exc:
                _LOG.warning("Could not load state from %s: %s", self._path, exc)
                self.last_load_error = exc
                conn = self._conn
                if (
                    conn is not None
                    and not _is_busy(exc)
                    and self._is_file_corruption(conn, exc)
                ):
                    _LOG.warning(
                        "Quarantining corrupt state database %s: %s",
                        self._path, exc,
                    )
                    try:
                        conn.close()
                    except sqlite3.Error:
                        pass
                    self._conn = None
                    self._quarantine_file()
                    # Recovery snapshot restoration happens in AppState only if
                    # we return a genuinely empty (not merely unreadable) DB.
                    fresh = self._connect()
                    self._create_schema(fresh)
                    self._conn = fresh
                    self.last_load_error = None
                    return default_payload()
                self._invalidate()
                return default_payload()
            except Exception as exc:  # never break app startup over stored state
                _LOG.warning("Could not load state from %s: %s", self._path, exc)
                self.last_load_error = exc
                self._invalidate()
                return default_payload()

    def save(self, payload: dict, *, allow_empty: bool = False) -> None:
        """Atomically replace the persisted state with ``payload``.

        Only known keys are persisted; extra keys are ignored.  The whole
        replacement happens in one transaction, so a failure rolls back and
        leaves the previously saved state intact.

        Safety guards:
        * an empty payload cannot replace a non-empty database unless
          ``allow_empty=True`` (protects against a failed load clobbering data);
        * a database with a newer schema version is never written.
        """
        with self._lock:
            conn = self._open()
            if not isinstance(payload, dict):
                payload = {}
            payload_version = _version(payload.get("schema_version", CURRENT_SCHEMA_VERSION))
            if payload_version > CURRENT_SCHEMA_VERSION:
                raise StateSchemaTooNew(
                    f"state schema {payload_version} is newer than supported "
                    f"version {CURRENT_SCHEMA_VERSION}; refusing to write"
                )

            settings_value = payload.get("settings")
            settings_value = settings_value if isinstance(settings_value, dict) else {}
            accounts = payload.get("accounts")
            accounts = accounts if isinstance(accounts, list) else []
            order = payload.get("order")
            order = order if isinstance(order, list) else []
            stats_value = payload.get("stats")
            stats_value = stats_value if isinstance(stats_value, dict) else {}
            sessions = payload.get("sessions_log")
            sessions = sessions if isinstance(sessions, list) else []

            normalised_order = list(dict.fromkeys(
                str(name).lower() for name in order
            ))
            position = {name: i for i, name in enumerate(normalised_order)}

            # Deduplicate normalised keys: a case collision must not turn into
            # a UNIQUE violation that rolls back the entire state write.
            account_by_key = {}
            for index, account in enumerate(accounts):
                if not isinstance(account, dict):
                    continue
                username = str(account.get("username") or "").lower()
                if not username:
                    continue
                account_by_key[username] = (
                    position.get(username, len(normalised_order) + index),
                    _encode(account),
                )
            account_rows = [
                (username, sort_order, encoded)
                for username, (sort_order, encoded) in account_by_key.items()
            ]

            stat_by_key = {}
            for username, value in stats_value.items():
                username = str(username).lower()
                if isinstance(value, dict):
                    stat_by_key[username] = _encode(value)
            stat_rows = list(stat_by_key.items())

            session_rows = [
                (_encode(entry),)
                for entry in sessions
                if isinstance(entry, dict)
            ]
            setting_by_key = {
                str(key): _encode(value)
                for key, value in settings_value.items()
            }
            setting_rows = list(setting_by_key.items())

            for attempt in range(_BUSY_RETRIES):
                try:
                    conn.execute("BEGIN IMMEDIATE")
                    # Re-check safety *inside* BEGIN IMMEDIATE. Another process
                    # or instance may have committed data/version changes since
                    # payload construction; check-then-act outside this write
                    # transaction is not sufficient.
                    try:
                        stored_version = self._version(conn)
                    except sqlite3.Error:
                        stored_version = CURRENT_SCHEMA_VERSION
                    if stored_version > CURRENT_SCHEMA_VERSION:
                        raise StateSchemaTooNew(
                            f"state schema {stored_version} is newer than supported "
                            f"version {CURRENT_SCHEMA_VERSION}; refusing to write"
                        )
                    if payload_version > CURRENT_SCHEMA_VERSION:
                        raise StateSchemaTooNew(
                            f"state schema {payload_version} is newer than supported "
                            f"version {CURRENT_SCHEMA_VERSION}; refusing to write"
                        )
                    version = max(payload_version, stored_version)
                    if (
                        not allow_empty
                        and not (account_rows or setting_rows or stat_rows or session_rows)
                        and self._has_rows(conn)
                    ):
                        raise StateStorageError(
                            "refusing to overwrite a non-empty state database with an "
                            "empty payload"
                        )
                    conn.execute("DELETE FROM settings")
                    conn.executemany(
                        "INSERT INTO settings(key, value) VALUES (?, ?)", setting_rows
                    )
                    conn.execute("DELETE FROM accounts")
                    conn.executemany(
                        "INSERT INTO accounts(username, sort_order, payload) "
                        "VALUES (?, ?, ?)",
                        account_rows,
                    )
                    conn.execute("DELETE FROM stats")
                    conn.executemany(
                        "INSERT INTO stats(username, payload) VALUES (?, ?)", stat_rows
                    )
                    conn.execute("DELETE FROM sessions")
                    conn.executemany(
                        "INSERT INTO sessions(payload) VALUES (?)", session_rows
                    )
                    conn.execute(
                        "INSERT OR REPLACE INTO meta(key, value) VALUES ('schema_version', ?)",
                        (str(version),),
                    )
                    conn.execute(
                        "INSERT OR REPLACE INTO meta(key, value) VALUES ('order', ?)",
                        (_encode(normalised_order),),
                    )
                    conn.commit()
                    break
                except sqlite3.OperationalError as exc:
                    if getattr(conn, "in_transaction", False):
                        try:
                            conn.rollback()
                        except sqlite3.Error:
                            pass
                    if _is_busy(exc) and attempt + 1 < _BUSY_RETRIES:
                        time.sleep(_RETRY_DELAYS[min(attempt, len(_RETRY_DELAYS) - 1)])
                        continue
                    raise
                except Exception:
                    if getattr(conn, "in_transaction", False):
                        try:
                            conn.rollback()
                        except sqlite3.Error:
                            pass
                    raise

    def get_meta(self, key: str, default=None):
        """Return a ``meta`` value (used for one-time migration markers)."""
        with self._lock:
            conn = self._open()
            row = conn.execute(
                "SELECT value FROM meta WHERE key = ?", (str(key),)
            ).fetchone()
            return row[0] if row else default

    def set_meta(self, key: str, value) -> None:
        """Persist a ``meta`` value in its own small transaction."""
        with self._lock:
            conn = self._open()
            conn.execute(
                "INSERT OR REPLACE INTO meta(key, value) VALUES (?, ?)",
                (str(key), str(value)),
            )

    def close(self) -> None:
        """Checkpoint WAL if active and close the connection."""
        with self._lock:
            if self._conn is not None:
                try:
                    self._conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")
                except sqlite3.Error:
                    pass
        self._invalidate()

    def backup_to(self, target_path) -> bool:
        """Write an atomic, consistent SQLite backup to ``target_path``."""
        import os
        target = Path(target_path)
        tmp = target.with_name(f"{target.name}.tmp-{uuid.uuid4().hex[:8]}")
        with self._lock:
            try:
                conn = self._open()
                target.parent.mkdir(parents=True, exist_ok=True)
                dest = sqlite3.connect(str(tmp))
                try:
                    conn.backup(dest)
                finally:
                    dest.close()
                os.replace(tmp, target)
                return True
            except Exception as exc:
                _LOG.debug("Could not write state backup %s: %s", target, exc)
                return False
            finally:
                try:
                    tmp.unlink(missing_ok=True)
                except OSError:
                    pass

    def has_saved_accounts(self) -> bool:
        """Return True if the on-disk DB currently contains at least one account."""
        with self._lock:
            try:
                conn = self._open()
                return bool(conn.execute("SELECT 1 FROM accounts LIMIT 1").fetchone())
            except sqlite3.Error:
                return False

    # ----------------------------------------------------------------- private
    def _connect(self) -> sqlite3.Connection:
        parent = self._path.parent
        if str(parent):
            parent.mkdir(parents=True, exist_ok=True)
        conn = sqlite3.connect(
            str(self._path),
            timeout=_BUSY_TIMEOUT_S,
            check_same_thread=False,
            isolation_level=None,  # explicit BEGIN/COMMIT control
        )
        conn.execute(f"PRAGMA busy_timeout={int(_BUSY_TIMEOUT_S * 1000)}")
        return conn

    def _open(self) -> sqlite3.Connection:
        """Return the live connection, creating/repairing the DB as needed."""
        if self._conn is not None:
            return self._conn
        conn = self._connect()
        for attempt in range(_BUSY_RETRIES):
            try:
                self._create_schema(conn)
                self._conn = conn
                return conn
            except sqlite3.OperationalError as exc:
                # Busy/locked/read-only/I/O errors are transient or
                # environmental.  NEVER quarantine the user's file for these.
                if _is_busy(exc) and attempt + 1 < _BUSY_RETRIES:
                    _LOG.warning(
                        "State database busy on %s (attempt %s/%s): %s",
                        self._path, attempt + 1, _BUSY_RETRIES, exc,
                    )
                    time.sleep(_RETRY_DELAYS[min(attempt, len(_RETRY_DELAYS) - 1)])
                    continue
                conn.close()
                raise
            except sqlite3.DatabaseError as exc:
                if self._is_file_corruption(conn, exc):
                    _LOG.warning(
                        "Quarantining corrupt state database %s: %s", self._path, exc
                    )
                    conn.close()
                    self._quarantine_file()
                    conn = self._connect()
                    self._create_schema(conn)
                    self._conn = conn
                    return conn
                conn.close()
                raise
        raise StateStorageError("could not open state database")  # pragma: no cover

    def _header_state(self) -> str:
        """Return 'missing', 'empty', 'ok' or 'bad' for the DB file header."""
        try:
            with self._path.open("rb") as fh:
                header = fh.read(16)
        except OSError:
            return "missing"
        if not header:
            return "empty"  # a zero-byte file is a valid new SQLite database
        return "ok" if header == _SQLITE_HEADER else "bad"

    def _is_file_corruption(self, conn: sqlite3.Connection, exc: BaseException) -> bool:
        """Only a genuine file-format failure may trigger quarantine."""
        message = str(exc).lower()
        if any(marker in message for marker in _CORRUPT_MARKERS):
            return True
        if self._header_state() == "bad":
            return True
        try:
            row = conn.execute("PRAGMA quick_check").fetchone()
        except sqlite3.Error:
            return False  # locked/read-only: not corruption
        return bool(row and row[0] and row[0] != "ok")

    def _quarantine_file(self) -> None:
        """Rename an unusable DB and sidecars so data remains recoverable."""
        suffix = ".corrupt-" + _stamp()
        paths = [self._path]
        paths.extend(
            Path(str(self._path) + ext)
            for ext in ("-journal", "-wal", "-shm")
        )
        for path in paths:
            try:
                if not path.exists():
                    continue
                target = Path(str(path) + suffix)
                path.rename(target)
                _LOG.error("Quarantined %s -> %s", path, target)
            except OSError as rename_exc:
                _LOG.error("Could not quarantine %s: %s", path, rename_exc)

    def _create_schema(self, conn: sqlite3.Connection) -> None:
        """Create missing tables and self-heal wrong-shaped ones atomically."""
        conn.execute("BEGIN IMMEDIATE")
        try:
            for table, ddl in _TABLE_DDL.items():
                info = {
                    str(row[1]): str(row[2]).upper()
                    for row in conn.execute(f"PRAGMA table_info({table})")
                }
                if not info:
                    conn.execute(ddl)
                elif set(info) != set(_EXPECTED_COLUMNS[table]):
                    self._repair_table(conn, table, ddl, info)
            conn.execute(
                "INSERT OR IGNORE INTO meta(key, value) VALUES ('schema_version', ?)",
                (str(CURRENT_SCHEMA_VERSION),),
            )
            conn.execute(
                "INSERT OR IGNORE INTO meta(key, value) VALUES ('order', '[]')"
            )
            conn.commit()
            try:
                conn.execute("PRAGMA journal_mode=WAL")
                conn.execute("PRAGMA synchronous=NORMAL")
            except sqlite3.OperationalError:
                pass
        except Exception:
            if getattr(conn, "in_transaction", False):
                conn.rollback()
            raise

    @staticmethod
    def _repair_table(conn, table, ddl, info) -> None:
        """Rebuild a malformed table, keeping the original as a backup table."""
        backup = f"{table}_backup_{_stamp()}"
        conn.execute(f'ALTER TABLE "{table}" RENAME TO "{backup}"')
        conn.execute(ddl)
        common = [name for name in _EXPECTED_COLUMNS[table] if name in info]
        # Copy every column that exists in both shapes. Missing optional columns
        # receive schema defaults instead of making us drop intact columns and
        # rows. Required columns gate copying because they have no usable
        # default in SQLite.
        if all(name in info for name in _REQUIRED_COLUMNS[table]):
            columns = ", ".join(f'"{name}"' for name in common)
            conn.execute(
                f'INSERT INTO "{table}"({columns}) SELECT {columns} FROM "{backup}"'
            )
        _LOG.warning(
            "Rebuilt malformed state table %s; original preserved as %s",
            table, backup,
        )

    def _version(self, conn: sqlite3.Connection) -> int:
        row = conn.execute(
            "SELECT value FROM meta WHERE key = 'schema_version'"
        ).fetchone()
        return _version(row[0] if row else CURRENT_SCHEMA_VERSION)

    @staticmethod
    def _upgrade(conn: sqlite3.Connection, version: int) -> None:
        """Migrate stored data forward to CURRENT_SCHEMA_VERSION in place.

        Version 1 needs no structural changes; the payload fields are already
        normalised by load().  Future versions should add ascending migration
        steps here (each in its own transaction) before updating the marker.
        """
        if version < CURRENT_SCHEMA_VERSION:
            try:
                conn.execute(
                    "UPDATE meta SET value = ? WHERE key = 'schema_version'",
                    (str(CURRENT_SCHEMA_VERSION),),
                )
            except sqlite3.Error as exc:  # e.g. read-only DB: keep reading anyway
                _LOG.warning("Could not upgrade state schema marker: %s", exc)
        elif version > CURRENT_SCHEMA_VERSION:
            _LOG.warning(
                "State schema %s is newer than supported version %s; "
                "reading it without downgrading (writes are disabled).",
                version,
                CURRENT_SCHEMA_VERSION,
            )

    def _has_rows(self, conn: sqlite3.Connection) -> bool:
        for table in ("settings", "accounts", "stats", "sessions"):
            if conn.execute(f"SELECT 1 FROM {table} LIMIT 1").fetchone():
                return True
        return False

    def _read_payload(self, conn: sqlite3.Connection, version: int) -> dict:
        settings = {}
        for key, value in conn.execute("SELECT key, value FROM settings"):
            settings[str(key)] = _decode(value, None)

        row = conn.execute(
            "SELECT value FROM meta WHERE key = 'order'"
        ).fetchone()
        stored_order = _decode(row[0], []) if row else []
        if not isinstance(stored_order, list):
            stored_order = []

        accounts = []
        for username, payload in conn.execute(
            "SELECT username, payload FROM accounts ORDER BY sort_order, username"
        ):
            data = _decode(payload, {})
            if not isinstance(data, dict):
                data = {}
            data.setdefault("username", username)
            accounts.append(data)

        # Trust the stored order, then append any account missing from it so a
        # partial database can never make an account disappear.
        by_key = {}
        for account in accounts:
            key = str(account.get("username") or "").lower()
            if key:
                by_key.setdefault(key, account)
        ordered = []
        seen = set()
        for name in stored_order:
            name = str(name).lower()
            if name in by_key and name not in seen:
                ordered.append(by_key[name])
                seen.add(name)
        for name, account in by_key.items():
            if name not in seen:
                ordered.append(account)
                seen.add(name)

        stats = {}
        for username, payload in conn.execute("SELECT username, payload FROM stats"):
            data = _decode(payload, {})
            if isinstance(data, dict):
                stats[str(username).lower()] = data

        sessions = []
        for (payload,) in conn.execute("SELECT payload FROM sessions ORDER BY id"):
            data = _decode(payload, None)
            if isinstance(data, dict):
                sessions.append(data)

        return {
            "schema_version": version,
            "settings": settings,
            "order": [str(a.get("username") or "").lower() for a in ordered],
            "stats": stats,
            "sessions_log": sessions,
            "accounts": ordered,
        }

    def _invalidate(self) -> None:
        with self._lock:
            conn, self._conn = self._conn, None
            if conn is not None:
                try:
                    conn.close()
                except sqlite3.Error:
                    pass


if __name__ == "__main__":  # pragma: no cover - tiny manual smoke demo
    demo = StateStorage()
    demo.save({
        "schema_version": CURRENT_SCHEMA_VERSION,
        "settings": {"theme": "dark"},
        "order": ["demo"],
        "stats": {"demo": {"samples": [], "sessions": 0, "seconds": 0.0}},
        "sessions_log": [],
        "accounts": [{"username": "demo", "auto_record": False}],
    })
    print(json.dumps(demo.load(), indent=2, sort_keys=True))
    demo.close()
