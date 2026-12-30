#!/bin/sh
# Compile everything the module and its tests import from elsewhere, into the Go
# build cache. The module's own packages change with every commit and are left out.
set -eu
cd "$(dirname "$0")/.."
packages=$(go list -deps -test -f '{{if not (or .ForTest (and .Module .Module.Main))}}{{.ImportPath}}{{end}}' ./...)
# Test binaries are listed as PACKAGE.test and belong to the module.
printf '%s\n' "$packages" | sed '/\.test$/d' | sort -u | xargs go build
