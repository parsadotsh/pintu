#!/usr/bin/env bash
# Starts a built Linux program and sees that it stays up, before anyone gets it:
#
#   ./scripts/check-linux.sh dist/pintu-linux-amd64 v0.3.0
#
# Without a window (there is no desktop on a CI machine), Tailscale or a
# password store, on a temporary data folder. It also installs and uninstalls
# it in a temporary home.
set -euo pipefail
bin="$(realpath "$1")" version="$2"

tmp="$(mktemp -d)"
pid=""
# macOS's bash 3.2 would otherwise report success after an unset variable.
finished=""
trap '[[ -z "$pid" ]] || kill "$pid" 2>/dev/null || true; rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
chmod +x "$bin"
got="$("$bin" --version)"
[[ "$got" == *"$version"* ]] || { echo "It says it is \"$got\", not $version." >&2; exit 1; }

mkdir "$tmp/data" "$tmp/home"
echo '{"mode":"local","local_addr":"127.0.0.1:18787"}' >"$tmp/data/config.json"
"$bin" --data-dir "$tmp/data" --secrets file --headless >"$tmp/out" 2>&1 &
pid=$!
for _ in $(seq 60); do
  [[ -f "$tmp/data/pintu.db" ]] && break
  sleep 0.5
done
sleep 5
if [[ ! -f "$tmp/data/pintu.db" ]] || ! kill -0 "$pid" 2>/dev/null; then
  echo "Pintu didn't stay up:" >&2
  cat "$tmp/out" "$tmp/data/pintu.log" >&2 || true
  exit 1
fi
kill "$pid"
wait "$pid" || true
pid=""
echo "  starts and quits"

at_home() { env -u XDG_DATA_HOME -u XDG_CONFIG_HOME HOME="$tmp/home" setsid "$@" </dev/null; }
at_home "$bin" install >"$tmp/out"
cmp "$bin" "$tmp/home/.local/bin/pintu"
[[ -f "$tmp/home/.local/share/applications/computer.pintu.app.desktop" ]]
at_home "$tmp/home/.local/bin/pintu" uninstall >"$tmp/out"
left="$(find "$tmp/home" -type f)"
[[ -z "$left" ]] || { echo "Uninstalling left: $left" >&2; exit 1; }
echo "  installs and uninstalls"
finished=1
