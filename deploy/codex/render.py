"""Render a matching system service and socket helper without reading login data."""

import argparse
from pathlib import Path
import pwd
import re

TEMPLATES = Path(__file__).resolve().parent
DEFAULT_LIBEXEC = "/usr/local/libexec/nbco-codex"


def unit_path(path):
    # Each path occurs in both an unquoted unit setting and a mount or PATH
    # list. Reject specifiers, quoting, delimiters and path traversal.
    if not re.fullmatch(r"(/[a-zA-Z0-9_.+-]+)+", path) or any(
        p in (".", "..") for p in path.split("/")
    ):
        raise ValueError(f"unsupported systemd path {path!r}")
    return path


def render(account, libexec=DEFAULT_LIBEXEC):
    user, uid = account.pw_name, account.pw_uid
    if not re.fullmatch(r"[a-zA-Z_][a-zA-Z0-9_.-]*", user) or uid < 0:
        raise ValueError("invalid service identity")
    values = {
        # UID 0 is the system manager default. Omit the redundant directive
        # so existing installations need no restart or unit change.
        "SERVICE_USER": f"User={user}\n" if uid else "",
        "HOME": unit_path(account.pw_dir),
        "UID": str(uid),
        "LIBEXEC": unit_path(libexec),
    }
    files = {}
    for name in ("nbco-codex.service", "discover.sh"):
        template = (TEMPLATES / (name + ".in")).read_text(encoding="utf-8")
        files[name] = re.sub(r"@([A-Z_]+)@", lambda m: values[m[1]], template)
    return files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--user", required=True, help="local account running NBCO")
    parser.add_argument("--libexec-dir", default=DEFAULT_LIBEXEC)
    parser.add_argument("--out", required=True, type=Path, help="empty staging directory")
    args = parser.parse_args()
    try:
        account = pwd.getpwnam(args.user)
    except KeyError:
        parser.error(f"unknown service user {args.user!r}")
    try:
        files = render(account, args.libexec_dir)
        args.out.mkdir(mode=0o700, exist_ok=True)
        if args.out.is_symlink() or any(args.out.iterdir()):
            parser.error("--out must be an empty directory, not a symlink")
        for name, content in files.items():
            with (args.out / name).open("x", encoding="utf-8") as output:
                output.write(content)
    except (ValueError, OSError) as exc:
        parser.error(str(exc))


if __name__ == "__main__":
    main()
