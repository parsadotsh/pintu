#!/usr/bin/env bash
# Waits for CircleCI to build the Mac app for a tag (.circleci/config.yml), and
# downloads it. Only a build that CircleCI started itself, for that tag, on that
# commit of this repository, counts.
#
#   CIRCLECI_TOKEN=… ./scripts/fetch-mac-build.sh <tag> <commit> <folder>
#
# The token only needs to read. CircleCI's page of the project:
# https://app.circleci.com/pipelines/circleci/7RhVCCPGfKgeHgm1RXPvVT
set -euo pipefail
tag="${1:?tag}" commit="${2:?commit}" out="${3:?folder}"
: "${CIRCLECI_TOKEN:?a CircleCI token that can read the project (they last a year at most)}"
project="circleci/7RhVCCPGfKgeHgm1RXPvVT/7JtbEiLb6a9RcQBwUfETpR"
minutes=45

tmp="$(mktemp -d)"
# macOS's bash 3.2 would otherwise report success after an unset variable.
finished=""
trap 'rm -rf "$tmp"; [[ -n "$finished" ]] || exit 1' EXIT
(umask 077 && printf 'Circle-Token: %s\n' "$CIRCLECI_TOKEN" >"$tmp/auth")
unset CIRCLECI_TOKEN
get() { curl -fsSL --retry 5 --retry-all-errors --max-time 60 -H "@$tmp/auth" "$@"; }
api() { get "https://circleci.com/api/v2/$1"; }

last="" workflow=""
deadline=$((SECONDS + minutes * 60))
while :; do
  pipeline="$(api "project/$project/pipeline" | jq -r --arg tag "$tag" --arg commit "$commit" '
    [.items[] | select(.trigger.type == "webhook"
      and .trigger_parameters.git.repo_owner == "parsadotsh" and .trigger_parameters.git.repo_name == "pintu"
      and .trigger_parameters.git.ref == "refs/tags/" + $tag
      and .trigger_parameters.git.checkout_sha == $commit)][0].id // empty')"
  state="not started"
  if [[ -n "$pipeline" ]]; then
    # Running a failed one again adds a workflow: the newest counts.
    read -r workflow state < <(api "pipeline/$pipeline/workflow" | jq -r '
      [.items[] | select(.name == "mac")] | sort_by(.created_at) | last | "\(.id // "-") \(.status // "starting")"')
  fi
  [[ "$state" == "$last" ]] || echo "CircleCI: $state"
  last="$state"
  case "$state" in
    success) break ;;
    failed | error | canceled | unauthorized | not_run)
      echo "::error::CircleCI's Mac build: $state. If it wasn't the code, rerun it there, then this job."
      exit 1 ;;
  esac
  ((SECONDS < deadline)) || { echo "::error::No Mac build from CircleCI after $minutes minutes ($state)."; exit 1; }
  sleep 10
done

job="$(api "workflow/$workflow/job" | jq -r '.items[] | select(.name == "mac" and .status == "success") | .job_number')"
mkdir -p "$out"
api "project/$project/$job/artifacts" >"$tmp/artifacts"
for f in Pintu-unsigned.zip buildinfo.txt; do
  url="$(jq -r --arg f "$f" '.items[] | select(.path == $f) | .url' "$tmp/artifacts")"
  [[ "$url" == https://* ]] || { echo "::error::CircleCI has no $f."; exit 1; }
  get -o "$out/$f" "$url"
done
sum="$(openssl dgst -sha256 -r "$out/Pintu-unsigned.zip" | cut -d' ' -f1)"
grep -qx "version:   $tag" "$out/buildinfo.txt" && grep -qx "sha256:    $sum" "$out/buildinfo.txt" ||
  { echo "::error::The build isn't what its buildinfo.txt says."; exit 1; }
cat "$out/buildinfo.txt"
finished=1
