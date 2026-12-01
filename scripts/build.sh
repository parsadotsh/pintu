#!/usr/bin/env bash
# Reproducible build of Pintu. See docs/reproducible-builds.md.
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
  # Windows and Linux build without cgo. On Linux the desktop app loads
  # GTK and WebKitGTK at run time (Wails' purego backend), so no C
  # toolchain or sysroot is involved and builds cross-compile.
  export CGO_ENABLED=0
fi
tags=""
[[ "$GOOS" == linux ]] && tags="purego"

ext=""
ldflags_extra=""
if [[ "$GOOS" == windows ]]; then
  ext=".exe"
  # GUI subsystem: no console window when started normally. The binary
  # re-attaches to the terminal it was started from, if any (see
  # cmd/session-gate/console_windows.go).
  ldflags_extra="-H=windowsgui"
fi
out="dist/pintu-${GOOS}-${GOARCH}${ext}"
mkdir -p dist

# Tailscale reads its version from the binary's VCS build info, which this
# reproducible build leaves out (-buildvcs=false); without a stamp the
# machine shows up in the admin console as "x.y.z-ERR-BuildInfo".
TS_VERSION="$(go list -m -f '{{.Version}}' tailscale.com)"
TS_VERSION="${TS_VERSION#v}"
ldflags_extra="${ldflags_extra} -X tailscale.com/version.longStamp=${TS_VERSION} -X tailscale.com/version.shortStamp=${TS_VERSION}"

go build -tags "$tags" -ldflags "-s -w -buildid= -X main.version=${VERSION} ${ldflags_extra}" -o "$out" ./cmd/session-gate

if [[ "$GOOS" == darwin ]]; then
  # The macOS app bundle: the name and icon people see (Touch ID prompts say
  # "Pintu is trying to …"), no Dock icon (LSUIElement), ad-hoc signed.
  # Named Pintu.app: macOS shows the bundle's file name in some of its
  # dialogs ("Pintu may not be able to record … until it is quit").
  app="dist/mac-${GOARCH}/Pintu.app"
  rm -rf "$app" "dist/Pintu-${GOARCH}.app"
  mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
  cp "$out" "$app/Contents/MacOS/Pintu"
  icons="$(mktemp -d)"
  GOOS= GOARCH= CGO_ENABLED=0 go run ./scripts/appicon "$icons"
  iconutil -c icns "$icons/Pintu.iconset" -o "$app/Contents/Resources/Pintu.icns"
  rm -rf "$icons"
  short="${VERSION#v}"; [[ "$short" =~ ^[0-9]+(\.[0-9]+)*$ ]] || short="0.0.0"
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
  <key>CFBundleVersion</key><string>${VERSION}</string>
  <key>LSMinimumSystemVersion</key><string>${MACOSX_DEPLOYMENT_TARGET}</string>
  <key>LSUIElement</key><true/>
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
PLIST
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
