package localstate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/monshunter/onecat/internal/config"
)

func TestForHomeUsesOneCatRoot(t *testing.T) {
	home := "/Users/test"
	paths := ForHome(home, "edge-a")
	if paths.Root != filepath.Join(home, ".onecat") {
		t.Fatalf("Root = %q", paths.Root)
	}
	if paths.SSHPrivateKey != filepath.Join(home, ".onecat", ".ssh", "edge-a", "id_ed25519") {
		t.Fatalf("SSHPrivateKey = %q", paths.SSHPrivateKey)
	}
	if !strings.HasPrefix(paths.ReconcileLog, paths.Root+string(filepath.Separator)) {
		t.Fatalf("ReconcileLog = %q, want under %q", paths.ReconcileLog, paths.Root)
	}
}

func TestResolveManagedIdentityFiles(t *testing.T) {
	home := t.TempDir()
	paths := ForHome(home, "edge-a")
	if err := paths.EnsureDirectories(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.SSHPrivateKey, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.SSHPublicKey, []byte("public"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := &config.Manifest{Version: 1, Gateways: map[string]config.Gateway{
		"edge-a": {SSH: config.SSH{Bootstrap: &config.SSHBootstrap{PasswordEnv: "ONECAT_PASSWORD"}}},
	}, Routes: map[string]config.Route{}}
	if err := ResolveManagedIdentityFiles(home, manifest); err != nil {
		t.Fatal(err)
	}
	if got := manifest.Gateways["edge-a"].SSH.ManagedIdentityFile; got != paths.SSHPrivateKey {
		t.Fatalf("ManagedIdentityFile = %q", got)
	}
}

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
