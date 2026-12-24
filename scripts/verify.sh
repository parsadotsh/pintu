#!/usr/bin/env bash
# Checks a release: its attestation, its signature, and that this Mac builds
# the same bytes (all but the signature, which needs the key).
#
#   ./scripts/verify.sh v0.1.0
#
# Needs a Mac, Go, the GitHub CLI, and the release's Xcode or Command Line
# Tools version (see docs/reproducible-builds.md).
set -euo pipefail
cd "$(dirname "$0")/.."
tag="${1:?usage: verify.sh <tag>}"
repo="parsadotsh/pintu"

tmp="$(mktemp -d)"
trap 'git worktree remove --force "$tmp/src" 2>/dev/null || true; rm -rf "$tmp"' EXIT

echo "Downloading $tag…"
gh release download "$tag" --repo "$repo" --dir "$tmp/release"

echo "Checking its attestation…"
gh attestation verify "$tmp/release/Pintu.zip" --repo "$repo" --source-ref "refs/tags/$tag" >/dev/null
echo "  Pintu.zip was built by $repo's workflow, from $tag."

echo "Building $tag here…"
git fetch --quiet --force origin tag "$tag"
git worktree add --quiet --detach "$tmp/src" "$tag"
VERSION="$tag" "$tmp/src/scripts/build.sh" release >"$tmp/build.log" 2>&1 || { tail -30 "$tmp/build.log" >&2; exit 1; }

release="$tmp/release/Pintu.zip" built="$tmp/src/dist/Pintu.zip" # 0.1.0 wasn't signed
if [[ -f "$tmp/src/internal/update/signing.pem" ]]; then
  ditto -x -k "$release" "$tmp/app"
  id="$(/usr/bin/openssl x509 -in "$tmp/src/internal/update/signing.pem" -noout -fingerprint -sha1 | sed 's/.*=//; s/://g')"
  codesign --verify --deep --strict --all-architectures \
    "-R=identifier \"computer.pintu.app\" and certificate leaf = H\"$id\"" "$tmp/app/Pintu.app"
  echo "  It is signed with Pintu's certificate."
  "$tmp/src/scripts/signing/unsign.sh" "$release" "$tmp/unsigned.zip"
  release="$tmp/unsigned.zip" built="$tmp/src/dist/Pintu-unsigned.zip"
fi

if cmp -s "$release" "$built"; then
  echo "  Identical: $(shasum -a 256 "$built" | cut -d' ' -f1)"
else
  echo "  Different. A different clang or SDK is the usual reason:"
  diff "$tmp/release/buildinfo.txt" "$tmp/src/dist/buildinfo.txt" || true
  exit 1
fi
