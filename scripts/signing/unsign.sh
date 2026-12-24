#!/usr/bin/env bash
# Puts a release back to what the source builds to, before it was signed with
# the certificate (dist/Pintu-unsigned.zip from ./scripts/build.sh release).
#
#   ./scripts/signing/unsign.sh <Pintu.zip> <unsigned.zip>
set -euo pipefail
abs() { echo "$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"; }
in="$(abs "$1")" out="$(abs "$2")"
cd "$(dirname "$0")/../.."
export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct)}"
tmp="$(mktemp -d)"
# macOS's bash 3.2 would otherwise report success after an unset variable.
finished=""
trap 'rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
ditto -x -k "$in" "$tmp"
./scripts/signing/adhoc.sh "$tmp/Pintu.app"
env -u GOOS -u GOARCH CGO_ENABLED=0 go run ./scripts/bundle zip "$tmp/Pintu.app" "$out"
finished=1
