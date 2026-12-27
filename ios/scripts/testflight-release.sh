#!/usr/bin/env bash
# Build, verify, and upload one signed iOS release. Configuration is environment-only.
set -euo pipefail
umask 077

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$REPO_ROOT"
STATE_DIR="${RUNNER_TEMP:?RUNNER_TEMP is required}/duomu-testflight-secrets"
BUILD_DIR="$RUNNER_TEMP/duomu-testflight-build"
KEYCHAIN_PATH="$STATE_DIR/signing.keychain-db"
PROFILES_DIR="$HOME/Library/MobileDevice/Provisioning Profiles"
KNOWN_CLOUD_BUILD_MAXIMUM=2

fail() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

missing=()
for name in APPLE_TEAM_ID IOS_BUNDLE_ID APPLE_CERT_P12_BASE64 APPLE_CERT_PASSWORD \
    APPLE_PROVISIONING_PROFILE_APP_BASE64 APPLE_PROVISIONING_PROFILE_WIDGET_BASE64; do
    [[ -n "${!name:-}" ]] || missing+=("$name")
done
if ((${#missing[@]} > 0)); then
    fail "missing required signing configuration: ${missing[*]}"
fi

API_MODE=false
if [[ -n "${ASC_KEY_ID:-}" || -n "${ASC_PRIVATE_KEY_P8_BASE64:-}" ]]; then
    [[ -n "${ASC_KEY_ID:-}" && -n "${ASC_PRIVATE_KEY_P8_BASE64:-}" ]] \
        || fail "ASC_KEY_ID and ASC_PRIVATE_KEY_P8_BASE64 must be configured together"
    API_MODE=true
else
    [[ -n "${APPLE_ID:-}" && -n "${APPLE_APP_SPECIFIC_PASSWORD:-}" ]] \
        || fail "configure either an ASC .p8 key pair or APPLE_ID plus APPLE_APP_SPECIFIC_PASSWORD"
fi

if [[ "${GITHUB_REF_TYPE:-}" == "tag" ]]; then
    [[ "${GITHUB_REF_NAME:-}" == ios-v* ]] || fail "release tags must start with ios-v"
    VERSION="${GITHUB_REF_NAME#ios-v}"
else
    VERSION="${VERSION_INPUT:-}"
fi
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "version must use X.Y.Z form"
WIDGET_BUNDLE_ID="$IOS_BUNDLE_ID.widgets"
APP_GROUP_ID="group.$IOS_BUNDLE_ID"

mkdir -p "$STATE_DIR" "$BUILD_DIR" "$PROFILES_DIR"
cleanup_on_exit() {
    status=$?
    trap - EXIT
    if ! "$REPO_ROOT/ios/scripts/cleanup-testflight.sh"; then
        printf 'error: signing cleanup failed\n' >&2
        if ((status == 0)); then status=1; fi
    fi
    exit "$status"
}
trap cleanup_on_exit EXIT

ASC_AUTH_ARGS=()
if [[ "$API_MODE" == true ]]; then
    ASC_PRIVATE_KEY_PATH="$STATE_DIR/asc-private-key.p8"
    printf '%s' "$ASC_PRIVATE_KEY_P8_BASE64" | base64 --decode > "$ASC_PRIVATE_KEY_PATH"
    ASC_AUTH_ARGS=(--bundle-id "$IOS_BUNDLE_ID" --key-id "$ASC_KEY_ID" --private-key-path "$ASC_PRIVATE_KEY_PATH")
    if [[ -n "${ASC_ISSUER_ID:-}" ]]; then
        ASC_AUTH_ARGS+=(--issuer-id "$ASC_ISSUER_ID")
    fi
    BUILD_ARGS=(next-build-number "${ASC_AUTH_ARGS[@]}")
    if [[ -n "${BUILD_NUMBER_INPUT:-}" ]]; then
        BUILD_ARGS+=(--build-number "$BUILD_NUMBER_INPUT")
    fi
    BUILD_NUMBER=$(node ios/scripts/asc-testflight.mjs "${BUILD_ARGS[@]}")
elif [[ -n "${BUILD_NUMBER_INPUT:-}" ]]; then
    BUILD_NUMBER="$BUILD_NUMBER_INPUT"
else
    BUILD_NUMBER=$(date -u +%s)
fi
[[ "$BUILD_NUMBER" =~ ^[1-9][0-9]{0,14}$ ]] || fail "build number must be a positive integer of at most 15 digits"
((10#$BUILD_NUMBER > KNOWN_CLOUD_BUILD_MAXIMUM)) || fail "build number must be greater than known cloud build $KNOWN_CLOUD_BUILD_MAXIMUM"
printf 'Release version %s (%s); upload mode: %s\n' "$VERSION" "$BUILD_NUMBER" "$API_MODE"

KEYCHAIN_PASS=$(openssl rand -hex 24)
P12_PATH="$STATE_DIR/distribution.p12"
security create-keychain -p "$KEYCHAIN_PASS" "$KEYCHAIN_PATH"
security set-keychain-settings -lut 21600 "$KEYCHAIN_PATH"
security unlock-keychain -p "$KEYCHAIN_PASS" "$KEYCHAIN_PATH"
security list-keychains -d user -s "$KEYCHAIN_PATH" login.keychain-db
printf '%s' "$APPLE_CERT_P12_BASE64" | base64 --decode > "$P12_PATH"
security import "$P12_PATH" -P "$APPLE_CERT_PASSWORD" -A -t cert -f pkcs12 -k "$KEYCHAIN_PATH"
security set-key-partition-list -S apple-tool:,apple: -k "$KEYCHAIN_PASS" "$KEYCHAIN_PATH"
rm -f -- "$P12_PATH"
IDENTITIES=$(security find-identity -v -p codesigning "$KEYCHAIN_PATH")
grep -Eq '[1-9][0-9]* valid identities found' <<< "$IDENTITIES" || fail "no valid distribution identity in temporary keychain"

install_profile() {
    local encoded="$1"
    local bundle_id="$2"
    local require_push="$3"
    local label="$4"
    local raw_profile="$STATE_DIR/$label.mobileprovision"
    local decoded_profile="$STATE_DIR/$label.plist"
    local info uuid profile_name
    local name_var="$5"
    local -a push_args=()
    printf '%s' "$encoded" | base64 --decode > "$raw_profile"
    security cms -D -i "$raw_profile" -o "$decoded_profile"
    if [[ "$require_push" == true ]]; then
        push_args=(--require-push)
    fi
    info=$(python3 ios/scripts/validate-testflight-profile.py "$decoded_profile" \
        --bundle-id "$bundle_id" --team-id "$APPLE_TEAM_ID" --app-group "$APP_GROUP_ID" \
        "${push_args[@]+"${push_args[@]}"}")
    IFS=$'\t' read -r uuid profile_name <<< "$info"
    cp "$raw_profile" "$PROFILES_DIR/$uuid.mobileprovision"
    printf '%s\n' "$PROFILES_DIR/$uuid.mobileprovision" >> "$STATE_DIR/profile-paths"
    printf -v "$name_var" '%s' "$profile_name"
}

install_profile "$APPLE_PROVISIONING_PROFILE_APP_BASE64" "$IOS_BUNDLE_ID" true app APP_PROFILE_NAME
install_profile "$APPLE_PROVISIONING_PROFILE_WIDGET_BASE64" "$WIDGET_BUNDLE_ID" false widgets WIDGET_PROFILE_NAME

ARCHIVE_PATH="$BUILD_DIR/Duomu.xcarchive"
EXPORT_DIR="$BUILD_DIR/export"
ARTIFACT_DIR="$BUILD_DIR/artifacts"
mkdir -p "$EXPORT_DIR" "$ARTIFACT_DIR"

xcodebuild \
    -project ios/Duomu.xcodeproj \
    -scheme Duomu \
    -configuration Release \
    -destination 'generic/platform=iOS' \
    -derivedDataPath "$BUILD_DIR/DerivedData" \
    -archivePath "$ARCHIVE_PATH" \
    DEVELOPMENT_TEAM="$APPLE_TEAM_ID" \
    DUOMU_BUNDLE_ID="$IOS_BUNDLE_ID" \
    DUOMU_APP_PROVISIONING_PROFILE="$APP_PROFILE_NAME" \
    DUOMU_WIDGETS_PROVISIONING_PROFILE="$WIDGET_PROFILE_NAME" \
    MARKETING_VERSION="$VERSION" \
    CURRENT_PROJECT_VERSION="$BUILD_NUMBER" \
    CODE_SIGN_STYLE=Manual \
    CODE_SIGN_IDENTITY='Apple Distribution' \
    SWIFT_COMPILATION_MODE=wholemodule \
    COMPILER_INDEX_STORE_ENABLE=NO \
    archive

EXPORT_OPTIONS="$STATE_DIR/ExportOptions.plist"
python3 - "$EXPORT_OPTIONS" "$APP_PROFILE_NAME" "$WIDGET_PROFILE_NAME" <<'PY'
import os
import plistlib
import sys

options = {
    "method": "app-store-connect",
    "signingStyle": "manual",
    "teamID": os.environ["APPLE_TEAM_ID"],
    "uploadSymbols": True,
    "provisioningProfiles": {
        os.environ["IOS_BUNDLE_ID"]: sys.argv[2],
        os.environ["IOS_BUNDLE_ID"] + ".widgets": sys.argv[3],
    },
}
with open(sys.argv[1], "wb") as handle:
    plistlib.dump(options, handle)
PY
xcodebuild -exportArchive \
    -archivePath "$ARCHIVE_PATH" \
    -exportOptionsPlist "$EXPORT_OPTIONS" \
    -exportPath "$EXPORT_DIR"

shopt -s nullglob
IPA_FILES=("$EXPORT_DIR"/*.ipa)
shopt -u nullglob
((${#IPA_FILES[@]} == 1)) || fail "expected exactly one exported IPA, found ${#IPA_FILES[@]}"
IPA_PATH="${IPA_FILES[0]}"
VERIFY_DIR="$BUILD_DIR/verify"
mkdir -p "$VERIFY_DIR"
unzip -q "$IPA_PATH" -d "$VERIFY_DIR"
APP_PATH="$VERIFY_DIR/Payload/Duomu.app"
WIDGET_PATH="$APP_PATH/PlugIns/DuomuWidgets.appex"
[[ -d "$APP_PATH" && -d "$WIDGET_PATH" ]] || fail "exported IPA is missing the app or widget bundle"

assert_plist() {
    local path="$1"
    local key="$2"
    local expected="$3"
    local actual
    actual=$(/usr/libexec/PlistBuddy -c "Print :$key" "$path")
    [[ "$actual" == "$expected" ]] || fail "$path $key: expected $expected, got $actual"
}

assert_plist "$APP_PATH/Info.plist" CFBundleIdentifier "$IOS_BUNDLE_ID"
assert_plist "$APP_PATH/Info.plist" CFBundleShortVersionString "$VERSION"
assert_plist "$APP_PATH/Info.plist" CFBundleVersion "$BUILD_NUMBER"
assert_plist "$WIDGET_PATH/Info.plist" CFBundleIdentifier "$WIDGET_BUNDLE_ID"
assert_plist "$WIDGET_PATH/Info.plist" CFBundleShortVersionString "$VERSION"
assert_plist "$WIDGET_PATH/Info.plist" CFBundleVersion "$BUILD_NUMBER"
SDK_NAME=$(/usr/libexec/PlistBuddy -c 'Print :DTSDKName' "$APP_PATH/Info.plist")
[[ "$SDK_NAME" =~ ^iphoneos[0-9] ]] || fail "IPA was not built against iphoneos SDK: $SDK_NAME"

codesign --verify --deep --strict --verbose=2 "$APP_PATH"
codesign --verify --strict --verbose=2 "$WIDGET_PATH"
SIGNATURE_INFO=$(codesign -dvvv "$APP_PATH" 2>&1)
grep -q '^Authority=Apple Distribution' <<< "$SIGNATURE_INFO" || fail "app is not signed with Apple Distribution"
codesign -d --entitlements - --xml "$APP_PATH" > "$VERIFY_DIR/app-entitlements.plist"
codesign -d --entitlements - --xml "$WIDGET_PATH" > "$VERIFY_DIR/widget-entitlements.plist"
assert_plist "$VERIFY_DIR/app-entitlements.plist" application-identifier "$APPLE_TEAM_ID.$IOS_BUNDLE_ID"
assert_plist "$VERIFY_DIR/app-entitlements.plist" aps-environment production
assert_plist "$VERIFY_DIR/app-entitlements.plist" get-task-allow false
assert_plist "$VERIFY_DIR/app-entitlements.plist" com.apple.security.application-groups:0 "$APP_GROUP_ID"
assert_plist "$VERIFY_DIR/app-entitlements.plist" keychain-access-groups:0 "$APPLE_TEAM_ID.$IOS_BUNDLE_ID"
assert_plist "$VERIFY_DIR/widget-entitlements.plist" application-identifier "$APPLE_TEAM_ID.$WIDGET_BUNDLE_ID"
assert_plist "$VERIFY_DIR/widget-entitlements.plist" get-task-allow false
assert_plist "$VERIFY_DIR/widget-entitlements.plist" com.apple.security.application-groups:0 "$APP_GROUP_ID"
assert_plist "$VERIFY_DIR/widget-entitlements.plist" keychain-access-groups:0 "$APPLE_TEAM_ID.$IOS_BUNDLE_ID"

security cms -D -i "$APP_PATH/embedded.mobileprovision" -o "$VERIFY_DIR/app-embedded.plist"
security cms -D -i "$WIDGET_PATH/embedded.mobileprovision" -o "$VERIFY_DIR/widget-embedded.plist"
python3 ios/scripts/validate-testflight-profile.py "$VERIFY_DIR/app-embedded.plist" \
    --bundle-id "$IOS_BUNDLE_ID" --team-id "$APPLE_TEAM_ID" --app-group "$APP_GROUP_ID" --require-push > /dev/null
python3 ios/scripts/validate-testflight-profile.py "$VERIFY_DIR/widget-embedded.plist" \
    --bundle-id "$WIDGET_BUNDLE_ID" --team-id "$APPLE_TEAM_ID" --app-group "$APP_GROUP_ID" > /dev/null

verify_dsym() {
    local binary="$1"
    local dsym="$2"
    local binary_uuid dsym_uuid
    binary_uuid=$(xcrun dwarfdump --uuid "$binary" | awk '$3 == "(arm64)" {print $2}')
    dsym_uuid=$(xcrun dwarfdump --uuid "$dsym" | awk '$3 == "(arm64)" {print $2}')
    [[ -n "$binary_uuid" && "$binary_uuid" == "$dsym_uuid" ]] || fail "dSYM UUID mismatch for $binary"
    printf 'Verified arm64 dSYM UUID %s for %s\n' "$binary_uuid" "$binary"
}
verify_dsym "$APP_PATH/Duomu" "$ARCHIVE_PATH/dSYMs/Duomu.app.dSYM"
verify_dsym "$WIDGET_PATH/DuomuWidgets" "$ARCHIVE_PATH/dSYMs/DuomuWidgets.appex.dSYM"

cp "$IPA_PATH" "$ARTIFACT_DIR/"
cp -R "$ARCHIVE_PATH/dSYMs" "$ARTIFACT_DIR/dSYMs"
UPLOAD_MODE=altool
if [[ "$API_MODE" == true ]]; then
    UPLOAD_MODE=asc-api
    UPLOAD_ARGS=(upload "${ASC_AUTH_ARGS[@]}" --ipa "$IPA_PATH" --version "$VERSION" --build-number "$BUILD_NUMBER")
    if [[ -n "${ASC_BETA_GROUPS:-}" ]]; then
        UPLOAD_ARGS+=(--beta-groups "$ASC_BETA_GROUPS" --locale "${ASC_BETA_LOCALE:-en-US}")
        if [[ -n "${ASC_BETA_WHAT_TO_TEST:-}" ]]; then
            UPLOAD_ARGS+=(--what-to-test "$ASC_BETA_WHAT_TO_TEST")
        fi
    fi
    if ! UPLOAD_JSON=$(node ios/scripts/asc-testflight.mjs "${UPLOAD_ARGS[@]}"); then
        fail "ASC API upload or external beta distribution failed"
    fi
    printf '%s\n' "$UPLOAD_JSON" | tee "$ARTIFACT_DIR/upload-result.json"
    IPA_SHA256=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["ipaSha256"])' "$ARTIFACT_DIR/upload-result.json")
else
    IPA_SHA256=$(shasum -a 256 "$IPA_PATH" | awk '{print $1}')
    printf 'App-specific password mode supports upload and internal-group automatic distribution only; configure a .p8 API key and ASC_BETA_GROUPS for external beta groups.\n'
    xcrun altool --upload-app --type ios -f "$IPA_PATH" -u "$APPLE_ID" -p '@env:APPLE_APP_SPECIFIC_PASSWORD'
fi

XCODE_DETAILS=$(xcodebuild -version)
SDK_VERSION=$(xcrun --sdk iphoneos --show-sdk-version)
export VERSION BUILD_NUMBER IPA_SHA256 UPLOAD_MODE XCODE_DETAILS SDK_VERSION
python3 - "$ARTIFACT_DIR/build-metadata.json" <<'PY'
import json
import os
import sys

metadata = {
    "version": os.environ["VERSION"],
    "buildNumber": os.environ["BUILD_NUMBER"],
    "sourceRevision": os.environ.get("GITHUB_SHA", ""),
    "xcode": os.environ["XCODE_DETAILS"],
    "iphoneosSdk": os.environ["SDK_VERSION"],
    "ipaSha256": os.environ["IPA_SHA256"],
    "uploadMode": os.environ["UPLOAD_MODE"],
}
with open(sys.argv[1], "w", encoding="utf-8") as handle:
    json.dump(metadata, handle, indent=2)
    handle.write("\n")
PY
if [[ -n "${GITHUB_ENV:-}" ]]; then
    printf 'IOS_ARTIFACT_DIR=%s\nIOS_RELEASE_LABEL=%s\n' "$ARTIFACT_DIR" "$VERSION-$BUILD_NUMBER" >> "$GITHUB_ENV"
fi
printf 'TestFlight upload succeeded for %s (%s), IPA SHA-256 %s\n' "$VERSION" "$BUILD_NUMBER" "$IPA_SHA256"
