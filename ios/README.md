# Duomu iOS Client

Native SwiftUI companion for self-hosted Duomu Hub, with ActivityKit Dynamic Island / Lock Screen Live Activities, interactive WidgetKit home & lock screen widgets, and APNs remote push + remote Live Activity (`push-to-start` & `pushTokenUpdates`).

## Architecture

- **Zero third-party dependencies**: Built 100% with Apple native frameworks (`SwiftUI`, `ActivityKit`, `WidgetKit`, `AppIntents`, `UserNotifications`, `AVFoundation`, `SafariServices`, `Security`, `Network`, `BackgroundTasks`).
- **`Packages/DuomuCore`**: Pure Swift package containing Hub REST/SSE client, APNs registration models, snapshot projection, 4-action decision verification (`CheckProtocol`), 7-minute freshness `LiveNoticePolicy`, Keychain storage (`ThisDeviceOnly`), App Group atomic JSON snapshot store, and deterministic offline `DemoHubClient`.
- **`Duomu/`**: Main iOS 17.0+ SwiftUI app target (QR scan + link + manual URL pairing, offline Demo Mode, Home dashboard aligned with Web & Android, native decision actions, session/task/delivery detail views, read-only Inbox/Computers/Timers overviews, Settings & iOS Self-Check Diagnostics).
- **`DuomuWidgets/`**: WidgetKit + ActivityKit extension target (Dynamic Island Compact/Minimal/Expanded, Lock Screen Live Activity with `context.isStale` 7-minute safety & privacy redaction, interactive one-tap "已看", and Small/Medium/Large/Lock Screen Mailbox widgets).

## Configuration for Your Own Apple Developer Team & TestFlight

Bundle ID, App Group, Keychain Access Group, and Apple Developer Team ID are parameterized in `Config/Base.xcconfig`:

1. Copy the local config template (git-ignored):
   ```bash
   cp ios/Config/Local.xcconfig.example ios/Config/Local.xcconfig
   ```
2. Edit `ios/Config/Local.xcconfig` with your real `DEVELOPMENT_TEAM` and `DUOMU_BUNDLE_ID` (default placeholder: `site.taoai.duomu`).
   - Widget Bundle ID (`$(DUOMU_BUNDLE_ID).widgets`), App Group (`group.$(DUOMU_BUNDLE_ID)`), Keychain group, `Info.plist`, and `.entitlements` all derive automatically from `DUOMU_BUNDLE_ID`.
3. In Apple Developer Portal, register:
   - App ID `<DUOMU_BUNDLE_ID>` with **App Groups** and **Push Notifications**
   - App ID `<DUOMU_BUNDLE_ID>.widgets` with **App Groups**
   - App Group `group.<DUOMU_BUNDLE_ID>` bound to both App IDs

## Build & Verify on macOS (Xcode 16+ / Xcode 26+)

You can open the pre-generated `ios/Duomu.xcodeproj` directly, or regenerate it from `ios/project.yml` with `xcodegen generate`.

```bash
cd ios

# 1. Run pure Swift unit tests
swift test --package-path Packages/DuomuCore

# 2. Verify iOS Simulator build (Main App + Widget/Live Activity Extension)
xcodebuild -project Duomu.xcodeproj \
  -scheme Duomu \
  -configuration Debug \
  -destination 'generic/platform=iOS Simulator' \
  CODE_SIGNING_ALLOWED=NO \
  build

# 3. Archive for TestFlight (after setting DEVELOPMENT_TEAM in Config/Local.xcconfig)
xcodebuild -project Duomu.xcodeproj \
  -scheme Duomu \
  -configuration Release \
  -destination 'generic/platform=iOS' \
  -archivePath build/Duomu.xcarchive \
  archive
```

## Hosted TestFlight releases

`.github/workflows/ios.yml` keeps verification and publication independent:

| Trigger | Result |
| --- | --- |
| Push to `main`, `ship/**` or `ci/**`, or PR, changing `ios/**` or the iOS workflow | Full `verify`: tests, simulator/device builds, and screenshots |
| `ios-vX.Y.Z` tag | Signed TestFlight release on `xcode-27`; no simulator wait |
| Manual run with `upload_testflight=false` | Full `verify` |
| Manual run with `upload_testflight=true` and `version=X.Y.Z` | Signed TestFlight release; optional `build_number` override |

Configure an `ios-release` environment. Common required Secrets are `APPLE_TEAM_ID`, `IOS_BUNDLE_ID`, `APPLE_CERT_P12_BASE64`, `APPLE_CERT_PASSWORD`, `APPLE_PROVISIONING_PROFILE_APP_BASE64`, and `APPLE_PROVISIONING_PROFILE_WIDGET_BASE64`. Missing or partial credentials fail the release; the workflow never reports a skipped upload as success.

Choose exactly one upload authentication mode:

| Mode | Configuration |
| --- | --- |
| Individual ASC API Key | `ASC_KEY_ID` + `ASC_PRIVATE_KEY_P8_BASE64`; leave `ASC_ISSUER_ID` empty |
| Team ASC API Key | The same key pair plus `ASC_ISSUER_ID` |
| Apple ID fallback | `APPLE_ID` + `APPLE_APP_SPECIFIC_PASSWORD`; used only when no `.p8` key pair is configured |

The API mode queries both Builds and Build Uploads, including failed and paginated records, then selects the maximum integer build number plus one. A manual override must exceed the observed maximum. The current known cloud build floor is 2, so a new build is never numbered below 3. Without API access, the default is the current Unix timestamp; a manual number must be greater than 2 but cannot detect uploads made outside this workflow. Releases are serialized to prevent in-repository number races.

Optional Variables:

- `IOS_XCODE_VERSION`: exact installed Xcode to select. By default, the job selects the newest installed Xcode and enforces Xcode, device iOS SDK, and simulator iOS SDK 27.2+.
- `IOS_MIN_XCODE_VERSION` and `IOS_MIN_SDK_VERSION`: override the default `27.2` floors.
- `ASC_BETA_GROUPS`: comma-separated external TestFlight group names. Only ASC API Key mode uses this setting.
- `ASC_BETA_WHAT_TO_TEST`: optional TestFlight release notes.
- `ASC_BETA_LOCALE`: release-note locale, default `en-US`.

With external groups configured, the uploader waits for the build to become `VALID`, resolves every group before making changes, synchronizes release notes, enables automatic tester notifications, and associates the build idempotently. It creates only a **Beta App Review** submission when required; it never submits the build for formal App Store review. A build awaiting Beta review is reported as pending, not as installable. App-specific password mode only uploads and retains internal-group automatic distribution.

The release job verifies both app and widget signatures, bundle metadata, production entitlements, embedded profiles, and arm64 dSYM UUIDs before upload. IPA, dSYMs, hashes, and non-secret result metadata are retained for seven days. Temporary keys, profiles, and the keychain are destroyed both on script exit and by an `if: always()` workflow step.

## Regenerating Assets & Project Files

- Regenerate 1024×1024 opaque sRGB B1 Paw App Icons (no alpha channel):
  ```bash
  python3 ios/scripts/generate-icons.py
  ```
- Regenerate `Duomu.xcodeproj` from source tree (or use `xcodegen generate`):
  ```bash
  python3 ios/scripts/generate-xcodeproj.py
  ```
- Run repository-side static & compliance checks (works on Linux & macOS):
  ```bash
  python3 ios/scripts/validate-ios.py
  ```
