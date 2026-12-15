#!/bin/sh
set -eu

fail() { printf '%s\n' "$1" >&2; exit 1; }

# Resolve the previous date tag BEFORE creating $version: a re-run must not pick
# the current tag and empty previous..HEAD. The bilingual, user-facing copy is
# generated from that range and placed before the install notes; its duomu-release
# marker block is the only structured Release data source for the changelog page.
install_notes='安装：`curl -fsSL https://duomu.taoai.site/install.sh | sh`（做 hub 加 `-s -- hub`，加入电脑见 README）。也可以直接下载下面对应平台的二进制。'
if [ "${DUOMU_RELEASE_INSTALL_NOTES_ONLY:-${COLLIE_RELEASE_INSTALL_NOTES_ONLY:-0}}" = 1 ]; then
  printf '%s\n\n%s\n' '<!-- duomu-release:ci-install-only -->' "$install_notes"
  exit 0
fi
if [ "${1:-}" = "--install-only" ]; then
  printf '%s\n' "$install_notes"
  exit 0
fi
release_notes=$install_notes
version=$1
revision=$2
notes_dir=$(dirname -- "$0")
notes_generator=$notes_dir/release-notes.mjs
copy_generator=$notes_dir/release-copy.mjs
[ -f "$notes_generator" ] || fail "release notes generator is missing: $notes_generator"
[ -f "$copy_generator" ] || fail "release copy generator is missing: $copy_generator"
git fetch origin --tags --quiet || fail 'failed to synchronize release tags from origin'
# A shallow clone truncates the previous..revision range: the generators would
# see only the tip commit (often a merge subject with no feat/fix entries) and
# silently publish install-only notes. Complete the history before resolving
# the range, and refuse if the previous tag cannot be reached from HEAD.
if [ "$(git rev-parse --is-shallow-repository 2>/dev/null)" = "true" ]; then
  git fetch origin --unshallow --tags --quiet || fail 'shallow clone could not be completed; run git fetch --unshallow before releasing'
fi
previous_tag=$(node "$notes_generator" --resolve-previous --current "$version") || fail "failed to resolve the previous date release tag before tagging $version"
git merge-base --is-ancestor "$previous_tag" "$revision" || fail "previous release tag $previous_tag is not an ancestor of $revision; complete the clone history before releasing"
# merge-base treats A==B as an ancestor, so an empty range (the previous tag
# already sits on HEAD) passes above. Refuse it: an empty range can only
# produce install-only notes, never a real release.
[ "$(git rev-parse "$previous_tag^{commit}")" != "$revision" ] || fail "empty release range: $previous_tag already points at $revision, nothing new to release"
summary=$(node "$copy_generator" --from "$previous_tag" --to "$revision") || fail "failed to generate bilingual release copy for $previous_tag..$revision"
if [ -n "$summary" ]; then release_notes=$(printf '%s\n\n%s' "$summary" "$install_notes"); fi

printf '%s\n' "$release_notes"
