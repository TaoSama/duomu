import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const workflow = readFileSync(new URL('../../../.github/workflows/ios.yml', import.meta.url), 'utf8');
const release = readFileSync(new URL('../testflight-release.sh', import.meta.url), 'utf8');
const beta = readFileSync(new URL('../asc-beta.mjs', import.meta.url), 'utf8');
const selectXcode = readFileSync(new URL('../select-xcode.sh', import.meta.url), 'utf8');
const [verify, testflight] = workflow.split('\n  testflight:\n');

test('verification stays comprehensive while hosted release is independent and fast', () => {
  assert.match(workflow, /Simulator UI and Dynamic Island smoke screenshots/);
  // Only a newer push to an ordinary branch replaces a run; main, release, tags and manual runs stand alone.
  assert.match(verify, /^concurrency:\n(?:  #.*\n)*  group: ios-\$\{\{ github\.event_name == 'push' && github\.ref_type == 'branch' && github\.ref_name != github\.event\.repository\.default_branch && github\.ref_name != 'release' && github\.ref \|\| github\.run_id \}\}\n  cancel-in-progress: true$/m);
  assert.equal(workflow.match(/cancel-in-progress: true/g).length, 1);
  assert.match(verify, /runs-on: xcode-27/);
  assert.match(testflight, /runs-on: xcode-27/);
  assert.match(testflight, /group: ios-testflight-release/);
  assert.match(testflight, /cancel-in-progress: false/);
  assert.doesNotMatch(testflight, /needs:/);
  assert.doesNotMatch(testflight, /IOS_RELEASE_RUNNER|Simulator|screenshots/);
  assert.match(testflight, /python3 ios\/scripts\/validate-ios\.py/);
  assert.match(testflight, /swift test --package-path ios\/Packages\/DuomuCore/);
  assert.match(testflight, /if: always\(\)/);
  assert.doesNotMatch(release, /\$\(install_profile/);
  assert.match(release, /printf -v "\$name_var" '%s' "\$profile_name"/);
  assert.doesNotMatch(release, /application-groups\.0|keychain-access-groups\.0/);
  assert.match(release, /widget-entitlements\.plist" keychain-access-groups:0 "\$APPLE_TEAM_ID\.\$IOS_BUNDLE_ID"/);
});

test('Xcode selection enforces current device and simulator SDK floors', () => {
  assert.match(selectXcode, /MINIMUM_XCODE="\$\{IOS_MIN_XCODE_VERSION:-27\.2\}"/);
  assert.match(selectXcode, /MINIMUM_SDK="\$\{IOS_MIN_SDK_VERSION:-27\.2\}"/);
  assert.match(selectXcode, /xcrun --sdk iphoneos --show-sdk-version/);
  assert.match(selectXcode, /xcrun --sdk iphonesimulator --show-sdk-version/);
  assert.match(selectXcode, /xcodebuild -showsdks/);
  assert.match(selectXcode, /\("iphonesimulator SDK", sys\.argv\[4\], sys\.argv\[5\]\)/);
  assert.match(selectXcode, /raise SystemExit\(f"\{label\} \{actual\} is below required \{minimum\}"\)/);
});

test('simulator smoke prefers iPhone 17 and skips the dual-display Duo fallback', () => {
  assert.match(workflow, /preferred = \("iPhone 17 Pro", "iPhone 17",/);
  assert.match(workflow, /if "iPhone" in name and "Duo" not in name:/);
});

test('manual releases require explicit version and support build override', () => {
  assert.match(workflow, /upload_testflight:[\s\S]*?type: boolean/);
  assert.match(workflow, /version:[\s\S]*?Marketing version for manual upload/);
  assert.match(workflow, /build_number:[\s\S]*?Optional build number override/);
  assert.match(release, /KNOWN_CLOUD_BUILD_MAXIMUM=2/);
  assert.match(release, /BUILD_NUMBER=\$\(date -u \+%s\)/);
  assert.match(release, /10#\$BUILD_NUMBER > KNOWN_CLOUD_BUILD_MAXIMUM/);
});

test('altool receives the app-specific password only through an environment reference', () => {
  assert.match(release, /-p '@env:APPLE_APP_SPECIFIC_PASSWORD'/);
  assert.doesNotMatch(release, /-p ["']?\$\{?APPLE_APP_SPECIFIC_PASSWORD/);
  assert.match(release, /App-specific password mode supports upload and internal-group automatic distribution only/);
});

test('external beta automation never calls formal App Store review endpoints', () => {
  assert.match(release, /--beta-groups/);
  assert.match(beta, /\/v1\/betaAppReviewSubmissions/);
  assert.match(beta, /\/v1\/buildBetaNotifications/);
  assert.match(beta, /\/v1\/buildBetaDetails\//);
  assert.doesNotMatch(beta, /\/v1\/appStoreVersions|\/v1\/reviewSubmissions/);
});
