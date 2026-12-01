#!/usr/bin/env bash
# Rehearse the first run's permission prompts: forget Pintu's macOS privacy
# permissions (Files & Folders, Full Disk Access, Screen Recording,
# Accessibility and the rest) and Pintu's own record of which folders it
# asked for. Quit Pintu first (for that data folder).
#
#   ./scripts/reset-permissions.sh [--data-dir DIR]
#
# Runs the built app's `reset-permissions` command (dist/mac-<arch>/Pintu.app),
# or `go run` if there is no build.
set -euo pipefail
cd "$(dirname "$0")/.."
arch="$(uname -m)"; [[ "$arch" == x86_64 ]] && arch=amd64
bin="dist/mac-${arch}/Pintu.app/Contents/MacOS/Pintu"
if [[ -x "$bin" ]]; then
  "$bin" reset-permissions "$@"
else
  go run ./cmd/session-gate reset-permissions "$@"
fi
