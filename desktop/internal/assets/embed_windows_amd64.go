//go:build windows && amd64 && embedded_bundle

package assets

import _ "embed"

//go:embed staged/factory-package-nullperator.zip
var embeddedPackageZip []byte

//go:embed staged/esptool-windows-amd64.exe
var embeddedEsptoolBin []byte
