#!/usr/bin/env bash
# Waits until CI (.github/workflows/ci.yml) has passed on a commit, so that a
# release doesn't run the same tests again. It doesn't wait for the Mac tests,
# since GitHub is often out of Macs, but it stops if they have failed.
#
#   GH_TOKEN=… ./scripts/ci-passed.sh <commit>
set -euo pipefail
commit="${1:?commit}"
repo="${GITHUB_REPOSITORY:-parsadotsh/pintu}"
deadline=$((SECONDS + 30 * 60))
while :; do
  run="$(gh api "repos/$repo/actions/workflows/ci.yml/runs?head_sha=$commit" --jq '.workflow_runs[0].id // empty')"
  if [[ -n "$run" ]]; then
    jobs="$(gh api "repos/$repo/actions/runs/$run/jobs" --jq '.jobs[] | "\(.conclusion // "waiting")\t\(.name)\t\(.steps | length)"')"
    # A Mac job without steps never got a Mac: it didn't fail.
    bad="$(awk -F'\t' '$1 != "success" && $1 != "waiting" && !($2 ~ /macOS/ && $3 == 0)' <<<"$jobs")"
    if [[ -n "$bad" ]]; then
      echo "::error::CI didn't pass on $commit: $bad"
      exit 1
    fi
    if [[ -n "$jobs" ]] && ! awk -F'\t' '$1 == "waiting" && $2 !~ /macOS/' <<<"$jobs" | grep -q .; then
      echo "$jobs"
      exit
    fi
  elif ((SECONDS > 120)); then
    echo "::error::CI hasn't run on $commit (it skips changes to the docs alone). Start it by hand, then run this again."
    exit 1
  fi
  ((SECONDS < deadline)) || { echo "::error::CI is still running on $commit."; exit 1; }
  sleep 10
done
