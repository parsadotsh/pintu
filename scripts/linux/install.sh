#!/bin/sh
# Installs Pintu for Linux in ~/.local, for you only (no root):
#
#   curl -fsSL https://pintu.computer/install.sh | sh
#
# It gets the latest release from GitHub, compares its checksum, and runs
# "pintu install". Source: https://github.com/parsadotsh/pintu
set -eu

main() {
  releases=https://github.com/parsadotsh/pintu/releases/latest/download
  [ "$(uname -s)" = Linux ] || die "This is for Linux. For Mac and Windows, see https://pintu.computer"
  [ "$(id -u)" != 0 ] || die "Run this as yourself, not as root: Pintu runs with your permissions."
  case "$(uname -m)" in
    x86_64 | amd64) file=pintu-linux-amd64 ;;
    aarch64 | arm64) file=pintu-linux-arm64 ;;
    *) die "There is no Pintu for $(uname -m)." ;;
  esac
  for tool in curl sha256sum; do
    command -v "$tool" >/dev/null || die "This needs $tool."
  done

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  echo "Downloading Pintu…"
  curl -fsSL --proto '=https' -o "$tmp/$file" "$releases/$file"
  curl -fsSL --proto '=https' -o "$tmp/SHA256SUMS" "$releases/SHA256SUMS"
  (cd "$tmp" && grep " $file\$" SHA256SUMS | sha256sum -c --quiet -) || die "The download is damaged. Try again."
  chmod +x "$tmp/$file"
  "$tmp/$file" install
}

die() {
  echo "$1" >&2
  exit 1
}

main
