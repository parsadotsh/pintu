#!/usr/bin/env bash
# Signs a built Pintu with its certificate, and checks that nothing but the
# signature changed. The release workflow runs it, once its run is approved.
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
kc="$tmp/signing.keychain-db"
trap 'security delete-keychain "$kc" 2>/dev/null || true; rm -rf "$tmp"' EXIT

# codesign takes keys only from a keychain: a new one, only for this.
pass="$(/usr/bin/openssl rand -hex 24)"
/usr/bin/openssl pkcs12 -export -inkey <(printf '%s\n' "$key") -in "$cert" -name Pintu -passout "pass:$pass" -out "$tmp/id.p12"
unset key
security create-keychain -p "$pass" "$kc"
security set-keychain-settings "$kc" # no auto-lock
security unlock-keychain -p "$pass" "$kc"
security import "$tmp/id.p12" -k "$kc" -P "$pass" -T /usr/bin/codesign >/dev/null
rm "$tmp/id.p12"
security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$pass" "$kc" >/dev/null
# macOS 15's codesign finds keys only in keychains on the search list, even
# with --keychain. (Deleting a keychain takes it off the list again.)
list=("$kc")
while IFS= read -r line; do list+=("$line"); done < <(security list-keychains -d user | sed 's/^ *"//; s/"$//')
security list-keychains -d user -s "${list[@]}"

id="$(/usr/bin/openssl x509 -in "$cert" -noout -fingerprint -sha1 | sed 's/.*=//; s/://g')"
umask 022
mkdir "$tmp/app"
ditto -x -k "$in" "$tmp/app"
app="$tmp/app/Pintu.app"
codesign --force --timestamp=none --pagesize 16384 --signature-size 18000 --keychain "$kc" --sign "$id" "$app"
security delete-keychain "$kc"
env -u GOOS -u GOARCH CGO_ENABLED=0 go run ./scripts/bundle clean-signature "$app/Contents/MacOS/Pintu"
# What macOS will remember it by, and installed copies ask of an update.
codesign --verify --deep --strict --all-architectures \
  "-R=identifier \"computer.pintu.app\" and certificate leaf = H\"$id\"" "$app"
env -u GOOS -u GOARCH CGO_ENABLED=0 go run ./scripts/bundle zip "$app" "$out"

./scripts/signing/unsign.sh "$out" "$tmp/back.zip"
cmp "$in" "$tmp/back.zip" || { echo "Signing changed more than the signature." >&2; rm -f "$out"; exit 1; }
echo "Signed, and otherwise the same: $out"
