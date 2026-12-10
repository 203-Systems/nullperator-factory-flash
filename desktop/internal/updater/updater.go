// Package updater provides RSA-3072 signed remote firmware package and desktop software updates
// against https://factory.203.io/nullperator/release.json.
package updater

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed update_signing_public.xml
var embeddedPublicKeyXML []byte

const (
	DefaultFeedBase = "https://factory.203.io/nullperator/"
	MaxCatalogBytes = 256 * 1024
	MaxAssetBytes   = 192 * 1024 * 1024
)

type rsaKeyXML struct {
	Modulus  string `xml:"Modulus"`
	Exponent string `xml:"Exponent"`
}

func ParseRSAPublicKeyXML(raw []byte) (*rsa.PublicKey, error) {
	var parsed rsaKeyXML
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析公钥 XML 失败：%w", err)
	}
	modBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(parsed.Modulus))
	if err != nil {
		return nil, fmt.Errorf("公钥 Modulus 解码失败：%w", err)
	}
	expBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(parsed.Exponent))
	if err != nil {
		return nil, fmt.Errorf("公钥 Exponent 解码失败：%w", err)
	}
	n := new(big.Int).SetBytes(modBytes)
	e := int(new(big.Int).SetBytes(expBytes).Int64())
	if n.BitLen() < 2048 || e < 3 {
		return nil, errors.New("无效的 RSA 公钥参数")
	}
	return &rsa.PublicKey{N: n, E: e}, nil
}

type signedEnvelope struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

func VerifySignedCatalog(raw []byte, pub *rsa.PublicKey) ([]byte, error) {
	var env signedEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("更新目录 JSON 格式无效：%w", err)
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return nil, fmt.Errorf("更新目录 payload 解码失败：%w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil {
		return nil, fmt.Errorf("更新目录 signature 解码失败：%w", err)
	}
	digest := sha256.Sum256(payload)
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return nil, errors.New("更新目录 RSA-3072 签名校验失败")
	}
	return payload, nil
}

type AssetMeta struct {
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Version string `json:"version,omitempty"`
}

type DesktopCatalog struct {
	SHA256    string               `json:"sha256"`
	Size      int64                `json:"size"`
	Version   string               `json:"version"`
	MacOS     map[string]AssetMeta `json:"macos,omitempty"`
	Win32     *AssetMeta           `json:"win32,omitempty"`
	Platforms map[string]AssetMeta `json:"platforms,omitempty"`
}

func (d *DesktopCatalog) SelectPlatformAsset() (AssetMeta, string, bool) {
	if d == nil {
		return AssetMeta{}, "", false
	}
	if len(d.Platforms) > 0 {
		candidates := []string{runtime.GOOS + "-" + runtime.GOARCH}
		if runtime.GOOS == "darwin" {
			candidates = append([]string{"darwin-universal"}, candidates...)
		}
		for _, k := range candidates {
			if m, ok := d.Platforms[k]; ok && m.SHA256 != "" && m.Size > 0 {
				return m, ".zip", true
			}
		}
	}
	if runtime.GOOS == "darwin" {
		for _, k := range []string{"universal", runtime.GOARCH} {
			if m, ok := d.MacOS[k]; ok && m.SHA256 != "" && m.Size > 0 {
				return m, ".zip", true
			}
		}
	}
	if runtime.GOOS == "windows" {
		if runtime.GOARCH == "386" && d.Win32 != nil && d.Win32.SHA256 != "" {
			return *d.Win32, ".zip", true
		}
		if d.SHA256 != "" && d.Size > 0 {
			return AssetMeta{SHA256: d.SHA256, Size: d.Size, Version: d.Version}, ".zip", true
		}
	}
	return AssetMeta{}, "", false
}

type FirmwareCatalog struct {
	PackageRevision int    `json:"package_revision"`
	SelectedPackage bool   `json:"selected_package"`
	SHA256          string `json:"sha256"`
	Size            int64  `json:"size"`
	MinTool         string `json:"min_tool"`
}

type SignedCatalog struct {
	Schema   int              `json:"schema"`
	Board    string           `json:"board"`
	Desktop  *DesktopCatalog  `json:"desktop,omitempty"`
	Firmware *FirmwareCatalog `json:"firmware,omitempty"`
}

type Status struct {
	FeedURL       string `json:"feed_url"`
	SignedOK      bool   `json:"signed_ok"`
	Checking      bool   `json:"checking"`
	CurrentTool   string `json:"current_tool"`
	LatestTool    string `json:"latest_tool"`
	CurrentPkgRev int    `json:"current_pkg_rev"`
	LatestPkgRev  int    `json:"latest_pkg_rev"`
	CanUpdatePkg  bool   `json:"can_update_pkg"`
	CanUpdateTool bool   `json:"can_update_tool"`
	StatusMessage string `json:"status_message"`
	LastChecked   string `json:"last_checked"`
}

type Client struct {
	pub        *rsa.PublicKey
	feedBase   string
	cacheDir   string
	currentVer string

	mu      sync.Mutex
	status  Status
	pending *SignedCatalog
}

func New(cacheDir, currentVersion string) (*Client, error) {
	pub, err := ParseRSAPublicKeyXML(embeddedPublicKeyXML)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return nil, err
	}
	return &Client{
		pub:        pub,
		feedBase:   DefaultFeedBase,
		cacheDir:   cacheDir,
		currentVer: currentVersion,
		status: Status{
			FeedURL:       DefaultFeedBase + "release.json",
			CurrentTool:   currentVersion,
			LatestTool:    "—",
			CurrentPkgRev: 1,
		},
	}, nil
}

func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

func httpClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
	}
}

