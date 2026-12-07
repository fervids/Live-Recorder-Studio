import json
import os

from utils.enums import Info


def banner() -> None:
    """
    Prints a banner with the name of the tool and its version number.
    """
    print(Info.BANNER, flush=True)


def read_cookies():
    """
    Load the bundled cookies template, returning {} when it is absent.
    """
    script_dir = os.path.dirname(os.path.abspath(__file__))
    config_path = os.path.join(script_dir, "..", "cookies.json")
    try:
        with open(config_path, "r", encoding="utf-8") as f:
            return json.load(f)
    except FileNotFoundError:
        return {}


def read_telegram_config():
    """Load validated Telegram configuration from app-data or legacy checkout."""
    script_dir = os.path.dirname(os.path.abspath(__file__))
    legacy_path = os.path.abspath(os.path.join(script_dir, "..", "telegram.json"))
    candidates = []
    try:
        from gui.webapp.paths import telegram_path

        candidates.append(os.fspath(telegram_path()))
    except Exception:
        pass
    candidates.extend((legacy_path, os.path.abspath("telegram.json")))
    # Keep source checkouts working but never require writing secrets into the
    # installed package tree. First configured per-user location wins.
    bundled_placeholder = {"api_id": "", "api_hash": "", "chat_id": "me"}
    seen = set()
    for config_path in candidates:
        if not config_path or config_path in seen:
            continue
        seen.add(config_path)
        try:
            with open(config_path, "r", encoding="utf-8") as f:
                raw = json.load(f)
        except FileNotFoundError:
            continue
        except (OSError, json.JSONDecodeError) as exc:
            raise RuntimeError(f"Could not read Telegram configuration at {config_path}") from exc
        if not isinstance(raw, dict):
            raise RuntimeError("Telegram configuration must be a JSON object")
        api_id = raw.get("api_id", "")
        api_hash = raw.get("api_hash", "")
        chat_id = raw.get("chat_id", "me")
        if api_id in (None, ""):
            api_id = ""
        elif isinstance(api_id, bool) or not isinstance(api_id, (int, str)):
            raise RuntimeError("Telegram configuration api_id must be numeric or blank")
        elif isinstance(api_id, str):
            stripped_id = api_id.strip()
            if stripped_id:
                try:
                    api_id = int(stripped_id)
                except ValueError as exc:
                    raise RuntimeError("Telegram configuration api_id must be numeric") from exc
            else:
                api_id = ""
        if api_hash in (None, ""):
            api_hash = ""
        elif not isinstance(api_hash, str):
            raise RuntimeError("Telegram configuration api_hash must be a string")
        if chat_id in (None, ""):
            chat_id = "me"
        elif isinstance(chat_id, bool) or not isinstance(chat_id, (str, int)):
            raise RuntimeError("Telegram configuration chat_id must be a string or integer")
        return {"api_id": api_id, "api_hash": api_hash, "chat_id": chat_id}
    return bundled_placeholder


def is_termux() -> bool:
    """
    Checks if the script is running in Termux.

    Returns:
        bool: True if running in Termux, False otherwise.
    """
    import distro
    import platform

    return platform.system().lower() == "linux" and distro.like() == ""


def is_windows() -> bool:
    """
    Checks if the script is running on Windows.

    Returns:
        bool: True if running on Windows, False otherwise.
    """
    import platform

    return platform.system().lower() == "windows"


def is_linux() -> bool:
    """
    Checks if the script is running on Linux.

    Returns:
        bool: True if running on Linux, False otherwise.
    """
    import platform

    return platform.system().lower() == "linux"
