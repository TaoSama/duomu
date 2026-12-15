// Duomu (collie CLI) — a quiet web console and super-agent for coding agents in herdr.
package main

import (
	_ "embed"

	"github.com/TaoSama/duomu/internal/duomu"
)

//go:embed LICENSE
var licenseText string

//go:embed docs/privacy/index.html
var privacyHTML []byte

//go:embed docs/support/index.html
var supportHTML []byte

// version is set at release time (-ldflags "-X main.version=v0.1.0").
var version = "dev"

func main() {
	duomu.SetLicense(licenseText)
	duomu.SetPublicPages(privacyHTML, supportHTML)
	duomu.Main(version)
}
