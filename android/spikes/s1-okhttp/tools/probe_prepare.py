"""Prepare env vars for the indicative OkHttp probe WITHOUT printing secrets.

Reads (read-only):
- %LOCALAPPDATA%\\TikTokLiveRecorder\\gui_state.sqlite3 accounts payloads
  (room_id + cookie_profile index only), and
- the cookie profile files' SHAPE/counts only, to map the global profile
  index (state.py:908-930 ordering, :991-1019 expansion) to a file + index.

Writes a PowerShell/env snippet to the path in $S1_PROBE_ENV_FILE containing
S1_COOKIE_FILE / S1_ROOM_IDS / S1_PROFILE_INDEX assignments. NEVER prints
cookie names/values, file names, usernames, device ids, or room ids to
stdout/stderr - diagnostic counts and payload KEY names only.
Delete the snippet immediately after dot-sourcing it.
"""
from __future__ import annotations

import json
import os
import sqlite3
import sys
from collections import Counter
from pathlib import Path


def count_profiles(path: Path) -> int:
    """Entries of one file that become profiles (state.py:1001-1006)."""
    try:
        value = json.loads(path.read_text(encoding="utf-8"))
    except Exception:
        return 0
    if isinstance(value, dict) and isinstance(value.get("cookies"), dict):
        entries = [value]
    elif isinstance(value, list):
        entries = value
    else:
        entries = [{"cookies": value}]
    count = 0
    for entry in entries:
        if not isinstance(entry, dict):
            continue
        cookies = entry.get("cookies", entry)
        if not isinstance(cookies, dict) or not cookies:
            continue
        count += 1
    return count


def ps_quote(value: str) -> str:
    return "'" + value.replace("'", "''") + "'"


def main() -> int:
    env_file = os.environ.get("S1_PROBE_ENV_FILE", "")
    if not env_file:
        print("REFUSED: set S1_PROBE_ENV_FILE (snippet is never printed)", file=sys.stderr)
        return 2
    base = Path(os.environ["LOCALAPPDATA"]) / "TikTokLiveRecorder"
    db_path = base / "gui_state.sqlite3"
    try:
        con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
        rows = con.execute("SELECT payload FROM accounts").fetchall()
        con.close()
    except Exception as exc:
        print(f"BLOCKED-db-unavailable: {type(exc).__name__}", file=sys.stderr)
        return 3
    accounts = []
    for (payload,) in rows:
        try:
            item = json.loads(payload)
        except Exception:
            continue
        if isinstance(item, dict):
            accounts.append(item)
    key_names = sorted({k for a in accounts for k in a.keys()})
    with_room = [a for a in accounts if str(a.get("room_id") or "").strip()]
    room_ids = []
    for account in with_room:
        rid = str(account.get("room_id")).strip()
        if rid and rid not in room_ids:
            room_ids.append(rid)
    room_ids = room_ids[:5]

    # Global profile index -> (file, index-within-file), state.py:908-930 order.
    extras = sorted(
        base.glob("cookies-*.json"),
        key=lambda p: (p.stat().st_mtime_ns, p.name),
    )
    files = ([base / "cookies.json"] if (base / "cookies.json").is_file() else []) + extras
    index_map: dict[int, tuple[Path, int]] = {}
    cursor = 0
    for path in files:
        for within in range(count_profiles(path)):
            index_map[cursor] = (path, within)
            cursor += 1
    print(
        f"diag: accounts={len(accounts)} with_room_id={len(with_room)} "
        f"payload_keys={key_names} cookie_files={len(files)} profiles_total={cursor}",
        file=sys.stderr,
    )
    if not room_ids or not index_map:
        print("BLOCKED: no room ids or no usable cookie profiles", file=sys.stderr)
        return 4

    wanted = Counter()
    for account in with_room:
        try:
            wanted[int(account.get("cookie_profile"))] += 1
        except Exception:
            continue
    target = wanted.most_common(1)[0][0] if wanted else 0
    if target not in index_map:
        target = 0
    chosen_file, within_index = index_map[target]
    snippet = (
        f"$env:S1_COOKIE_FILE = {ps_quote(str(chosen_file))}\n"
        f"$env:S1_ROOM_IDS = {ps_quote(','.join(room_ids))}\n"
        f"$env:S1_PROFILE_INDEX = {ps_quote(str(within_index))}\n"
        f"$env:S1_MAX_ROOMS = '5'\n"
        f"$env:S1_ROOM_INFO_MAX = '3'\n"
    )
    Path(env_file).write_text(snippet, encoding="utf-8")
    print(
        f"diag: prepared rooms={len(room_ids)} target_profile_global_index={target} "
        f"within_file_index={within_index} (values not printed)",
        file=sys.stderr,
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
