package pki

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/monshunter/onecat/internal/localstate"
)

func TestEnsureCreatesReusesAndRotatesGatewayIdentity(t *testing.T) {
	paths := localstate.ForHome(t.TempDir(), "edge-a")
	if err := paths.EnsureDirectories(); err != nil {
		t.Fatalf("EnsureDirectories() error = %v", err)
	}
	now := time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC)
	first, err := Ensure(paths, "edge-a", "edge-a.gateway.onecat.internal", now)
	if err != nil {
		t.Fatalf("Ensure() first error = %v", err)
	}
	if !first.Rotated {
		t.Fatal("first Ensure() did not create a server identity")
	}
	second, err := Ensure(paths, "edge-a", "edge-a.gateway.onecat.internal", now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("Ensure() second error = %v", err)
	}
	if second.Rotated || !bytes.Equal(first.ServerCertificate, second.ServerCertificate) || !bytes.Equal(first.CACertificate, second.CACertificate) {
		t.Fatal("ordinary Ensure() changed the gateway identity")
	}
	third, err := Ensure(paths, "edge-a", "edge-a.gateway.onecat.internal", now.Add(61*24*time.Hour))
	if err != nil {
		t.Fatalf("Ensure() rotation error = %v", err)
	}
	if !third.Rotated || bytes.Equal(second.ServerCertificate, third.ServerCertificate) || !bytes.Equal(second.CACertificate, third.CACertificate) {
		t.Fatal("server renewal did not preserve the CA and rotate the leaf")
	}
	for _, keyPath := range []string{paths.CAKey, paths.ServerKey} {
		info, err := os.Stat(keyPath)
		if err != nil {
			t.Fatalf("Stat(%s) error = %v", keyPath, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 600", keyPath, info.Mode().Perm())
		}
	}
}

func TestEnsureRejectsIncompleteCAIdentity(t *testing.T) {
	paths := localstate.ForHome(t.TempDir(), "edge-a")
	if err := paths.EnsureDirectories(); err != nil {
		t.Fatalf("EnsureDirectories() error = %v", err)
	}
	if err := os.WriteFile(paths.CAKey, []byte("orphaned key"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := Ensure(paths, "edge-a", "edge-a.gateway.onecat.internal", time.Now()); err == nil {
		t.Fatal("Ensure() accepted an incomplete CA identity")
	}
}
