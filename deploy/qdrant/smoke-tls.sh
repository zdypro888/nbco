#!/bin/sh
# Build a fresh loopback-only test instance. Never use a host database or key.
set -eu
umask 077
cd "$(dirname "$0")/../.."
work=$(mktemp -d)
container=
volume=
cleanup() {
  if [ -n "$container" ]; then docker rm -f "$container" >/dev/null || true; fi
  if [ -n "$volume" ]; then docker volume rm "$volume" >/dev/null || true; fi
  rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
deploy/qdrant/loopback-cert.sh "$work/tls"
if deploy/qdrant/loopback-cert.sh "$work/tls" 2>/dev/null; then
  echo 'Certificate helper overwrote an existing directory' >&2
  exit 1
fi
mkdir "$work/config"
# The container listens on its own interface. Only the host loopback is published.
sed -e 's@/root/nbco/qdrant/@/qdrant/@g' -e 's/host: 127.0.0.1/host: 0.0.0.0/' \
  deploy/qdrant/qdrant.yaml.example >"$work/config/config.yaml"
cp deploy/qdrant/production.yaml.example "$work/config/production.yaml"
volume=$(docker volume create)
export NBCO_TEST_QDRANT_KEY=disposable-test-fixture
export NBCO_TEST_QDRANT_CA_FILE="$work/tls/server.pem"
container=$(docker run -d -p 127.0.0.1::6333 -p 127.0.0.1::6334 \
  -v "$volume:/qdrant/storage" -v "$work/config:/qdrant/config:ro" -v "$work/tls:/qdrant/tls:ro" \
  -e RUN_MODE=production -e QDRANT__SERVICE__API_KEY="$NBCO_TEST_QDRANT_KEY" \
  "qdrant/qdrant:${QDRANT_TEST_VERSION:-v1.18.3}")
qcurl() {
  curl --cacert "$NBCO_TEST_QDRANT_CA_FILE" -fsS --max-time 10 \
    -H "api-key: $NBCO_TEST_QDRANT_KEY" -H "Content-Type: application/json" "$@"
}
ready() {
  base="https://$(docker port "$container" 6333/tcp)"
  for attempt in $(seq 1 30); do
    if qcurl "$base/readyz" >/dev/null 2>&1; then return; fi
    sleep 1
  done
  docker logs --tail 20 "$container"
  exit 1
}
ready
qcurl -X PUT -d '{"vectors":{"size":2,"distance":"Cosine"}}' "$base/collections/restart_test" >/dev/null
qcurl -X PUT -d '{"points":[{"id":7,"vector":[1,0]}]}' "$base/collections/restart_test/points?wait=true" >/dev/null
docker restart "$container" >/dev/null
ready
qcurl "$base/collections/restart_test/points/7" | python3 -c 'import json,sys; assert json.load(sys.stdin)["result"]["id"]==7'
NBCO_TEST_QDRANT_URL="https://$(docker port "$container" 6334/tcp)"
export NBCO_TEST_QDRANT_URL
go test -count=1 -run '^TestQdrantIntegration$' ./vectorstore
docker logs "$container" >"$work/log" 2>&1
if grep -E ' WARN | ERROR ' "$work/log"; then exit 1; fi
echo 'Verified Qdrant TLS, restart persistence and clean service logs.'
