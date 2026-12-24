#!/usr/bin/env bash
# Signs a build with a throwaway key, to see that signing works on this Mac.
#
#   ./scripts/signing/rehearse.sh dist/Pintu-unsigned.zip
set -euo pipefail
in="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
cd "$(dirname "$0")/../.."
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
./scripts/signing/new-key.sh "$tmp" "$tmp/cert.pem" >/dev/null
SIGNING_KEY="$(cat "$tmp/pintu-signing-key.pem")" SIGNING_CERT="$tmp/cert.pem" ./scripts/signing/sign.sh "$in" "$tmp/signed.zip"
