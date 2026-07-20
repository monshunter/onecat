package release

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const maxArchiveSize = 256 << 20

type Asset struct {
	Product       string
	Version       string
	OS            string
	Arch          string
	URL           string
	SHA256        string
	ArchiveMember string
}

var assets = map[string]Asset{
	"caddy/linux/amd64": {
		Product:       "caddy",
		Version:       "2.11.3",
		OS:            "linux",
		Arch:          "amd64",
		URL:           "https://github.com/caddyserver/caddy/releases/download/v2.11.3/caddy_2.11.3_linux_amd64.tar.gz",
		SHA256:        "3894577b14657feab3624d782f64175050211e52a228a6f57b4f24f4b0d970f3",
		ArchiveMember: "caddy",
	},
	"frpc/darwin/arm64": {
		Product:       "frpc",
		Version:       "0.70.0",
		OS:            "darwin",
		Arch:          "arm64",
		URL:           "https://github.com/fatedier/frp/releases/download/v0.70.0/frp_0.70.0_darwin_arm64.tar.gz",
		SHA256:        "bb9cc92548cf7f304722beb244dc8a9b1fd3139e508309c8de6b780e2a166eba",
		ArchiveMember: "frp_0.70.0_darwin_arm64/frpc",
	},
	"frps/linux/amd64": {
		Product:       "frps",
		Version:       "0.70.0",
		OS:            "linux",
		Arch:          "amd64",
		URL:           "https://github.com/fatedier/frp/releases/download/v0.70.0/frp_0.70.0_linux_amd64.tar.gz",
		SHA256:        "281cb31e6b915113179c6ebb65b5977a5d9d7fb96f9a70867be83dee3b657721",
		ArchiveMember: "frp_0.70.0_linux_amd64/frps",
	},
}

func Lookup(product, operatingSystem, architecture string) (Asset, error) {
	asset, ok := assets[product+"/"+operatingSystem+"/"+architecture]
	if !ok {
		return Asset{}, fmt.Errorf("unsupported release target %s/%s/%s", product, operatingSystem, architecture)
	}
	return asset, nil
}

func (a Asset) Materialize(ctx context.Context, cacheDirectory, destination string) error {
	if err := os.MkdirAll(cacheDirectory, 0o755); err != nil {
		return fmt.Errorf("create release cache: %w", err)
	}
	archivePath := filepath.Join(cacheDirectory, a.Product+"-"+a.Version+"-"+a.OS+"-"+a.Arch+".tar.gz")
	if err := a.ensureArchive(ctx, archivePath); err != nil {
		return err
	}
	if err := extractMember(archivePath, a.ArchiveMember, destination); err != nil {
		return fmt.Errorf("extract %s %s: %w", a.Product, a.Version, err)
	}
	return nil
}

func (a Asset) ensureArchive(ctx context.Context, archivePath string) error {
	if _, err := os.Stat(archivePath); err == nil {
		if err := verifyFile(archivePath, a.SHA256); err == nil {
			return nil
		}
		return fmt.Errorf("cached release checksum mismatch: %s", archivePath)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect release cache: %w", err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return fmt.Errorf("create release request: %w", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("download %s %s: %w", a.Product, a.Version, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s %s: HTTP %d", a.Product, a.Version, response.StatusCode)
	}

	temporary, err := os.CreateTemp(filepath.Dir(archivePath), ".onecat-download-*")
	if err != nil {
		return fmt.Errorf("create release temporary file: %w", err)
	}
	temporaryPath := temporary.Name()
	keep := false
	defer func() {
		temporary.Close()
		if !keep {
			_ = os.Remove(temporaryPath)
		}
	}()

	written, err := io.Copy(temporary, io.LimitReader(response.Body, maxArchiveSize+1))
	if err != nil {
		return fmt.Errorf("write release archive: %w", err)
	}
	if written > maxArchiveSize {
		return fmt.Errorf("release archive exceeds %d bytes", maxArchiveSize)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync release archive: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close release archive: %w", err)
	}
	if err := verifyFile(temporaryPath, a.SHA256); err != nil {
		return fmt.Errorf("verify downloaded release: %w", err)
	}
	if err := os.Rename(temporaryPath, archivePath); err != nil {
		return fmt.Errorf("publish release archive: %w", err)
	}
	keep = true
	return nil
}

func extractMember(archivePath, member, destination string) error {
	archive, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer archive.Close()
	gzipReader, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gzipReader.Close()
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".onecat-binary-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	keep := false
	defer func() {
		temporary.Close()
		if !keep {
			_ = os.Remove(temporaryPath)
		}
	}()

	tarReader := tar.NewReader(gzipReader)
	found := false
	for {
		header, readErr := tarReader.Next()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
		if strings.TrimPrefix(header.Name, "./") != member {
			continue
		}
		if !header.FileInfo().Mode().IsRegular() {
			return fmt.Errorf("archive member %q is not a regular file", member)
		}
		if _, err := io.Copy(temporary, io.LimitReader(tarReader, header.Size)); err != nil {
			return err
		}
		found = true
		break
	}
	if !found {
		return fmt.Errorf("archive member %q not found", member)
	}
	if err := temporary.Chmod(0o755); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return err
	}
	keep = true
	return nil
}

func verifyFile(filePath, expected string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != expected {
		return fmt.Errorf("SHA-256 is %s, expected %s", actual, expected)
	}
	return nil
}
