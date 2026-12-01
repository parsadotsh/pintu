#!/usr/bin/env bash
# One-time, per Mac: a local code-signing identity for development builds.
#
#   ./scripts/dev-signing.sh
#
# macOS remembers privacy permissions (folders, Screen Recording, …) by the
# app's code signature. Ad-hoc builds get a new one every time, so each
# rebuild made macOS forget them. Signed with this identity, every build has
# the same signature ("identifier computer.pintu.app and certificate leaf =
# H"…"") and keeps them. scripts/build.sh uses it when it exists.
#
# The identity is self-signed and lives in its own keychain
# (~/Library/Keychains/pintu-dev.keychain-db), whose password is in
# ~/Library/Application Support/Pintu Dev/keychain-password (0600). Nothing
# else on the system changes, and it is only for builds on this Mac (not
# for distribution: that's Developer ID).
set -euo pipefail

NAME="Pintu Dev (local)"
KC="$HOME/Library/Keychains/pintu-dev.keychain-db"
DIR="$HOME/Library/Application Support/Pintu Dev"

if [[ -f "$KC" ]]; then
  echo "Already set up: $KC"
  security find-identity -p codesigning "$KC" | grep -q "$NAME" && exit 0
  echo "…but it has no \"$NAME\" identity; remove it and run this again." >&2
  exit 1
fi

mkdir -p "$DIR"
chmod 700 "$DIR"
PASS="$(/usr/bin/openssl rand -hex 16)"
(umask 077 && printf '%s' "$PASS" >"$DIR/keychain-password")

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
cat >"$TMP/cert.cnf" <<CNF
[req]
distinguished_name = dn
x509_extensions = ext
prompt = no
[dn]
CN = $NAME
[ext]
basicConstraints = critical,CA:false
keyUsage = critical,digitalSignature
extendedKeyUsage = critical,codeSigning
subjectKeyIdentifier = hash
CNF
/usr/bin/openssl req -x509 -newkey rsa:2048 -nodes -keyout "$TMP/key.pem" -out "$TMP/cert.pem" -days 3650 -config "$TMP/cert.cnf" 2>/dev/null
/usr/bin/openssl pkcs12 -export -inkey "$TMP/key.pem" -in "$TMP/cert.pem" -out "$TMP/id.p12" -passout "pass:$PASS" -name "$NAME"

security create-keychain -p "$PASS" "$KC"
security set-keychain-settings "$KC" # no auto-lock
security unlock-keychain -p "$PASS" "$KC"
security import "$TMP/id.p12" -k "$KC" -P "$PASS" -T /usr/bin/codesign >/dev/null
security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$PASS" "$KC" >/dev/null

echo "Created \"$NAME\" in $KC."
echo "Rebuild (./scripts/build.sh) and allow Pintu's permissions once more: from now on they stay."
