#!/usr/bin/env bash
# Signs a build with a throwaway key, to see that signing works.
#
#   ./scripts/signing/rehearse.sh dist/Pintu-unsigned.zip [<signed.zip>]
set -euo pipefail
abs() { echo "$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"; }
in="$(abs "$1")"
tmp="$(mktemp -d)"
# macOS's bash 3.2 would otherwise report success after an unset variable.
finished=""
trap 'rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
out="$tmp/signed.zip"
[[ -z "${2:-}" ]] || out="$(abs "$2")"
cd "$(dirname "$0")/../.."
./scripts/signing/new-key.sh "$tmp" "$tmp/cert.pem" >/dev/null
SIGNING_KEY="$(cat "$tmp/pintu-signing-key.pem")" SIGNING_CERT="$tmp/cert.pem" ./scripts/signing/sign.sh "$in" "$out"
finished=1
