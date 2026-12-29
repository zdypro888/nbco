"""Start one local systemd service using the shared JSON file on stdin."""

import json
import os
import sys


def service_env(service, data):
    def field(section, name):
        value = data["nbco"][section][name]
        if not isinstance(value, str) or not value.strip() or any(c in value for c in "\r\n\0"):
            raise ValueError(name)
        return value

    if service == "qdrant":
        return {"QDRANT__SERVICE__API_KEY": field("qdrant", "api_key")}
    if service == "telegram-bot-api":
        api_id = str(data["nbco"]["telegram"]["api_id"])
        if not api_id.isascii() or not api_id.isdecimal() or int(api_id) < 1:
            raise ValueError("api_id")
        return {"TELEGRAM_API_ID": api_id, "TELEGRAM_API_HASH": field("telegram", "api_hash")}
    raise ValueError("unsupported service")


def main():
    try:
        service = sys.argv[1]
        fields = service_env(service, json.load(sys.stdin))
    except (IndexError, KeyError, TypeError, ValueError, OSError):
        raise SystemExit("Invalid service or missing nbco fields in ~/.config/credentials") from None

    # Never pass the shared JSON descriptor, or key values in argv, to the daemon.
    with open(os.devnull, "rb") as devnull:
        os.dup2(devnull.fileno(), 0)
    command = "/usr/local/bin/" + service
    os.execve(command, [command, *sys.argv[2:]], {**os.environ, **fields})


if __name__ == "__main__":
    main()
