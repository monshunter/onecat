package apply

import (
	"os"
	"testing"

	"github.com/monshunter/onecat/internal/localstate"
)

func TestRemoveLocalGatewayStateRetainsIdentityUnlessPurged(t *testing.T) {
	home := t.TempDir()
	paths := localstate.ForHome(home, "edge-a")
	if err := paths.EnsureDirectories(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		paths.FRPCConfig,
		paths.CACertificate,
		paths.Token,
		paths.ManagedManifest,
		paths.Provenance,
		paths.LaunchAgent,
		paths.ReconcileAgent,
		paths.StdoutLog,
		paths.SSHPrivateKey,
		paths.SSHPublicKey,
	} {
		if err := localstate.AtomicWrite(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := removeLocalGatewayState("edge-a", paths, false); err != nil {
		t.Fatal(err)
	}
	assertPathExists(t, paths.CACertificate, true)
	assertPathExists(t, paths.Token, true)
	assertPathExists(t, paths.SSHPrivateKey, true)
	for _, path := range []string{paths.FRPCConfig, paths.ManagedManifest, paths.Provenance, paths.LaunchAgent, paths.ReconcileAgent} {
		assertPathExists(t, path, false)
	}

	if err := removeLocalGatewayState("edge-a", paths, true); err != nil {
		t.Fatal(err)
	}
	assertPathExists(t, paths.Gateway, false)
	assertPathExists(t, paths.Secrets, false)
	assertPathExists(t, paths.SSHDirectory, false)
	assertPathExists(t, paths.StdoutLog, false)
}

func assertPathExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Lstat(path)
	if want && err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
	if !want && !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent: %v", path, err)
	}
}
