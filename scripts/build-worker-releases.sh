#!/bin/sh
set -eu

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="${WORKER_RELEASE_DIR:-${ROOT}/dist/worker}"

mkdir -p "${OUT}"
OUT="$(cd "${OUT}" && pwd)"
cd "${ROOT}"

build_one() {
  goos="$1"
  goarch="$2"
  suffix="$3"
  name="nbco-worker-${goos}-${goarch}${suffix}"
  echo "building ${name}"
  GOOS="${goos}" GOARCH="${goarch}" CGO_ENABLED=0 \
    go build -trimpath -ldflags="-s -w" -o "${OUT}/${name}" ./cmd/nbco-worker
  (
    cd "${OUT}"
    if command -v sha256sum >/dev/null 2>&1; then
      sha256sum "${name}"
    else
      shasum -a 256 "${name}"
    fi
  ) > "${OUT}/${name}.sha256"
}

build_one darwin arm64 ""
build_one darwin amd64 ""
build_one linux amd64 ""
build_one linux arm64 ""
build_one windows amd64 ".exe"
build_one windows arm64 ".exe"

echo "worker releases written to ${OUT}"
