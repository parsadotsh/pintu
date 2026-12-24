#!/usr/bin/env bash
# Reproducible build of Pintu. See docs/reproducible-builds.md.
#
#   ./scripts/build.sh                        # this machine's OS/arch
#   ./scripts/build.sh release                # the Mac download before signing: dist/Pintu-unsigned.zip (universal)
#   ./scripts/build.sh release-linux          # the Linux downloads: dist/pintu-linux-<arch>
#   ./scripts/build.sh release-windows        # the Windows program and its installer (not released yet)
#   GOOS=linux GOARCH=arm64 ./scripts/build.sh
#   VERSION=v0.1.0 ./scripts/build.sh release
set -euo pipefail
cd "$(dirname "$0")/.."

release=""
case "${1:-}" in release | release-linux | release-windows) release="$1" ;; esac

GO_VERSION="$(awk '/^go /{print $2}' go.mod)"
export GOTOOLCHAIN="go${GO_VERSION}"          # exact toolchain, downloaded and checksummed by Go if needed
export GOOS="${GOOS:-$(go env GOOS)}"
export GOARCH="${GOARCH:-$(go env GOARCH)}"
export GOFLAGS="-mod=readonly -trimpath -buildvcs=false"
export GOPROXY="${GOPROXY:-https://proxy.golang.org}"
export GOSUMDB="${GOSUMDB:-sum.golang.org}"
export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-13.0}"
# The one timestamp in the download: the commit's.
export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct)}"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"

if [[ "$release" == release && "$(uname -s)" != Darwin ]]; then
  echo "This is a macOS app, and building it needs a Mac." >&2
  exit 1
fi
mkdir -p dist

# Tailscale reads its version from the binary's VCS build info, which this
# reproducible build leaves out (-buildvcs=false); without a stamp the
# machine shows up in the admin console as "x.y.z-ERR-BuildInfo".
TS_VERSION="$(go list -m -f '{{.Version}}' tailscale.com)"
TS_VERSION="${TS_VERSION#v}"

# compile <os> <arch> <output>
compile() (
  export GOOS="$1" GOARCH="$2"
  tags="" extra=""
  case "$GOOS" in
    darwin)
      # The menu bar and Touch ID need cgo on macOS, so the result also
      # depends on the Xcode/SDK version (recorded below).
      export CGO_ENABLED=1
      case "$GOARCH" in
        arm64) export CC="clang -arch arm64" ;;
        amd64) export CC="clang -arch x86_64" ;;
      esac
      # Silence a harmless duplicate -lobjc warning from Apple's linker.
      export CGO_LDFLAGS="${CGO_LDFLAGS:-} -Wl,-no_warn_duplicate_libraries"
      ;;
    linux)
      # The desktop app loads GTK and WebKitGTK at run time (Wails' purego
      # backend): no C toolchain, and it cross-compiles.
      export CGO_ENABLED=0
      tags="purego"
      ;;
    windows)
      export CGO_ENABLED=0
      # GUI subsystem: no console window when started normally. The binary
      # re-attaches to the terminal it was started from, if any (see
      # cmd/pintu/console_windows.go).
      extra="-H=windowsgui"
      ;;
  esac
  go build -tags "$tags" \
    -ldflags "-s -w -buildid= -X main.version=${VERSION} -X tailscale.com/version.longStamp=${TS_VERSION} -X tailscale.com/version.shortStamp=${TS_VERSION} ${extra}" \
    -o "$3" ./cmd/pintu
  if [[ "$GOOS" == windows ]]; then bundle resources "$3" "$VERSION"; fi
)

# make_app <binary> <Pintu.app>: the bundle people see (Touch ID prompts say
# "Pintu is trying to …"), living in the menu bar (LSUIElement).
# Named Pintu.app: macOS shows the bundle's file name in some of its
# dialogs ("Pintu may not be able to record … until it is quit").
make_app() {
  local bin="$1" app="$2" short="${VERSION#v}"
  [[ "$short" =~ ^[0-9]+(\.[0-9]+)*$ ]] || short="0.0.0"
  rm -rf "$app"
  mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
  cp "$bin" "$app/Contents/MacOS/Pintu"
  bundle icns "$app/Contents/Resources/Pintu.icns"
  bundle notices "$app/Contents/Resources/ThirdPartyNotices.txt"
  cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleIdentifier</key><string>computer.pintu.app</string>
  <key>CFBundleName</key><string>Pintu</string>
  <key>CFBundleDisplayName</key><string>Pintu</string>
  <key>CFBundleExecutable</key><string>Pintu</string>
  <key>CFBundleIconFile</key><string>Pintu</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>${short}</string>
  <key>CFBundleVersion</key><string>${short}</string>
  <key>LSMinimumSystemVersion</key><string>${MACOSX_DEPLOYMENT_TARGET}</string>
  <key>LSUIElement</key><true/>
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
PLIST
}