func (c *Client) Check(ctx context.Context) (Status, error) {
	c.mu.Lock()
	c.status.Checking = true
	c.mu.Unlock()

	cat, err := c.fetchCatalog(ctx, c.feedBase+"release.json")

	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Checking = false
	c.status.LastChecked = time.Now().Format("15:04:05")
	if err != nil {
		c.status.StatusMessage = err.Error()
		return c.status, err
	}
	c.pending = cat
	c.status.SignedOK = true
	if cat.Desktop != nil && cat.Desktop.Version != "" {
		c.status.LatestTool = cat.Desktop.Version
		c.status.CanUpdateTool = CompareSemver(cat.Desktop.Version, c.currentVer) > 0
	}
	if cat.Firmware != nil {
		c.status.LatestPkgRev = cat.Firmware.PackageRevision
		c.status.CanUpdatePkg = cat.Firmware.SelectedPackage && cat.Firmware.PackageRevision > c.status.CurrentPkgRev
	}
	if c.status.CanUpdatePkg || c.status.CanUpdateTool {
		c.status.StatusMessage = "发现已签名的线上新版本，可一键下载更新。"
	} else {
		c.status.StatusMessage = "已通过 RSA-3072 验签，当前已是最新版本。"
	}
	return c.status, nil
}

func (c *Client) DownloadFirmwarePackage(ctx context.Context) (string, int, error) {
	c.mu.Lock()
	cat := c.pending
	c.mu.Unlock()
	if cat == nil || cat.Firmware == nil {
		return "", 0, errors.New("请先点击「重新检查」获取线上签名目录")
	}
	zipPath, err := c.downloadAsset(ctx, cat.Firmware.SHA256, ".zip", cat.Firmware.Size)
	if err != nil {
		return "", 0, err
	}
	c.mu.Lock()
	c.status.CurrentPkgRev = cat.Firmware.PackageRevision
	c.status.CanUpdatePkg = false
	c.status.StatusMessage = fmt.Sprintf("已下载并验签固件包 R%d。", cat.Firmware.PackageRevision)
	c.mu.Unlock()
	return zipPath, cat.Firmware.PackageRevision, nil
}

func (c *Client) DownloadDesktop(ctx context.Context) (string, string, error) {
	c.mu.Lock()
	cat := c.pending
	c.mu.Unlock()
	if cat == nil || cat.Desktop == nil {
		return "", "", errors.New("线上暂未发布桌面新版")
	}
	asset, ext, ok := cat.Desktop.SelectPlatformAsset()
	if !ok {
		return "", "", fmt.Errorf("未找到适用于 %s/%s 的桌面更新包", runtime.GOOS, runtime.GOARCH)
	}
	p, err := c.downloadAsset(ctx, asset.SHA256, ext, asset.Size)
	if err != nil {
		return "", "", err
	}
	c.mu.Lock()
	c.status.StatusMessage = fmt.Sprintf("已下载并校验新版 %s，保存于 %s", cat.Desktop.Version, p)
	c.mu.Unlock()
	return p, cat.Desktop.Version, nil
}

func (c *Client) fetchCatalog(ctx context.Context, rawURL string) (*SignedCatalog, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("无效的 HTTPS 地址：%s", rawURL)
	}
	hc := httpClient(20 * time.Second)
	var resp *http.Response
	for attempt := 0; attempt < 2; attempt++ {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if rerr != nil {
			return nil, rerr
		}
		req.Header.Set("User-Agent", "NullPeratorFactoryTool/"+c.currentVer)
		req.Header.Set("Cache-Control", "no-cache")
		resp, err = hc.Do(req)
		if err == nil {
			break
		}
		if ctx.Err() != nil || attempt == 1 {
			return nil, fmt.Errorf("无法连接更新服务器 %s：%w", u.Host, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("更新服务器返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxCatalogBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxCatalogBytes {
		return nil, errors.New("更新目录体积超限")
	}
	payload, err := VerifySignedCatalog(raw, c.pub)
	if err != nil {
		return nil, err
	}
	var cat SignedCatalog
	if err := json.Unmarshal(payload, &cat); err != nil {
		return nil, fmt.Errorf("解析更新目录失败：%w", err)
	}
	return &cat, nil
}

func (c *Client) downloadAsset(ctx context.Context, expectedSHA, ext string, expectedSize int64) (string, error) {
	expectedSHA = strings.ToLower(strings.TrimSpace(expectedSHA))
	if len(expectedSHA) != 64 || expectedSize <= 0 || expectedSize > MaxAssetBytes {
		return "", errors.New("发布资产的 SHA-256 或大小无效")
	}
	name := expectedSHA + ext
	dst := filepath.Join(c.cacheDir, name)
	if verifySHA256(dst, expectedSHA, expectedSize) == nil {
		return dst, nil
	}
	hc := httpClient(180 * time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.feedBase, "/")+"/assets/"+name, nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载更新资产失败：HTTP %d", resp.StatusCode)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, expectedSize+1))
	_ = f.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if n != expectedSize || got != expectedSHA {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("资产校验失败（size=%d/%d sha=%s）", n, expectedSize, got[:12])
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

func verifySHA256(path, expectedSHA string, expectedSize int64) error {
	st, err := os.Stat(path)
	if err != nil || st.Size() != expectedSize {
		return os.ErrNotExist
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != expectedSHA {
		return errors.New("sha mismatch")
	}
	return nil
}

func CompareSemver(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(strings.TrimSpace(a), "v"), ".")
	pb := strings.Split(strings.TrimPrefix(strings.TrimSpace(b), "v"), ".")
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		va, vb := 0, 0
		if i < len(pa) {
			va, _ = strconv.Atoi(strings.SplitN(pa[i], "-", 2)[0])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(strings.SplitN(pb[i], "-", 2)[0])
		}
		if va != vb {
			if va > vb {
				return 1
			}
			return -1
		}
	}
	return 0
}
