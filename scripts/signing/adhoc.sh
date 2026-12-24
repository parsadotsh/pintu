#!/usr/bin/env bash
# Signs an app ad hoc, with no identity, so it comes out the same bytes for
# everyone. By default the page size depends on the Mac's processor, and the
# space reserved for the signature (and what's left in it) on its macOS
# version. sign.sh uses the same page size and space, so signing with the
# certificate and then ad hoc again gives the same bytes back.
#
#   ./scripts/signing/adhoc.sh <Pintu.app>
set -euo pipefail
app="$(cd "$1" && pwd)"
cd "$(dirname "$0")/../.."
codesign --force --timestamp=none --pagesize 16384 --signature-size 18000 --sign - "$app" 2>/dev/null
env -u GOOS -u GOARCH CGO_ENABLED=0 go run ./scripts/bundle clean-signature "$app/Contents/MacOS/Pintu"
codesign --verify --deep --strict "$app"
