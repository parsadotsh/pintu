#!/usr/bin/env bash
# Makes the encrypted backup of the signing key, and checks that it opens.
#
#   ./scripts/signing/encrypt-key.sh <folder with pintu-signing-key.pem>
#
# It asks for a password: twice to encrypt, once more to check. The password
# goes straight to openssl. To get the key back:
#
#   /usr/bin/openssl enc -d -aes-256-cbc -pbkdf2 -iter 1000000 -md sha256 \
#     -in pintu-signing-key.pem.enc -out pintu-signing-key.pem
set -euo pipefail
cd "$(dirname "$0")/../.."
umask 077
dir="${1:?usage: encrypt-key.sh <folder>}"
raw="$dir/pintu-signing-key.pem" out="$dir/pintu-signing-key.pem.enc"
how=(-aes-256-cbc -pbkdf2 -iter 1000000 -md sha256)
[[ ! -e "$out" ]] || { echo "$out exists already." >&2; exit 1; }
trap 'rm -f "$out.part"' EXIT
echo "Choose a password for the backup (nothing shows while you type)."
/usr/bin/openssl enc -e -salt "${how[@]}" -in "$raw" -out "$out.part"
echo
echo "Once more, to check that the backup opens."
want="$(/usr/bin/openssl x509 -in internal/update/signing.pem -noout -pubkey)"
got="$(/usr/bin/openssl enc -d "${how[@]}" -in "$out.part" | /usr/bin/openssl pkey -pubout 2>/dev/null)" || got=""
[[ "$got" == "$want" ]] || { echo "That didn't open it, or it isn't the key of Pintu's certificate. Nothing was saved." >&2; exit 1; }
mv "$out.part" "$out"
echo
echo "The backup opens and is the right key:"
echo "  $out"
