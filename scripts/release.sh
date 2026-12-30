#!/bin/sh
# Build Duomu for macOS and Linux and publish a GitHub release.
#
# Tags are vYYYY.MMDD.N: the repository also carries upstream's v0.x tags,
# and a date-based version is always newer than those and never collides.
#
# install.sh downloads releases/latest/download/duomu-<os>-<arch> (with legacy
# collie-<os>-<arch> aliases), so the asset names below are part of the contract.
#
# Darwin binaries are signed on macOS with a pinned certificate and fixed
# identifier so macOS TCC keeps folder/privacy grants across self-updates.
# Configure signing credentials via 1Password (legacy COLLIE_* aliases also supported):
#   DUOMU_DARWIN_CODESIGN_OP_VAULT          1Password vault name
#   DUOMU_DARWIN_CODESIGN_OP_ITEM           1Password item name or ID
#   DUOMU_DARWIN_CODESIGN_OP_P12_FIELD      attachment name (default: collie-codesign.p12)
#   DUOMU_DARWIN_CODESIGN_OP_PASSWORD_FIELD password field (default: p12_password)
# Or via local 0600 files (plaintext password env vars are rejected):
#   DUOMU_DARWIN_CODESIGN_P12               path to .p12 file (mode 0600/0400)
#   DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE path to password file (mode 0600/0400)
# Optional overrides:
#   DUOMU_DARWIN_CODESIGN_ID                fixed identifier (default: io.github.taosama.collie)
#   DUOMU_DARWIN_CODESIGN_CERT              signing identity / CN (default: Collie Code Signing)
#   DUOMU_DARWIN_CODESIGN_CERT_SHA1         pinned leaf SHA-1 fingerprint (40 hex chars)
#   DUOMU_DARWIN_CODESIGN_REQUIRED          set to 1 to require darwin signing during --dry
set -eu
# Disable shell tracing immediately so signing secrets can never be echoed
# to stderr even when invoked as `sh -x` or `bash --posix -x`.
{ set +x; } 2>/dev/null
if [ -n "${DUOMU_DARWIN_CODESIGN_P12_PASSWORD:+x}" ]; then
  echo 'DUOMU_DARWIN_CODESIGN_P12_PASSWORD is not supported; pass a 0600 file via DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE or use 1Password' >&2
  exit 1
fi
if [ -n "${COLLIE_DARWIN_CODESIGN_P12_PASSWORD:+x}" ]; then
  echo 'COLLIE_DARWIN_CODESIGN_P12_PASSWORD is not supported; pass a 0600 file via DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE (or legacy COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE) or use 1Password' >&2
  exit 1
fi

usage() {
  echo 'usage: scripts/release.sh VERSION [--dry|--verify|--sign|--publish]'
  echo '  --dry      build only (into dist/); signs darwin binaries when signing env is set'
  echo '  --verify   check unsigned candidate manifests, checksums and build metadata'
  echo '  --sign     sign and verify an existing candidate on macOS'
  echo '  --publish  publish the verified, signed dist/ assets without rebuilding'
  echo '  default    build, sign, and publish'
}

fail() {
  echo "$1" >&2
  exit 1
}

usage_error() {
  usage >&2
  exit 2
}

case "${1:-}" in -h|--help) usage; exit 0 ;; esac
[ "$#" -ge 1 ] && [ "$#" -le 2 ] || usage_error
version=$1
shift
case "${1:-}" in
  --dry) set -- -d ;;
  --publish) set -- -p ;;
  --verify) set -- -v ;;
  --sign) set -- -s ;;
  --help) set -- -h ;;
esac
mode=release
if getopts ':dpsvh' option; then
  case "$option" in
    d) mode=dry ;;
    p) mode=publish ;;
    v) mode=verify ;;
    s) mode=sign ;;
    h) usage; exit 0 ;;
    *) usage_error ;;
  esac
fi
shift "$((OPTIND - 1))"
[ "$#" -eq 0 ] || usage_error

cd "$(dirname "$0")/.."
case "$version" in v[0-9]*) ;; *) echo 'version must look like v0.1.0' >&2; exit 2 ;; esac
tag=refs/tags/$version
git check-ref-format "$tag" || fail "invalid release tag: $version"

