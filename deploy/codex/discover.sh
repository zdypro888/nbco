#!/bin/sh
# Implement the CLI's daemon discovery contract for an app-server managed
# by systemd. Never start or reconfigure the user's default daemon.
set -eu
[ "$#" -eq 3 ] && [ "$1" = app-server ] && [ "$2" = daemon ] && [ "$3" = start ] || exit 2
dir=/run/nbco-codex
socket=$dir/server.sock
if [ -L "$socket" ]; then
    # The daemon's private /tmp/codex-daemon-0 is bound to $dir. Resolve
    # only the expected hexadecimal filename, never follow a host /tmp link.
    target=$(readlink "$socket")
    name=${target##*/}
    [ "$target" = "/tmp/codex-daemon-0/$name" ] || exit 1
    case "$name" in ''|*[!0-9a-f]*) exit 1 ;; esac
    socket=$dir/$name
fi
[ ! -L "$socket" ] && [ -S "$socket" ] || exit 1
printf '{"socketPath":"%s"}\n' "$socket"
