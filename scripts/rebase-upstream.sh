#!/usr/bin/env bash
set -euo pipefail

if ! git remote get-url upstream >/dev/null 2>&1; then
  git remote add upstream https://github.com/alibaba/open-code-review.git
fi

if [ -n "$(git status --porcelain)" ]; then
  echo "Working tree is dirty. Commit or stash changes before rebasing." >&2
  exit 1
fi

git fetch upstream main --tags
BEHIND=$(git rev-list --count HEAD..upstream/main)
if [ "$BEHIND" -eq 0 ]; then
  echo "Already up to date with upstream/main ($(git rev-parse --short upstream/main))."
  exit 0
fi

echo "Rebasing onto upstream/main ($BEHIND new upstream commits)..."
git rebase upstream/main

echo "Running fork delegate tests..."
go test ./cmd/opencodereview -run 'TestBuildDelegateBundles|TestParseCandidateComments|TestEveryPositionalCommandUsesFriendlyErrors'

echo "Rebase complete. Review git log and push with: git push --force-with-lease origin main"