bundle() { env -u GOOS -u GOARCH CGO_ENABLED=0 go run ./scripts/bundle "$@"; }

# buildinfo <target> <file>: what the result depends on, and its hash.
buildinfo() {
  echo "version:   ${VERSION}"
  echo "go:        $(go version | cut -d' ' -f3)"
  echo "target:    $1"
  if [[ "$1" == darwin* ]]; then
    echo "clang:     $(clang --version | head -1)"
    echo "sdk:       $(xcrun --show-sdk-version 2>/dev/null || echo unknown)"
  fi
  echo "sha256:    $(shasum -a 256 "$2" | cut -d' ' -f1)"
}

if [[ "$release" == release-linux ]]; then
  # Plain Go: any machine builds the same bytes.
  compile linux amd64 dist/pintu-linux-amd64
  compile linux arm64 dist/pintu-linux-arm64
  bundle notices dist/ThirdPartyNotices-linux.txt linux
  exit
fi

if [[ "$release" == release-windows ]]; then
  compile windows amd64 dist/pintu-windows-amd64.exe
  if command -v makensis >/dev/null; then
    tmp="$(mktemp -d)"
    finished=""
    trap 'rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
    bundle ico "$tmp/Pintu.ico"
    bundle notices "$tmp/notices.txt" windows
    short="${VERSION#v}"
    [[ "$short" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || short="0.0.0"
    makensis -V2 -DVERSION="$short" -DEXE="$PWD/dist/pintu-windows-amd64.exe" -DICON="$tmp/Pintu.ico" \
      -DNOTICES="$tmp/notices.txt" -DOUT="$PWD/dist/Pintu-Setup.exe" scripts/windows/installer.nsi
  else
    echo "No makensis: skipping Pintu-Setup.exe." >&2
  fi
  finished=1
  exit
fi

if [[ "$release" == release ]]; then
  tmp="$(mktemp -d)"
  finished=""
  trap 'rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
  compile darwin arm64 "$tmp/arm64" & arm64=$!
  compile darwin amd64 "$tmp/amd64" & amd64=$!
  wait "$arm64"
  wait "$amd64"
  lipo -create -output "$tmp/universal" "$tmp/arm64" "$tmp/amd64"
  app="$tmp/Pintu.app"
  make_app "$tmp/universal" "$app"
  # Not signed with Pintu's certificate yet: this is what anyone can build.
  ./scripts/signing/adhoc.sh "$app"
  bundle zip "$app" dist/Pintu-unsigned.zip
  buildinfo "darwin/universal" dist/Pintu-unsigned.zip | tee dist/buildinfo.txt
  finished=1 # (bash 3.2 reports success after an unset variable)
  exit
fi

ext=""
[[ "$GOOS" == windows ]] && ext=".exe"
out="dist/pintu-${GOOS}-${GOARCH}${ext}"
compile "$GOOS" "$GOARCH" "$out"

if [[ "$GOOS" == darwin ]]; then
  app="dist/mac-${GOARCH}/Pintu.app"
  make_app "$out" "$app"
  # The local development identity (scripts/dev-signing.sh) when there is
  # one: every build then has the same signature, and macOS keeps Pintu's
  # privacy permissions across rebuilds. Ad-hoc otherwise.
  dev_kc="$HOME/Library/Keychains/pintu-dev.keychain-db"
  dev_pw="$HOME/Library/Application Support/Pintu Dev/keychain-password"
  if [[ -f "$dev_kc" && -f "$dev_pw" ]]; then
    security unlock-keychain -p "$(cat "$dev_pw")" "$dev_kc"
    codesign --force --keychain "$dev_kc" --sign "Pintu Dev (local)" "$app" >/dev/null
    echo "signed:    Pintu Dev (local)"
  else
    codesign --force --sign - "$app" >/dev/null
    echo "signed:    ad hoc (./scripts/dev-signing.sh keeps macOS permissions across rebuilds)"
  fi
  echo "app:       $app"
fi
buildinfo "${GOOS}/${GOARCH}" "$out" | tee "${out}.buildinfo.txt"
