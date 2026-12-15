# Sourced by release.sh.
write_checksums() { (cd dist && shasum -a 256 "$@" > checksums.txt); }

verify_assets() {
  check_signature=$1
  shift
  if ! printf '%s\n%s\n' "$version" "$revision" | cmp -s - dist/release.txt; then
    fail "dist/ is missing a build for $version at $revision; build it with --dry first"
  fi
  checksums=$(cd dist && shasum -a 256 "$@")
  if ! printf '%s\n' "$checksums" | cmp -s - dist/checksums.txt; then
    fail 'dist/ assets no longer match checksums.txt'
  fi

  for asset do
    target=${asset#duomu-}
    target=${target#collie-}
    os=${target%-*} arch=${target##*-}
    if [ "${asset#collie-}" != "$asset" ]; then
      cmp -s "dist/duomu-$target" "dist/$asset" || fail "dist/$asset does not match dist/duomu-$target"
    fi
    if ! go version -m "dist/$asset" | awk -v rev="$revision" -v os="$os" -v arch="$arch" '
      $1 == "build" && $2 == "vcs.revision=" rev { revision_matches = 1 }
      $1 == "build" && $2 == "vcs.modified=false" { clean = 1 }
      $1 == "build" && $2 == "GOOS=" os { os_matches = 1 }
      $1 == "build" && $2 == "GOARCH=" arch { arch_matches = 1 }
      END { exit !(revision_matches && clean && os_matches && arch_matches) }
    '; then
      fail "dist/$asset was not built for $os/$arch from the clean commit $revision"
    fi
    if [ "$os" = darwin ] && [ "$check_signature" = yes ]; then
      verify_darwin_codesign "dist/$asset"
    fi
  done
  [ -f LICENSE ] && cmp -s LICENSE dist/LICENSE || fail 'dist/LICENSE is missing or does not match LICENSE'
}