set -- duomu-darwin-amd64 duomu-darwin-arm64 duomu-linux-amd64 duomu-linux-arm64
legacy_assets='collie-darwin-amd64 collie-darwin-arm64 collie-linux-amd64 collie-linux-arm64'
revision=$(git rev-parse HEAD)

# D7: keep macOS codesign identifier as io.github.taosama.collie in this wave.
codesign_id=${DUOMU_DARWIN_CODESIGN_ID:-${COLLIE_DARWIN_CODESIGN_ID:-io.github.taosama.collie}}
codesign_cert=${DUOMU_DARWIN_CODESIGN_CERT:-${COLLIE_DARWIN_CODESIGN_CERT:-Collie Code Signing}}
codesign_leaf_sha1=$(printf '%s' "${DUOMU_DARWIN_CODESIGN_CERT_SHA1:-${COLLIE_DARWIN_CODESIGN_CERT_SHA1:-32e2de5b44691296a57169e4e94f319cc616c9cc}}" | tr 'A-F' 'a-f')
codesign_op_p12_field=${DUOMU_DARWIN_CODESIGN_OP_P12_FIELD:-${COLLIE_DARWIN_CODESIGN_OP_P12_FIELD:-collie-codesign.p12}}
codesign_op_password_field=${DUOMU_DARWIN_CODESIGN_OP_PASSWORD_FIELD:-${COLLIE_DARWIN_CODESIGN_OP_PASSWORD_FIELD:-p12_password}}
codesign_p12=${DUOMU_DARWIN_CODESIGN_P12:-${COLLIE_DARWIN_CODESIGN_P12:-}}
codesign_p12_password_file=${DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE:-${COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE:-}}
codesign_op_vault=${DUOMU_DARWIN_CODESIGN_OP_VAULT:-${COLLIE_DARWIN_CODESIGN_OP_VAULT:-}}
codesign_op_item=${DUOMU_DARWIN_CODESIGN_OP_ITEM:-${COLLIE_DARWIN_CODESIGN_OP_ITEM:-}}
codesign_required=${DUOMU_DARWIN_CODESIGN_REQUIRED:-${COLLIE_DARWIN_CODESIGN_REQUIRED:-0}}
release_notes_file=${DUOMU_RELEASE_NOTES_FILE:-${COLLIE_RELEASE_NOTES_FILE:-}}
release_repo=${DUOMU_RELEASE_REPO:-${COLLIE_RELEASE_REPO:-TaoSama/duomu}}

case "$codesign_leaf_sha1" in
  [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) ;;
  *) fail "invalid DUOMU_DARWIN_CODESIGN_CERT_SHA1 (expected 40 hex chars): $codesign_leaf_sha1" ;;
esac

sign_tmp=''
sign_iso_home=''
sign_kc=''
sign_child_pid=''
sign_feeder_pid=''
sign_old_umask=''
sign_active=0
sign_deleting_kc=0

kill_signing_children() {
  if [ -n "$sign_child_pid" ]; then
    kill -TERM "$sign_child_pid" 2>/dev/null || true
    wait "$sign_child_pid" 2>/dev/null || true
    sign_child_pid=''
  fi
  if [ -n "$sign_feeder_pid" ]; then
    kill -TERM "$sign_feeder_pid" 2>/dev/null || true
    wait "$sign_feeder_pid" 2>/dev/null || true
    sign_feeder_pid=''
  fi
}

run_signing_cmd() {
  "$@" &
  sign_child_pid=$!
  set +e
  wait "$sign_child_pid"
  cmd_rc=$?
  set -e
  sign_child_pid=''
  return "$cmd_rc"
}

