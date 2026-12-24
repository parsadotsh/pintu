#!/usr/bin/env bash
# Signs a built Pintu with its certificate, and checks that nothing but the
# signature changed. The release workflow runs it, once its run is approved.
# Any system will do; on a Mac, macOS checks the result too.
#
#   SIGNING_KEY="$(cat key.pem)" ./scripts/signing/sign.sh <unsigned.zip> <signed.zip>
#
# SIGNING_CERT is another certificate than Pintu's, for trying it out.
set -euo pipefail
abs() { echo "$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"; }
in="$(abs "$1")" out="$(abs "$2")"
cd "$(dirname "$0")/../.."
cert="${SIGNING_CERT:-internal/update/signing.pem}"
: "${SIGNING_KEY:?the signing key, as PEM}"
key="$SIGNING_KEY"
unset SIGNING_KEY # nothing started from here needs it in its environment
export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct)}"

umask 077
tmp="$(mktemp -d)"
# macOS's bash 3.2 would otherwise report success after an unset variable.
finished=""
trap 'rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
rcodesign="$(./scripts/signing/rcodesign.sh)"
env -u GOOS -u GOARCH CGO_ENABLED=0 go build -o "$tmp/bundle" ./scripts/bundle
"$tmp/bundle" requirement "$cert" "$tmp/requirement"

umask 022
mkdir "$tmp/app"
unzip -q "$in" -d "$tmp/app"
app="$tmp/app/Pintu.app"

(umask 077 && printf '%s\n' "$key" >"$tmp/key.pem")
unset key
[[ "$(openssl pkey -in "$tmp/key.pem" -pubout 2>/dev/null)" == "$(openssl x509 -in "$cert" -noout -pubkey)" ]] ||
  { echo "The key isn't the certificate's." >&2; exit 1; }
"$rcodesign" sign --pem-file "$tmp/key.pem" --pem-file "$cert" --timestamp-url none \
  --code-requirements-file "$tmp/requirement" "$app" >"$tmp/log" 2>&1 || { rm "$tmp/key.pem"; cat "$tmp/log" >&2; exit 1; }
rm "$tmp/key.pem"

"$tmp/bundle" zip "$app" "$tmp/signed.zip"
"$tmp/bundle" same "$in" "$tmp/signed.zip"
if [[ "$(uname -s)" == Darwin ]]; then
  # What macOS will remember it by, and installed copies ask of an update.
  id="$(openssl x509 -in "$cert" -noout -fingerprint -sha1 | sed 's/.*=//; s/://g')"
  codesign --verify --deep --strict --all-architectures \
    "-R=identifier \"computer.pintu.app\" and certificate leaf = H\"$id\"" "$app"
  codesign --display --requirements - "$app" 2>/dev/null | grep -qi "^designated => identifier \"computer.pintu.app\" and certificate leaf = H\"$id\"$" ||
    { echo "macOS would remember it by something else." >&2; exit 1; }
  ./scripts/signing/unsign.sh "$tmp/signed.zip" "$tmp/back.zip"
  cmp "$in" "$tmp/back.zip"
fi
mv "$tmp/signed.zip" "$out"
echo "Signed, and otherwise the same: $out"
finished=1
