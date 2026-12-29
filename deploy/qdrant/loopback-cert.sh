#!/bin/sh
# Issue a certificate for one local endpoint. Never replace a live pair.
set -eu
umask 077
if [ "$#" -eq 2 ] && [ "$2" = --compose ]; then
  name=qdrant
  san=DNS:qdrant
elif [ "$#" -eq 1 ]; then
  name=localhost
  san=IP:127.0.0.1,DNS:localhost
else
  echo "Usage: $0 NEW_TLS_DIRECTORY [--compose]" >&2
  exit 2
fi
test -n "$1" || exit 2
if ! openssl verify -help 2>&1 | grep -q -- '-verify_hostname'; then
  echo "Use OpenSSL 1.1.1 or later with hostname verification on PATH." >&2
  exit 1
fi
mkdir -m 0700 -- "$1"
cd -- "$1"
trap 'rm -f server.key server.pem' EXIT
trap 'exit 1' INT TERM
openssl req -x509 -newkey rsa:3072 -nodes -sha256 -days 730 \
  -subj "/CN=$name" \
  -addext "subjectAltName=$san" \
  -addext 'basicConstraints=critical,CA:FALSE' \
  -addext 'extendedKeyUsage=serverAuth' \
  -keyout server.key -out server.pem
openssl verify -trusted server.pem -purpose sslserver -verify_hostname "$name" server.pem
if [ "$name" = localhost ]; then
  openssl verify -trusted server.pem -purpose sslserver -verify_ip 127.0.0.1 server.pem
fi
trap - EXIT
openssl x509 -in server.pem -noout -enddate
