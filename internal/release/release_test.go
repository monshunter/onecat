package release

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestLookupPinsSupportedAssets(t *testing.T) {
	tests := []struct {
		product string
		os      string
		arch    string
		version string
	}{
		{"caddy", "linux", "amd64", "2.11.3"},
		{"frps", "linux", "amd64", "0.70.0"},
		{"frpc", "darwin", "arm64", "0.70.0"},
	}
	for _, test := range tests {
		asset, err := Lookup(test.product, test.os, test.arch)
		if err != nil {
			t.Fatalf("Lookup(%s) error = %v", test.product, err)
		}
		if asset.Version != test.version || len(asset.SHA256) != 64 || asset.URL == "" {
			t.Fatalf("invalid pinned asset: %#v", asset)
		}
	}
	if _, err := Lookup("frpc", "darwin", "386"); err == nil {
		t.Fatal("Lookup() accepted an unsupported target")
	}
}

func TestExtractMemberSelectsExactRegularFile(t *testing.T) {
	directory := t.TempDir()
	archivePath := filepath.Join(directory, "asset.tar.gz")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	for name, content := range map[string]string{"other": "ignore", "release/frpc": "expected"} {
		if err := tarWriter.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tarWriter.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(directory, "frpc")
	if err := extractMember(archivePath, "release/frpc", destination); err != nil {
		t.Fatalf("extractMember() error = %v", err)
	}
	content, err := os.ReadFile(destination)
	if err != nil || string(content) != "expected" {
		t.Fatalf("destination content = %q, err=%v", content, err)
	}
	info, err := os.Stat(destination)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("destination mode = %v, err=%v", info.Mode(), err)
	}
}
