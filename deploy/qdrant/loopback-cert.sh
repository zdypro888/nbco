#!/bin/sh
# Issue a server certificate for this machine only. Never replace a live pair.
set -eu
umask 077
if [ "$#" -ne 1 ] || [ -z "$1" ]; then
  echo "Usage: $0 NEW_TLS_DIRECTORY" >&2
  exit 2
fi
mkdir -m 0700 -- "$1"
cd -- "$1"
trap 'rm -f server.key server.pem' EXIT
trap 'exit 1' INT TERM
openssl req -x509 -newkey rsa:3072 -nodes -sha256 -days 730 \
  -subj '/CN=localhost' \
  -addext 'subjectAltName=IP:127.0.0.1,DNS:localhost' \
  -addext 'basicConstraints=critical,CA:FALSE' \
  -addext 'extendedKeyUsage=serverAuth' \
  -keyout server.key -out server.pem
openssl verify -trusted server.pem -purpose sslserver -verify_ip 127.0.0.1 server.pem
trap - EXIT
openssl x509 -in server.pem -noout -enddate
