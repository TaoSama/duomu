#!/usr/bin/env bash
# Select an installed Xcode and enforce the real Xcode/iOS SDK release floor.
set -euo pipefail

MINIMUM_XCODE="${IOS_MIN_XCODE_VERSION:-27.2}"
MINIMUM_SDK="${IOS_MIN_SDK_VERSION:-27.2}"

SELECTED=$(python3 - <<'PY'
import glob
import os
import re
import sys

wanted = os.environ.get("IOS_XCODE_VERSION", "").strip()
apps = sorted(glob.glob("/Applications/Xcode*.app"))

def version_of(path):
    match = re.fullmatch(r"Xcode_(\d+(?:\.\d+)*)\.app", os.path.basename(path))
    return match.group(1) if match else None

def sort_key(version):
    return tuple(int(part) for part in version.split("."))

named = [(version_of(path), path) for path in apps if version_of(path)]
if wanted:
    matches = [path for version, path in named if version == wanted]
    if len(matches) != 1:
        print(f"Requested Xcode {wanted} was not found exactly once in /Applications", file=sys.stderr)
        raise SystemExit(1)
    print(matches[0])
elif named:
    print(max(named, key=lambda item: sort_key(item[0]))[1])
elif "/Applications/Xcode.app" in apps:
    print("/Applications/Xcode.app")
else:
    print("No Xcode installation found", file=sys.stderr)
    raise SystemExit(1)
PY
)

printf 'Selecting Xcode: %s\n' "$SELECTED"
sudo -n xcode-select -s "$SELECTED/Contents/Developer"

XCODE_DETAILS=$(xcodebuild -version)
SDK_VERSION=$(xcrun --sdk iphoneos --show-sdk-version)
SIMULATOR_SDK_VERSION=$(xcrun --sdk iphonesimulator --show-sdk-version)
printf 'Active toolchain: %s; iphoneos SDK %s; iphonesimulator SDK %s (minimum Xcode %s, SDK %s)\n' \
    "$XCODE_DETAILS" "$SDK_VERSION" "$SIMULATOR_SDK_VERSION" "$MINIMUM_XCODE" "$MINIMUM_SDK"
xcodebuild -showsdks

python3 - "$XCODE_DETAILS" "$MINIMUM_XCODE" "$SDK_VERSION" "$SIMULATOR_SDK_VERSION" "$MINIMUM_SDK" <<'PY'
import sys

def version(value):
    if not value or not all(part.isdigit() for part in value.split(".")):
        raise SystemExit(f"Invalid version: {value!r}")
    return tuple(int(part) for part in value.split("."))

def compare(actual, minimum):
    width = max(len(actual), len(minimum))
    return actual + (0,) * (width - len(actual)), minimum + (0,) * (width - len(minimum))

xcode_version = sys.argv[1].splitlines()[0].split()[1]
checks = [
    ("Xcode", xcode_version, sys.argv[2]),
    ("iphoneos SDK", sys.argv[3], sys.argv[5]),
    ("iphonesimulator SDK", sys.argv[4], sys.argv[5]),
]
for label, actual, minimum in checks:
    actual_version, minimum_version = compare(version(actual), version(minimum))
    if actual_version < minimum_version:
        raise SystemExit(f"{label} {actual} is below required {minimum}")
PY
