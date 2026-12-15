#!/bin/sh
# Verify a candidate and exercise the native installer without touching services.
set -eu
cd "$(dirname "$0")/.."

case "${1:-}" in
  -h|--help) echo 'usage: scripts/release-smoke.sh VERSION'; exit 0 ;;
esac
[ "$#" -eq 1 ] || { echo 'usage: scripts/release-smoke.sh VERSION' >&2; exit 2; }
version=$1

sh scripts/release.sh "$version" --verify
case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) exit 2 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) exit 2 ;;
esac

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
DUOMU_BIN_DIR="$scratch/bin" DUOMU_BINARY="$PWD/dist/duomu-$os-$arch" \
  DUOMU_NO_HERDR=1 DUOMU_NO_OPEN=1 sh docs/install.sh
cmp "dist/duomu-$os-$arch" "$scratch/bin/duomu"
test -L "$scratch/bin/collie"
test "$(readlink "$scratch/bin/collie")" = "duomu"
test "$("$scratch/bin/duomu" version)" = "duomu $version"
test "$("$scratch/bin/collie" version)" = "duomu $version"
