#!/bin/sh
# Find or accept the unsigned release candidate built for the current commit.
set -eu
usage() {
  echo 'usage: scripts/release-candidate.sh [--find] VERSION'
  echo '  default  verify the candidate downloaded into dist/'
  echo '  --find   print the ID of the workflow run that holds it, or nothing'
}
cd "$(dirname "$0")/.."
find_run=0
case "${1:-}" in
  -h|--help) usage; exit 0 ;;
  --find) find_run=1; shift ;;
esac
[ "$#" -eq 1 ] || { usage >&2; exit 2; }
version=$1
revision=$(git rev-parse HEAD)

if [ "$find_run" -eq 1 ]; then
  : "${GITHUB_REPOSITORY:?set GITHUB_REPOSITORY to owner/name}"
  exec gh api "repos/$GITHUB_REPOSITORY/actions/artifacts?name=unsigned-candidate-$version-$revision&per_page=20" --jq "
    [.artifacts[] | select(.expired | not) | .workflow_run
      | select(.head_sha == \"$revision\" and .head_repository_id == .repository_id
          and (.head_branch == \"main\" or .head_branch == \"release\"))][0].id // empty"
fi

[ -f dist/release.txt ] || { echo 'dist/ has no candidate' >&2; exit 1; }
# Artifacts drop file modes and leave out the byte-identical legacy names.
for binary in dist/duomu-*; do
  chmod 755 "$binary"
  cp -p "$binary" "dist/collie-${binary#dist/duomu-}"
done
sh scripts/release.sh "$version" --verify
