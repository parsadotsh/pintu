#!/usr/bin/env bash
# Reproducible build of Session Gate. See docs/reproducible-builds.md.
#
#   ./scripts/build.sh                        # this machine's OS/arch
#   GOOS=linux GOARCH=arm64 ./scripts/build.sh
#   VERSION=v0.1.0 ./scripts/build.sh
set -euo pipefail
cd "$(dirname "$0")/.."

GO_VERSION="$(awk '/^go /{print $2}' go.mod)"
export GOTOOLCHAIN="go${GO_VERSION}"          # exact toolchain, downloaded and checksummed by Go if needed
export GOOS="${GOOS:-$(go env GOOS)}"
export GOARCH="${GOARCH:-$(go env GOARCH)}"
export GOFLAGS="-mod=readonly -trimpath -buildvcs=false"
export GOPROXY="${GOPROXY:-https://proxy.golang.org}"
export GOSUMDB="${GOSUMDB:-sum.golang.org}"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"

if [[ "$GOOS" == darwin ]]; then
  # The menu bar and Touch ID need cgo on macOS. Pin the deployment target;
  # the result also depends on the Xcode/SDK version (recorded below).
  export CGO_ENABLED=1
  export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-13.0}"
  case "$GOARCH" in
    arm64) export CC="clang -arch arm64" ;;
    amd64) export CC="clang -arch x86_64" ;;
  esac
  # Silence a harmless duplicate -lobjc warning from Apple's linker.
  export CGO_LDFLAGS="${CGO_LDFLAGS:-} -Wl,-no_warn_duplicate_libraries"
else
  export CGO_ENABLED=0
fi

ext=""
ldflags_extra=""
if [[ "$GOOS" == windows ]]; then
  ext=".exe"
  # GUI subsystem: no console window when started normally. The binary
  # re-attaches to the terminal it was started from, if any (see
  # cmd/session-gate/console_windows.go).
  ldflags_extra="-H=windowsgui"
fi
out="dist/session-gate-${GOOS}-${GOARCH}${ext}"
mkdir -p dist

go build -ldflags "-s -w -buildid= -X main.version=${VERSION} ${ldflags_extra}" -o "$out" ./cmd/session-gate

{
  echo "version:   ${VERSION}"
  echo "go:        $(go version)"
  echo "target:    ${GOOS}/${GOARCH} cgo=${CGO_ENABLED}"
  if [[ "$GOOS" == darwin ]]; then
    echo "clang:     $(clang --version | head -1)"
    echo "sdk:       $(xcrun --show-sdk-version 2>/dev/null || echo unknown)"
  fi
  [[ -n "${ImageOS:-}" ]] && echo "runner:    ${ImageOS} ${ImageVersion:-}"   # set on GitHub-hosted runners
  echo "sha256:    $(shasum -a 256 "$out" | cut -d' ' -f1)"
} | tee "${out}.buildinfo.txt"
