//go:build darwin && arm64 && embedded_bundle

package assets

import _ "embed"

//go:embed staged/factory-package-nullperator.zip
var embeddedPackageZip []byte

//go:embed staged/esptool-macos-arm64
var embeddedEsptoolBin []byte
