// Package assets resolves the factory-package-nullperator.zip and standalone esptool binary
// from embedded payload (single-file Windows .exe), macOS .app/Contents/Resources, or local files.
package assets

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"nullperator-factory-tool/internal/pkgbundle"
)

type Resolved struct {
	Package     *pkgbundle.FactoryPackage
	EsptoolPath string
	TempDir     string
}

func (r *Resolved) Close() {
	if r.Package != nil {
		_ = r.Package.Close()
	}
	if r.TempDir != "" {
		_ = os.RemoveAll(r.TempDir)
	}
}

func Resolve(packageOverride, esptoolOverride string) (*Resolved, error) {
	exePath, _ := os.Executable()
	exeDir := filepath.Dir(exePath)
	// macOS .app bundle: <App>.app/Contents/MacOS/<bin> -> <App>.app/Contents/Resources/
	macResDir := filepath.Clean(filepath.Join(exeDir, "..", "Resources"))

	var tmpDir string
	ensureTmp := func() (string, error) {
		if tmpDir != "" {
			return tmpDir, nil
		}
		d, err := os.MkdirTemp("", "nullperator-tools-*")
		if err != nil {
			return "", err
		}
		tmpDir = d
		return tmpDir, nil
	}

	cleanup := true
	defer func() {
		if cleanup && tmpDir != "" {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	// 1. Load & SHA-256 verify factory package ZIP.
	var pkg *pkgbundle.FactoryPackage
	var err error
	if packageOverride != "" {
		pkg, err = pkgbundle.LoadFromFile(packageOverride)
	} else if len(embeddedPackageZip) > 0 {
		pkg, err = pkgbundle.LoadFromBytes(embeddedPackageZip, "embedded:factory-package-nullperator.zip")
	} else {
		candidates := []string{
			filepath.Join(macResDir, "factory-package-nullperator.zip"),
			filepath.Join(exeDir, "factory-package-nullperator.zip"),
			filepath.Join(exeDir, "release", "packages", "factory-package-nullperator.zip"),
			"release/packages/factory-package-nullperator.zip",
		}
		found := ""
		for _, c := range candidates {
			if st, statErr := os.Stat(c); statErr == nil && !st.IsDir() {
				found = c
				break
			}
		}
		if found == "" {
			return nil, fmt.Errorf("未找到出厂固件包 factory-package-nullperator.zip（可通过 --package 指定）")
		}
		pkg, err = pkgbundle.LoadFromFile(found)
	}
	if err != nil {
		return nil, err
	}

	// 2. Locate or extract standalone esptool binary (cached by SHA-256 so Windows Defender scans only once).
	esptoolPath := esptoolOverride
	if esptoolPath == "" && len(embeddedEsptoolBin) > 0 {
		h1 := sha256.Sum256(embeddedEsptoolBin)
		expectedHex := hex.EncodeToString(h1[:])
		name := "esptool"
		if runtime.GOOS == "windows" {
			name = "esptool.exe"
		}
		cacheDir := filepath.Join(os.TempDir(), "nullperator-esptool-"+expectedHex[:12])
		dest := filepath.Join(cacheDir, name)
		reusable := false
		if existing, rerr := os.ReadFile(dest); rerr == nil && len(existing) == len(embeddedEsptoolBin) {
			eh := sha256.Sum256(existing)
			if hex.EncodeToString(eh[:]) == expectedHex {
				reusable = true
			}
		}
		if !reusable {
			if mkErr := os.MkdirAll(cacheDir, 0o755); mkErr != nil {
				d, derr := ensureTmp()
				if derr != nil {
					_ = pkg.Close()
					return nil, derr
				}
				dest = filepath.Join(d, name)
			}
			tmpDest := dest + fmt.Sprintf(".tmp.%d", os.Getpid())
			if err := os.WriteFile(tmpDest, embeddedEsptoolBin, 0o755); err != nil {
				_ = pkg.Close()
				return nil, fmt.Errorf("extract embedded esptool: %w", err)
			}
			if err := os.Rename(tmpDest, dest); err != nil {
				_ = os.Remove(tmpDest)
				// Another process may have extracted it simultaneously; verify dest before failing.
				if existing, rerr := os.ReadFile(dest); rerr != nil {
					_ = pkg.Close()
					return nil, fmt.Errorf("place embedded esptool: %w", err)
				} else {
					eh := sha256.Sum256(existing)
					if hex.EncodeToString(eh[:]) != expectedHex {
						_ = pkg.Close()
						return nil, fmt.Errorf("extracted esptool integrity check failed")
					}
				}
			}
			written, _ := os.ReadFile(dest)
			h2 := sha256.Sum256(written)
			if hex.EncodeToString(h2[:]) != expectedHex {
				_ = pkg.Close()
				return nil, fmt.Errorf("extracted esptool integrity check failed")
			}
		}
		esptoolPath = dest
	}
	if esptoolPath == "" {
		archBin := fmt.Sprintf("esptool-%s", runtime.GOARCH)
		if runtime.GOOS == "windows" {
			archBin = "esptool.exe"
		}
		candidates := []string{
			filepath.Join(macResDir, archBin),
			filepath.Join(macResDir, "esptool"),
			filepath.Join(exeDir, archBin),
			filepath.Join(exeDir, "esptool.exe"),
			filepath.Join(exeDir, "esptool"),
		}
		for _, c := range candidates {
			if st, statErr := os.Stat(c); statErr == nil && !st.IsDir() {
				esptoolPath = c
				break
			}
		}
	}
	if esptoolPath == "" {
		_ = pkg.Close()
		return nil, fmt.Errorf("未找到内置或同目录 esptool 可执行文件（可通过 --esptool 指定）")
	}

	cleanup = false
	return &Resolved{
		Package:     pkg,
		EsptoolPath: esptoolPath,
		TempDir:     tmpDir,
	}, nil
}
