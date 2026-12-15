// Package extensions holds Duomu's extensions, one directory each, and the
// built-in catalog: every directory's duomu-extension.json (README.md).
package extensions

import "embed"

// Manifests is every extension's duomu-extension.json, with the icon it
// names.
//
//go:embed */duomu-extension.json */icon.svg */icon.png
var Manifests embed.FS

// Bundled is the files a packaged extension carries in Duomu itself, its
// pkg/ directory: installed next to the ones its source pins.
//
//go:embed */pkg
var Bundled embed.FS
