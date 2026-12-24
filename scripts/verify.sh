#!/usr/bin/env bash
# Checks a release: its attestation, its signature, and that this machine
# builds the same bytes (all but the signature, which needs the key). The Linux
# programs on any machine, the Mac app on a Mac.
#
#   ./scripts/verify.sh v0.1.0
#
# Needs Go and the GitHub CLI; for the Mac app, also the release's Xcode or Command Line
# Tools version (see docs/reproducible-builds.md).
set -euo pipefail
cd "$(dirname "$0")/.."
tag="${1:?usage: verify.sh <tag>}"
repo="parsadotsh/pintu"

tmp="$(mktemp -d)"
# macOS's bash 3.2 would otherwise report success after an unset variable.
finished=""
trap 'git worktree remove --force "$tmp/src" 2>/dev/null || true; rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT

echo "Downloading ${tag}…"
gh release download "$tag" --repo "$repo" --dir "$tmp/release"

linux=()
for f in pintu-linux-amd64 pintu-linux-arm64; do # since 0.3.0
  [[ ! -f "$tmp/release/$f" ]] || linux+=("$f")
done

echo "Checking its attestation…"
for f in Pintu.zip ${linux[@]+"${linux[@]}"}; do
  gh attestation verify "$tmp/release/$f" --repo "$repo" --source-ref "refs/tags/$tag" >/dev/null
  echo "  $f was released by $repo's workflow, from $tag."
done

echo "Building $tag here…"
git fetch --quiet --force origin tag "$tag"
git worktree add --quiet --detach "$tmp/src" "$tag"
if [[ ${#linux[@]} != 0 ]]; then
  VERSION="$tag" "$tmp/src/scripts/build.sh" release-linux >"$tmp/build.log" 2>&1 || { tail -30 "$tmp/build.log" >&2; exit 1; }
  for f in "${linux[@]}"; do
    cmp "$tmp/release/$f" "$tmp/src/dist/$f"
    echo "  $f is identical."
  done
fi
if [[ "$(uname -s)" != Darwin ]]; then
  echo "The Mac app needs a Mac to check."
  finished=1
  exit
fi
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
finished=1
