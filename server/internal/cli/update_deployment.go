package cli

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/selfexec"
)

// DeploymentReleaseBase returns the release download root for a self-hosted
// deployment. Official cloud installs keep using the public GitHub release.
func DeploymentReleaseBase(appURL, serverURL string) string {
	for _, raw := range []string{appURL, serverURL} {
		base := strings.TrimRight(strings.TrimSpace(raw), "/")
		if base == "" {
			continue
		}
		parsed, err := url.Parse(base)
		if err != nil || parsed.Host == "" {
			continue
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if host == "api.multica.ai" || host == "multica.ai" {
			continue
		}
		return base + "/releases/latest/download"
	}
	return ""
}

// DeploymentAsset is the archive this machine should install from a deployment.
type DeploymentAsset struct {
	Version  string
	Name     string
	Checksum string
}

// FetchDeploymentAsset reads checksums.txt from a deployment release root and
// picks the archive for this OS and architecture.
func FetchDeploymentAsset(base string) (DeploymentAsset, error) {
	manifest, err := fetchURLBytes(strings.TrimRight(base, "/")+"/checksums.txt", DefaultUpdateDownloadTimeout)
	if err != nil {
		return DeploymentAsset{}, fmt.Errorf("download checksum manifest: %w", err)
	}
	return parseDeploymentAsset(manifest, runtime.GOOS, runtime.GOARCH)
}

func parseDeploymentAsset(manifest []byte, goos, goarch string) (DeploymentAsset, error) {
	suffix := fmt.Sprintf("-%s-%s.%s", goos, goarch, releaseArchiveExtension(goos))
	for _, line := range strings.Split(string(manifest), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		name := fields[1]
		if !strings.HasPrefix(name, "multica-cli-") || !strings.HasSuffix(name, suffix) {
			continue
		}
		version := strings.TrimSuffix(strings.TrimPrefix(name, "multica-cli-"), suffix)
		if version == "" {
			continue
		}
		return DeploymentAsset{Version: version, Name: name, Checksum: fields[0]}, nil
	}
	return DeploymentAsset{}, fmt.Errorf("no multica CLI build for %s/%s in deployment checksums", goos, goarch)
}

// DownloadDeploymentBinary downloads and verifies the deployment CLI archive.
func DownloadDeploymentBinary(base string, timeout time.Duration) (string, []byte, error) {
	asset, err := FetchDeploymentAsset(base)
	if err != nil {
		return "", nil, err
	}
	timeout = updateDownloadTimeoutOrDefault(timeout)
	archiveData, err := fetchURLBytes(strings.TrimRight(base, "/")+"/"+asset.Name, timeout)
	if err != nil {
		return "", nil, fmt.Errorf("download failed: %w", err)
	}
	if err := verifyAssetSHA256(archiveData, asset.Checksum, asset.Name); err != nil {
		return "", nil, fmt.Errorf("verify download: %w", err)
	}
	binaryName := "multica"
	if runtime.GOOS == "windows" {
		binaryName = "multica.exe"
	}
	var binaryData []byte
	if runtime.GOOS == "windows" {
		binaryData, err = extractBinaryFromZip(bytes.NewReader(archiveData), binaryName)
	} else {
		binaryData, err = extractBinaryFromTarGz(bytes.NewReader(archiveData), binaryName)
	}
	if err != nil {
		return "", nil, fmt.Errorf("extract binary: %w", err)
	}
	return asset.Version, binaryData, nil
}

// UpdateViaDeployment downloads the deployment archive, verifies it, and
// replaces the current executable.
func UpdateViaDeployment(base string, timeout time.Duration) (string, string, error) {
	version, binaryData, err := DownloadDeploymentBinary(base, timeout)
	if err != nil {
		return "", "", err
	}
	exePath, err := currentExecutablePath()
	if err != nil {
		return "", "", err
	}
	if err := InstallBinary(exePath, binaryData); err != nil {
		return "", "", err
	}
	return version, fmt.Sprintf("Downloaded deployment CLI and replaced %s", exePath), nil
}

func currentExecutablePath() (string, error) {
	exePath, err := selfexec.Resolve()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	exePath, err = filepath.EvalSymlinks(exePath)
	if err != nil {
		return "", fmt.Errorf("resolve symlink: %w", err)
	}
	return exePath, nil
}

func writeBinary(exePath string, binaryData []byte) error {
	dir := filepath.Dir(exePath)
	tmpFile, err := os.CreateTemp(dir, "multica-update-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(binaryData); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("write temp file: %w", err)
	}
	tmpFile.Close()
	info, err := os.Stat(exePath)
	if err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("stat original binary: %w", err)
	}
	if err := os.Chmod(tmpPath, info.Mode()); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := replaceBinary(tmpPath, exePath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("replace binary: %w", err)
	}
	return nil
}