cleanup_signing() {
  strict=${1:-0}
  if [ "$strict" -eq 0 ]; then
    kill_signing_children
  fi
  [ "$sign_active" -eq 1 ] || return 0
  rc=0
  if [ -n "$sign_kc" ] && [ -e "$sign_kc" ] && [ "$sign_deleting_kc" -eq 0 ]; then
    sign_deleting_kc=1
    if ! run_signing_cmd env HOME="$sign_iso_home" security delete-keychain "$sign_kc" >/dev/null 2>&1; then
      rc=1
    fi
    sign_deleting_kc=0
  fi
  if [ -n "$sign_tmp" ] && [ -e "$sign_tmp" ]; then
    if ! rm -rf -- "$sign_tmp"; then
      rc=1
    fi
  fi
  if [ -n "$sign_old_umask" ]; then
    umask "$sign_old_umask"
    sign_old_umask=''
  fi
  unset p12_pass kc_pass secret_val sec_line q_kc q_kc_pass q_p12 q_p12_pass
  sign_deleting_kc=0
  sign_active=0
  sign_tmp=''
  sign_iso_home=''
  sign_kc=''
  if [ "$strict" -eq 1 ] && [ "$rc" -ne 0 ]; then
    fail 'failed to clean up temporary signing keychain or directory'
  fi
  return "$rc"
}

on_signal() {
  sig=$1
  code=$2
  cleanup_signing 0 || true
  trap - "$sig" EXIT
  exit "$code"
}

trap 'cleanup_signing 0 || true' EXIT
trap 'on_signal INT 130' INT
trap 'on_signal TERM 143' TERM

sec_quote() {
  printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/^/"/' -e 's/$/"/'
}

# Run exactly one password-bearing command via `security -i` over a 0600 in-memory
# FIFO so passwords never touch disk or process argv, and no later interactive
# command can mask an earlier failure.
run_security_one() {
  sec_line=$1
  sec_fifo="$sign_tmp/sec.fifo"
  rm -f -- "$sec_fifo" || return 1
  [ ! -e "$sec_fifo" ] || return 1
  mkfifo -m 600 "$sec_fifo" || return 1
  [ -p "$sec_fifo" ] || return 1
  printf '%s\n' "$sec_line" > "$sec_fifo" &
  sign_feeder_pid=$!
  set +e
  HOME="$sign_iso_home" security -i < "$sec_fifo" >/dev/null &
  sign_child_pid=$!
  wait "$sign_child_pid"
  sec_rc=$?
  sign_child_pid=''
  if [ "$sec_rc" -ne 0 ]; then
    kill -TERM "$sign_feeder_pid" 2>/dev/null || true
  fi
  wait "$sign_feeder_pid" 2>/dev/null
  feeder_rc=$?
  sign_feeder_pid=''
  set -e
  rm -f -- "$sec_fifo" || return 1
  [ "$sec_rc" -eq 0 ] && [ "$feeder_rc" -eq 0 ]
}

# Read a secret from `op read -n` over a 0600 in-memory FIFO (no plaintext file
# on disk) while tracking sign_child_pid for immediate SIGTERM cancellation.
read_op_secret() {
  op_ref=$1
  op_fifo="$sign_tmp/op.fifo"
  rm -f -- "$op_fifo" || return 1
  [ ! -e "$op_fifo" ] || return 1
  mkfifo -m 600 "$op_fifo" || return 1
  [ -p "$op_fifo" ] || return 1
  op read -n "$op_ref" > "$op_fifo" &
  sign_child_pid=$!
  set +e
  IFS= read -r secret_val < "$op_fifo"
  wait "$sign_child_pid"
  op_rc=$?
  sign_child_pid=''
  set -e
  rm -f -- "$op_fifo" || return 1
  [ "$op_rc" -eq 0 ] || return 1
  cr=$(printf '\r')
  secret_val=${secret_val%"$cr"}
  [ -n "$secret_val" ] || return 1
}

require_clean_tree() {
  status=$(git status --porcelain)
  [ -z "$status" ] || fail 'commit your changes first: a release is built from what is committed'
}

