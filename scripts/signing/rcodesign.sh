#!/usr/bin/env bash
# Prints the path of rcodesign (https://github.com/indygreg/apple-platform-rs),
# which signs Mac apps on any system, after downloading it if needed. Its
# version and hashes are pinned here.
set -euo pipefail
version=0.29.0
case "$(uname -sm)" in
  "Linux x86_64") build=x86_64-unknown-linux-musl sum=dbe85cedd8ee4217b64e9a0e4c2aef92ab8bcaaa41f20bde99781ff02e600002 ;;
  "Linux aarch64") build=aarch64-unknown-linux-musl sum=4af92c87ddf52f5f2d1258a3b4e56c7dcb8f1b2468df744976c5f139e031961f ;;
  Darwin*) build=macos-universal sum=d98372d5524226ccf9dc0eda03d4e4f5826182dabb2fc3f2bd303ed9113a748d ;;
  *) echo "No rcodesign for this system." >&2; exit 1 ;;
esac
dir="${XDG_CACHE_HOME:-$HOME/.cache}/pintu-build/rcodesign-$version-$build"
if [[ ! -x "$dir/rcodesign" ]]; then
  mkdir -p "$dir"
  tmp="$(mktemp -d)"
  finished=""
  trap 'rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
  name="apple-codesign-$version-$build"
  curl -fsSL --retry 5 -o "$tmp/a.tar.gz" "https://github.com/indygreg/apple-platform-rs/releases/download/apple-codesign%2F$version/$name.tar.gz"
  got="$(openssl dgst -sha256 -r "$tmp/a.tar.gz" | cut -d' ' -f1)"
  [[ "$got" == "$sum" ]] || { echo "rcodesign's download isn't the expected file." >&2; exit 1; }
  tar -xzf "$tmp/a.tar.gz" -C "$tmp"
  mv "$tmp/$name/rcodesign" "$dir/rcodesign"
  finished=1
fi
echo "$dir/rcodesign"
