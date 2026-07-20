package localstate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/monshunter/onecat/internal/config"
)

func TestAtomicWriteRejectsSymlink(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target")
	if err := os.WriteFile(target, []byte("owner"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWrite(link, []byte("replacement"), 0o600); err == nil {
		t.Fatal("AtomicWrite() replaced a symlink")
	}
	content, err := os.ReadFile(target)
	if err != nil || string(content) != "owner" {
		t.Fatalf("target changed: content=%q err=%v", content, err)
	}
}

func TestLoadManagedManifestsCombinesGatewayRouteSets(t *testing.T) {
	home := t.TempDir()
	for gatewayID, domain := range map[string]string{"edge-a": "a.example.com", "edge-b": "b.example.com"} {
		paths := ForHome(home, gatewayID)
		if err := paths.EnsureDirectories(); err != nil {
			t.Fatal(err)
		}
		manifest := &config.Manifest{
			Version: config.CurrentVersion,
			Gateways: map[string]config.Gateway{gatewayID: {
				SSH: config.SSH{Host: "8.210.253.206", Port: 22, User: "root"}, Control: config.Control{Port: 7000},
				Public: config.Public{IPv4: "8.210.253.206"}, Platform: "debian-systemd",
			}},
			Routes: map[string]config.Route{"web-" + gatewayID: {
				Gateway: gatewayID, Domains: []string{domain}, Origin: config.Origin{Host: "127.0.0.1", Port: 8080},
				Health: config.Health{Path: "/", SuccessStatuses: []int{200}},
			}},
		}
		data, err := manifest.MarshalGateway(gatewayID)
		if err != nil {
			t.Fatal(err)
		}
		if err := AtomicWrite(paths.ManagedManifest, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	manifest, err := LoadManagedManifests(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Gateways) != 2 || len(manifest.Routes) != 2 {
		t.Fatalf("unexpected managed state: %#v", manifest)
	}
}

func TestAcquireLockExcludesConcurrentOwner(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "lock")
	release, err := AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("AcquireLock() error = %v", err)
	}
	defer release()
	if _, err := AcquireLock(lockPath); err == nil {
		t.Fatal("second AcquireLock() unexpectedly succeeded")
	}
}
