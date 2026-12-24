#!/usr/bin/env bash
# Makes the key and certificate that Mac releases are signed with. Done once,
# in December 2026; here to show how, and in case the key is ever lost.
#
#   ./scripts/signing/new-key.sh <folder outside the repository> [<certificate>]
#
# The certificate (internal/update/signing.pem) is public. The key goes in
# the "release" environment on GitHub (secret SIGNING_KEY) and in an
# encrypted backup (encrypt-key.sh), nowhere else.
#
# A new certificate makes Pintu a new app to macOS (every permission has to be
# allowed again), and installed copies refuse updates signed with it.
set -euo pipefail
cd "$(dirname "$0")/../.."
umask 077
dir="${1:?usage: new-key.sh <folder>}" cert="${2:-internal/update/signing.pem}"
[[ ! -e "$dir/pintu-signing-key.pem" && ! -e "$cert" ]] || { echo "There is a key already." >&2; exit 1; }
mkdir -p "$dir"
chmod 700 "$dir"
cnf="$(mktemp)"
# macOS's bash 3.2 would otherwise report success after an unset variable.
finished=""
trap 'rm -f "$cnf"; [[ -n "$finished" ]] || exit 1' EXIT
cat >"$cnf" <<CNF
[req]
distinguished_name = dn
x509_extensions = ext
prompt = no
[dn]
CN = Pintu
[ext]
basicConstraints = critical,CA:false
keyUsage = critical,digitalSignature
extendedKeyUsage = critical,codeSigning
subjectKeyIdentifier = hash
CNF
openssl req -x509 -sha256 -newkey rsa:4096 -nodes -days 10957 -config "$cnf" \
  -keyout "$dir/pintu-signing-key.pem" -out "$cert" 2>/dev/null
chmod 644 "$cert"
echo "Key:         $dir/pintu-signing-key.pem"
echo "Certificate: $cert"
finished=1
