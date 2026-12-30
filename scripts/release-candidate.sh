#!/bin/sh
# Accept the unsigned release candidate downloaded into dist/ for the current
# commit. scripts/find_candidate.py has already checked which run built it, which
# is what vouches for release.txt: checksums.txt does not cover that file.
set -eu
usage() {
  echo 'usage: scripts/release-candidate.sh VERSION'
}
case "${1:-}" in
  -h|--help) usage; exit 0 ;;
esac
[ "$#" -eq 1 ] || { usage >&2; exit 2; }
version=$1
cd "$(dirname "$0")/.."

[ -f dist/release.txt ] || { echo 'dist/ has no candidate' >&2; exit 1; }
# Artifacts drop file modes and leave out the byte-identical legacy names.
for target in darwin-amd64 darwin-arm64 linux-amd64 linux-arm64; do
  [ -f "dist/duomu-$target" ] || { echo "the candidate has no duomu-$target" >&2; exit 1; }
  chmod 755 "dist/duomu-$target"
  cp -p "dist/duomu-$target" "dist/collie-$target"
done
sh scripts/release.sh "$version" --verify
