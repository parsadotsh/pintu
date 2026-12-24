#!/usr/bin/env bash
# For the owner, before approving a release run: builds its commit on this Mac,
# compares that with what GitHub built, and starts it. On an Apple silicon Mac
# it covers what the release workflow's Intel ones can't.
#
#   ./scripts/check-before-approval.sh <run id>
#
# Needs the same things as verify.sh.
set -euo pipefail
cd "$(dirname "$0")/.."
run="${1:?usage: check-before-approval.sh <run id>}"
repo="parsadotsh/pintu"

tmp="$(mktemp -d)"
trap 'git worktree remove --force "$tmp/src" 2>/dev/null || true; rm -rf "$tmp"' EXIT

read -r workflow ref commit < <(gh api "repos/$repo/actions/runs/$run" --jq '"\(.path) \(.head_branch) \(.head_sha)"')
[[ "$workflow" == .github/workflows/release.yml ]] || { echo "Run $run isn't a release." >&2; exit 1; }
echo "Run $run: $ref, commit $commit"
gh run download "$run" --repo "$repo" --name unsigned --dir "$tmp/github"

echo "Building it here ($(uname -m))…"
git fetch --quiet origin "$commit"
git worktree add --quiet --detach "$tmp/src" "$commit"
VERSION="$ref" "$tmp/src/scripts/build.sh" release >"$tmp/build.log" 2>&1 || { tail -30 "$tmp/build.log" >&2; exit 1; }
if ! cmp "$tmp/github/Pintu-unsigned.zip" "$tmp/src/dist/Pintu-unsigned.zip"; then
  echo "  Different. Don't approve it before you know why:"
  diff "$tmp/github/buildinfo.txt" "$tmp/src/dist/buildinfo.txt" || true
  exit 1
fi
echo "  Identical: $(shasum -a 256 "$tmp/github/Pintu-unsigned.zip" | cut -d' ' -f1)"

echo "Starting it…"
./scripts/check-app.sh "$tmp/github/Pintu-unsigned.zip" "$ref"
echo "Good to approve: https://github.com/$repo/actions/runs/$run"
