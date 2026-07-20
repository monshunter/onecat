package localstate

import (
	"os"
	"path/filepath"
	"testing"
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
