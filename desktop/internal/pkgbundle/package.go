// Package pkgbundle loads and cryptographically verifies the 7-image NullPerator factory bundle ZIP.
package pkgbundle

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type ImageSpec struct {
	Offset uint32
	File   string
	Path   string
	Size   int64
	SHA256 string
}

type ReleaseInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Code    string `json:"code,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Size    int64  `json:"size,omitempty"`
	USBVid  int    `json:"usb_vid,omitempty"`
	USBPid  int    `json:"usb_pid,omitempty"`
}

type ManifestImage struct {
	Offset string `json:"offset"`
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	Chip            string          `json:"chip"`
	Protocol        string          `json:"protocol"`
	SerialPrefix    string          `json:"serial_prefix"`
	Product         string          `json:"product"`
	Board           string          `json:"board"`
	Hardware        string          `json:"hardware"`
	Firmware        string          `json:"firmware"`
	Layout          string          `json:"layout"`
	PackageRevision int             `json:"package_revision"`
	FlashSize       int64           `json:"flash_size"`
	FinishKeys      []string        `json:"finish_keys"`
	Tests           []string        `json:"tests"`
	LauncherVersion string          `json:"launcher_version"`
	LauncherRelease ReleaseInfo     `json:"launcher_release"`
	ProductRelease  ReleaseInfo     `json:"product_release"`
	Images          []ManifestImage `json:"images"`
}

type FactoryPackage struct {
	SourcePath  string
	ExtractDir  string
	Manifest    Manifest
	Images      []ImageSpec
	PackageHash string
}

// LoadFromFile loads and verifies a factory-package-nullperator.zip on disk.
func LoadFromFile(zipPath string) (*FactoryPackage, error) {
	raw, err := os.ReadFile(zipPath)
	if err != nil {
		return nil, fmt.Errorf("read package %s: %w", zipPath, err)
	}
	return LoadFromBytes(raw, zipPath)
}

// LoadFromBytes extracts and SHA-256 verifies a factory package ZIP into a managed temp dir.
func LoadFromBytes(raw []byte, label string) (*FactoryPackage, error) {
	sum := sha256.Sum256(raw)
	pkgHash := hex.EncodeToString(sum[:])

	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("open zip %s: %w", label, err)
	}

	tmpDir, err := os.MkdirTemp("", "nullperator-pkg-*")
	if err != nil {
		return nil, fmt.Errorf("create extract temp dir: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	var manifestBytes []byte
	extracted := map[string]string{}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := filepath.Clean(f.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) || strings.ContainsRune(clean, filepath.Separator) {
			return nil, fmt.Errorf("unsafe archive path %q", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %s: %w", f.Name, err)
		}
		data, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read zip entry %s: %w", f.Name, readErr)
		}

		if clean == "manifest.json" {
			manifestBytes = data
		}
		dest := filepath.Join(tmpDir, clean)
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			return nil, fmt.Errorf("write extracted %s: %w", clean, err)
		}
		extracted[clean] = dest
	}

	if len(manifestBytes) == 0 {
		return nil, fmt.Errorf("manifest.json missing in package %s", label)
	}
	var m Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return nil, fmt.Errorf("parse manifest.json: %w", err)
	}
	if m.Chip != "esp32s3" {
		return nil, fmt.Errorf("unsupported chip %q (expected esp32s3)", m.Chip)
	}
	if m.Board != "nullperator" {
		return nil, fmt.Errorf("unsupported board %q (expected nullperator)", m.Board)
	}
	if m.SerialPrefix == "" {
		m.SerialPrefix = "NPFT "
	}
	if len(m.Images) == 0 {
		return nil, fmt.Errorf("manifest contains no images")
	}

	specs := make([]ImageSpec, 0, len(m.Images))
	for _, img := range m.Images {
		dest, ok := extracted[img.File]
		if !ok {
			return nil, fmt.Errorf("image %q declared in manifest not found in zip", img.File)
		}
		data, err := os.ReadFile(dest)
		if err != nil {
			return nil, fmt.Errorf("read image %s: %w", img.File, err)
		}
		h := sha256.Sum256(data)
		actualHash := hex.EncodeToString(h[:])
		if !strings.EqualFold(actualHash, img.SHA256) {
			return nil, fmt.Errorf("SHA-256 mismatch for %s: got %s, expected %s", img.File, actualHash, img.SHA256)
		}
		if img.Size > 0 && int64(len(data)) != img.Size {
			return nil, fmt.Errorf("size mismatch for %s: got %d, expected %d", img.File, len(data), img.Size)
		}
		off, err := parseOffset(img.Offset)
		if err != nil {
			return nil, fmt.Errorf("invalid offset %q for %s: %w", img.Offset, img.File, err)
		}
		specs = append(specs, ImageSpec{
			Offset: off,
			File:   img.File,
			Path:   dest,
			Size:   int64(len(data)),
			SHA256: strings.ToLower(img.SHA256),
		})
	}

	cleanup = false
	return &FactoryPackage{
		SourcePath:  label,
		ExtractDir:  tmpDir,
		Manifest:    m,
		Images:      specs,
		PackageHash: pkgHash,
	}, nil
}

func (p *FactoryPackage) ProductUSBVid() int {
	if p.Manifest.ProductRelease.USBVid > 0 {
		return p.Manifest.ProductRelease.USBVid
	}
	return 0x0203
}

func (p *FactoryPackage) ProductUSBPid() int {
	if p.Manifest.ProductRelease.USBPid > 0 {
		return p.Manifest.ProductRelease.USBPid
	}
	return 0x2040
}

func (p *FactoryPackage) Close() error {
	if p.ExtractDir == "" {
		return nil
	}
	dir := p.ExtractDir
	p.ExtractDir = ""
	return os.RemoveAll(dir)
}

func parseOffset(raw string) (uint32, error) {
	v, err := strconv.ParseUint(strings.TrimSpace(raw), 0, 32)
	if err != nil {
		return 0, err
	}
	return uint32(v), nil
}