resolve_real_path() {
  target=$1
  hops=0
  while [ -L "$target" ]; do
    hops=$((hops + 1))
    [ "$hops" -le 40 ] || return 1
    case "$target" in
      -*) link=$(readlink "./$target") || return 1 ;;
      *) link=$(readlink "$target") || return 1 ;;
    esac
    case "$link" in
      /*) target=$link ;;
      *)
        dir=$(cd -P -- "$(dirname -- "$target")" 2>/dev/null && pwd -P) || return 1
        target="${dir%/}/$link"
        ;;
    esac
  done
  dir=$(cd -P -- "$(dirname -- "$target")" 2>/dev/null && pwd -P) || return 1
  base=$(basename -- "$target")
  printf '%s/%s\n' "${dir%/}" "$base"
}

require_private_file() {
  path=$1
  label=$2
  [ -f "$path" ] && [ -r "$path" ] || fail "set readable $label"
  real_path=$(resolve_real_path "$path") || fail "cannot resolve $label: $path"
  [ -f "$real_path" ] && [ -r "$real_path" ] || fail "set readable $label"
  ls_out=$(ls -ldLeq -- "$real_path") || fail "cannot inspect permissions of $label: $path"
  perm=$(printf '%s\n' "$ls_out" | awk 'NR == 1 { print $1 }')
  acl_lines=$(printf '%s\n' "$ls_out" | awk 'NR > 1 { c++ } END { print c + 0 }')
  case "$perm" in
    *+*) fail "$label must not have an extended ACL (chmod -N): $path ($perm)" ;;
  esac
  if [ "$acl_lines" -gt 0 ]; then
    fail "$label must not have an extended ACL (chmod -N): $path"
  fi
  mode10=$(printf '%s' "$perm" | awk '{ print substr($0, 1, 10) }')
  case "$mode10" in
    -r--------|-rw-------|-r-x------|-rwx------) ;;
    *) fail "$label must not be group- or world-accessible (chmod 600): $path ($perm)" ;;
  esac
}

has_any_codesign_cred_env() {
  [ -n "$codesign_op_vault" ] \
    || [ -n "$codesign_op_item" ] \
    || [ -n "$codesign_p12" ] \
    || [ -n "$codesign_p12_password_file" ]
}

should_sign_darwin() {
  [ "$mode" != dry ] || [ "$codesign_required" = 1 ] || has_any_codesign_cred_env
}

require_darwin_codesign_verify_tools() {
  [ "$(uname -s)" = Darwin ] || fail 'darwin code signing requires macOS (codesign); run release.sh on macOS'
  command -v codesign >/dev/null 2>&1 || fail 'codesign not found'
}

require_darwin_codesign_env() {
  require_darwin_codesign_verify_tools
  command -v security >/dev/null 2>&1 || fail 'security not found'
  command -v openssl >/dev/null 2>&1 || fail 'openssl not found'
  command -v awk >/dev/null 2>&1 || fail 'awk not found'
  command -v mkfifo >/dev/null 2>&1 || fail 'mkfifo not found'
  command -v readlink >/dev/null 2>&1 || fail 'readlink not found'
  if [ -n "$codesign_p12" ] || [ -n "$codesign_p12_password_file" ]; then
    [ -n "$codesign_p12" ] || fail 'set readable DUOMU_DARWIN_CODESIGN_P12'
    [ -n "$codesign_p12_password_file" ] || fail 'set readable DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE'
    require_private_file "$codesign_p12" 'DUOMU_DARWIN_CODESIGN_P12'
    require_private_file "$codesign_p12_password_file" 'DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE'
  elif [ -n "$codesign_op_vault" ] && [ -n "$codesign_op_item" ]; then
    command -v op >/dev/null 2>&1 || fail '1Password CLI (op) not found'
  else
    fail 'darwin code signing credentials not configured: set DUOMU_DARWIN_CODESIGN_OP_VAULT and DUOMU_DARWIN_CODESIGN_OP_ITEM (or DUOMU_DARWIN_CODESIGN_P12 and DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE)'
  fi
}

sign_darwin_assets() {
  sign_old_umask=$(umask)
  umask 077
  sign_tmp=$(mktemp -d "${TMPDIR:-/tmp}/duomu-codesign.XXXXXX")
  sign_iso_home="$sign_tmp/home"
  sign_kc="$sign_iso_home/Library/Keychains/sign.keychain-db"
  sign_active=1

  mkdir -p "$sign_iso_home/Library/Keychains" "$sign_iso_home/Library/Preferences"

  if [ -n "$codesign_p12" ]; then
    p12=$codesign_p12
    IFS= read -r p12_pass < "$codesign_p12_password_file" || true
    cr=$(printf '\r')
    p12_pass=${p12_pass%"$cr"}
    [ -n "$p12_pass" ] || fail 'empty DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE'
  else
    p12="$sign_tmp/cert.p12"
    run_signing_cmd op read --out-file "$p12" --force \
      "op://${codesign_op_vault}/${codesign_op_item}/${codesign_op_p12_field}" >/dev/null \
      || fail 'failed to read .p12 from 1Password'
    read_op_secret \
      "op://${codesign_op_vault}/${codesign_op_item}/${codesign_op_password_field}" \
      || fail 'failed to read .p12 password from 1Password'
    p12_pass=$secret_val
    unset secret_val
  fi

  kc_pass=$(openssl rand -hex 16)
  [ -n "$kc_pass" ] || fail 'failed to generate temporary keychain password'

  q_kc=$(sec_quote "$sign_kc")
  q_kc_pass=$(sec_quote "$kc_pass")
  q_p12=$(sec_quote "$p12")
  q_p12_pass=$(sec_quote "$p12_pass")
  unset p12_pass kc_pass

  # Execute each keychain setup step independently so no later step can mask
  # an earlier failure; only password-bearing steps use single-command `security -i`.
  run_security_one "create-keychain -p $q_kc_pass $q_kc" \
    || fail 'failed to create temporary signing keychain'
  run_signing_cmd env HOME="$sign_iso_home" security set-keychain-settings -lut 300 "$sign_kc" \
    || fail 'failed to configure temporary signing keychain settings'
  run_security_one "unlock-keychain -p $q_kc_pass $q_kc" \
    || fail 'failed to unlock temporary signing keychain'
  run_security_one "import $q_p12 -k $q_kc -P $q_p12_pass -T /usr/bin/codesign -T /usr/bin/security" \
    || fail 'failed to import signing certificate into temporary keychain'
  unset q_p12_pass
  run_security_one "set-key-partition-list -S apple-tool:,apple:,codesign: -s -k $q_kc_pass $q_kc" \
    || fail 'failed to set temporary signing keychain partition list'
  unset q_kc_pass
  run_signing_cmd env HOME="$sign_iso_home" security list-keychains -d user -s "$sign_kc" \
    || fail 'failed to activate isolated temporary signing keychain'

  for asset do
    case "$asset" in
      duomu-darwin-*)
        echo "signing dist/$asset"
        run_signing_cmd env HOME="$sign_iso_home" codesign --force --timestamp=none \
          --keychain "$sign_kc" --sign "$codesign_leaf_sha1" --identifier "$codesign_id" "dist/$asset" \
          || fail "codesign failed for dist/$asset"
        ;;
    esac
  done

  cleanup_signing 1
}

verify_darwin_codesign() {
  bin=$1
  require_darwin_codesign_verify_tools
  expected_req="identifier \"$codesign_id\" and certificate leaf = H\"$codesign_leaf_sha1\""
  codesign --verify --strict -R="$expected_req" "$bin" \
    || fail "$bin failed codesign --verify against requirement: $expected_req"
  cs_info=$(codesign -dvv "$bin" 2>&1) || fail "$bin failed codesign -dvv"
  if ! printf '%s\n' "$cs_info" | awk -v id="$codesign_id" -v cert="$codesign_cert" '
    $0 == "Identifier=" id { id_ok = 1 }
    $0 == "Authority=" cert { cert_ok = 1 }
    $0 == "Signature=adhoc" { adhoc = 1 }
    END { exit !(id_ok && cert_ok && !adhoc) }
  '; then
    printf '%s\n' "$cs_info" >&2
    fail "$bin signature must include Identifier=$codesign_id and Authority=$codesign_cert (non-adhoc)"
  fi
  cs_dr=$(codesign -dr - "$bin" 2>&1) || fail "$bin failed codesign -dr -"
  if ! printf '%s\n' "$cs_dr" | awk -v want="designated => $expected_req" '
    $0 == want { ok = 1 }
    END { exit !ok }
  '; then
    printf '%s\n' "$cs_dr" >&2
    fail "$bin designated requirement must exactly equal: designated => $expected_req"
  fi
}

. ./scripts/release-verify.sh

sync_legacy_aliases() {
  for asset do
    target=${asset#duomu-}
    cp -f "dist/$asset" "dist/collie-$target"
  done
}

build_asset() {
  target=${1#duomu-}
  GOOS=${target%-*} GOARCH=${target##*-} CGO_ENABLED=0 \
    go build -trimpath -ldflags "-s -w -X main.version=$version" -o "dist/$1" .
}

build_assets() {
  sign_darwin=0
  if should_sign_darwin; then
    require_darwin_codesign_env
    sign_darwin=1
  fi
  rm -rf dist
  mkdir -p dist
  build_pids=''
  build_failed=0
  for asset do
    echo "building dist/$asset"
    # Four builds at once need over 8 GB. Hosted macOS runners have 7 GB, where
    # that took four times as long as one after another.
    if [ "$(uname -s)" = Darwin ]; then
      build_asset "$asset" || build_failed=1
    else
      build_asset "$asset" &
      build_pids="$build_pids $!"
    fi
  done
  for build_pid in $build_pids; do
    wait "$build_pid" || build_failed=1
  done
  [ "$build_failed" -eq 0 ] || fail 'building the release assets failed'
  if [ "$sign_darwin" -eq 1 ]; then
    sign_darwin_assets "$@"
    for asset do
      case "$asset" in
        duomu-darwin-*) verify_darwin_codesign "dist/$asset" ;;
      esac
    done
  else
    echo 'note: darwin binaries were not signed (unsigned --dry build; cannot be published)' >&2
  fi
  sync_legacy_aliases "$@"
  [ -f LICENSE ] && cp LICENSE dist/LICENSE
  # shellcheck disable=SC2086
  write_checksums "$@" $legacy_assets
  printf '%s\n%s\n' "$version" "$revision" > dist/release.txt
  cat dist/checksums.txt
}

if [ "$mode" != dry ]; then
  require_clean_tree
fi
if [ "$mode" = release ] || [ "$mode" = dry ]; then
  build_assets "$@"
fi
[ "$mode" = dry ] && exit 0

if [ "$mode" = verify ]; then
  # shellcheck disable=SC2086
  verify_assets no "$@" $legacy_assets
  exit 0
fi
if [ "$mode" = sign ]; then
  # shellcheck disable=SC2086
  verify_assets no "$@" $legacy_assets
  require_darwin_codesign_env
  sign_darwin_assets "$@"
  sync_legacy_aliases "$@"
  # shellcheck disable=SC2086
  write_checksums "$@" $legacy_assets
  # shellcheck disable=SC2086
  verify_assets yes "$@" $legacy_assets
  exit 0
fi

# shellcheck disable=SC2086
verify_assets yes "$@" $legacy_assets
if [ -n "$release_notes_file" ]; then
  release_notes=$(cat "$release_notes_file")
  [ -n "$release_notes" ] || fail 'CI release notes are empty'
else
  release_notes=$(sh scripts/release-notes.sh "$version" "$revision")
fi

# Copy generation can take minutes. Recheck the source and the exact upload set
# after it so a concurrent build cannot replace verified assets before tagging.
require_clean_tree
[ "$(git rev-parse HEAD)" = "$revision" ] || fail 'HEAD changed during the release'
# shellcheck disable=SC2086
verify_assets yes "$@" $legacy_assets

if [ -n "$release_notes_file" ]; then
  exec node scripts/release-ci.mjs --revision "$revision" --publish "$version" --notes-file "$release_notes_file"
fi

if git show-ref --verify --quiet "$tag"; then
  [ "$(git rev-parse "$tag^{commit}")" = "$revision" ] || fail "tag $version points to a different commit"
else
  git tag -a "$version" "$revision" -m "Duomu $version"
fi
git push origin "$tag"
# shellcheck disable=SC2086
(cd dist && gh release create "$version" "$@" $legacy_assets LICENSE checksums.txt --repo "$release_repo" --verify-tag \
  --title "Duomu $version" \
  --notes "$release_notes")
