#!/usr/bin/env bash
# Starts a built Mac app and sees that it stays up, before anyone gets it:
#
#   ./scripts/check-app.sh dist/Pintu-unsigned.zip v0.2.0
#
# It runs on a temporary data folder, without Tailscale or the keychain. On a
# CI machine it also opens the real window and menu-bar icon.
set -euo pipefail
zip="$1" version="$2"

tmp="$(mktemp -d)"
pid=""
# macOS's bash 3.2 would otherwise report success after an unset variable.
finished=""
trap '[[ -z "$pid" ]] || kill "$pid" 2>/dev/null || true; rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
ditto -x -k "$zip" "$tmp"
codesign --verify --deep --strict "$tmp/Pintu.app"
bin="$tmp/Pintu.app/Contents/MacOS/Pintu"
got="$("$bin" --version)"
[[ "$got" == *"$version"* ]] || { echo "It says it is \"$got\", not $version." >&2; exit 1; }

# starts <name> <flags>: runs Pintu, waits until its database is there and it
# has been up for a few seconds, then asks it to quit.
starts() {
  local name="$1" data="$tmp/$1"
  shift
  mkdir "$data"
  echo '{"mode":"local","local_addr":"127.0.0.1:18787"}' >"$data/config.json"
  "$bin" --data-dir "$data" --secrets file "$@" >"$tmp/out" 2>&1 &
  pid=$!
  for _ in $(seq 60); do
    [[ -f "$data/pintu.db" ]] && break
    sleep 0.5
  done
  sleep 5
  if [[ ! -f "$data/pintu.db" ]] || ! kill -0 "$pid" 2>/dev/null; then
    echo "Pintu didn't stay up ($name):" >&2
    cat "$tmp/out" "$data/pintu.log" >&2 || true
    exit 1
  fi
  kill "$pid"
  wait "$pid" || true
  pid=""
  echo "  starts and quits: $name"
}

starts headless --headless
if [[ -n "${CI:-}" ]]; then starts window; fi
finished=1
