#!/bin/sh
set -eu
umask 077
CONFIG="${NBCO_WORKER_CONFIG:-$HOME/.config/nbco/worker.json}"
mkdir -p "$(dirname "$CONFIG")" "$HOME/nbco-work"

# Keep the legacy environment input out of all child processes.
code="${NBCO_BIND_CODE:-}"
unset NBCO_BIND_CODE
case "${1:-}" in
  bind)
    if [ "$#" -ne 1 ]; then
      echo '请只运行 bind，再按提示输入绑定码。' >&2
      exit 2
    fi
    : "${NBCO_SERVER:?请设置工作机能访问的 NBCO_SERVER 地址}"
    # A repeated bind with the same code can recover an interrupted exchange.
    exec nbco-worker bootstrap -config "$CONFIG" -install-service=false \
      -engine "${NBCO_ENGINE:-claude}" "$NBCO_SERVER" -
    ;;
  doctor|status|workspace|once|run)
    command=$1
    shift
    ;;
  ""|-*) command=run ;;
  *) echo '可用命令为 bind、doctor、status、workspace、once 和 run。' >&2; exit 2 ;;
esac

if [ ! -f "$CONFIG" ]; then
  if [ -z "${NBCO_SERVER:-}" ] || [ -z "$code" ]; then
    echo '尚未绑定。请先用 docker compose run --rm worker-xiaoma bind 交互绑定。' >&2
    exit 1
  fi
  printf '%s\n' "$code" | nbco-worker bootstrap -config "$CONFIG" -install-service=false \
    -engine "${NBCO_ENGINE:-claude}" "$NBCO_SERVER" -
fi
unset code
exec nbco-worker "$command" -config "$CONFIG" "$@"
