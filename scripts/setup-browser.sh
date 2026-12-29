#!/usr/bin/env bash
# Prepare the pinned Playwright and Chromium on a GitHub-hosted Ubuntu runner.
# DIR is cached between runs. A complete DIR needs no network access.
set -euo pipefail
shopt -s nullglob # an image that already has every package leaves no debs
case "${1:-}" in
  -h|--help) echo 'usage: scripts/setup-browser.sh DIR'; exit 0 ;;
esac
[ "$#" -eq 1 ] || { echo 'usage: scripts/setup-browser.sh DIR' >&2; exit 2; }
dir=$1
repo=$(cd "$(dirname "$0")/.." && pwd)
version=$(cat "$repo/scripts/test/playwright-version")
module=$dir/npm/node_modules/playwright
export PLAYWRIGHT_BROWSERS_PATH=$dir/browsers
cjk_font=fonts-noto-cjk
attempts=3
attempt_seconds=60

# Cut off a stalled attempt early: a slow mirror must not consume the whole job.
retry() {
  local attempt
  for attempt in $(seq "$attempts"); do
    if "$@"; then return 0; fi
    echo "::warning::$1 failed or exceeded ${attempt_seconds}s (attempt $attempt/$attempts)"
  done
  return 1
}

install_npm() {
  timeout -k 5 "$attempt_seconds" \
    npm install --prefix "$dir/npm" --no-save --ignore-scripts --no-audit --no-fund "playwright@$version"
}

install_chromium() {
  timeout -k 5 "$attempt_seconds" node "$module/cli.js" install --only-shell chromium
}

install_packages() {
  # Runs as root so that timeout can stop apt itself.
  sudo env "PATH=$PATH" timeout -k 5 "$attempt_seconds" node "$module/cli.js" install-deps chromium &&
    sudo timeout -k 5 "$attempt_seconds" apt-get install --yes --no-install-recommends "$cjk_font" && return 0
  sudo dpkg --configure -a
  # The image prefers one regional mirror. Fall back to the next mirrors in its list.
  sudo sed -i '/azure\./d' /etc/apt/apt-mirrors.txt
  return 1
}

if [ -f "$dir/complete" ]; then
  # The debs were authenticated by apt when they were first downloaded.
  debs=("$dir"/debs/*.deb)
  if [ "${#debs[@]}" -gt 0 ]; then sudo dpkg --install "${debs[@]}"; fi
else
  rm -rf "$dir"
  mkdir -p "$dir/debs"
  retry install_npm
  retry install_chromium
  sudo apt-get clean
  echo 'APT::Keep-Downloaded-Packages "true";' | sudo tee /etc/apt/apt.conf.d/99keep-debs >/dev/null
  retry install_packages
  debs=(/var/cache/apt/archives/*.deb)
  if [ "${#debs[@]}" -gt 0 ]; then cp "${debs[@]}" "$dir/debs/"; fi
  touch "$dir/complete"
fi

if [ -n "${GITHUB_ENV:-}" ]; then
  printf '%s\n' "PLAYWRIGHT_BROWSERS_PATH=$PLAYWRIGHT_BROWSERS_PATH" "COLLIE_TEST_PLAYWRIGHT=$module" >> "$GITHUB_ENV"
fi
