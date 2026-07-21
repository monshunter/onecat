package apply

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/localstate"
	"github.com/monshunter/onecat/internal/remote"
)

func TestAuthorizedKeyScriptsAreIdempotentAndOwnerScoped(t *testing.T) {
	for name, script := range map[string]string{"install": installAuthorizedKeyScript, "revoke": revokeAuthorizedKeyScript} {
		t.Run(name+" syntax", func(t *testing.T) {
			command := exec.Command("/bin/sh", "-n")
			command.Stdin = strings.NewReader(script)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("shell syntax: %v: %s", err, output)
			}
		})
	}
	home := t.TempDir()
	sshDirectory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(sshDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	authorizedKeys := filepath.Join(sshDirectory, "authorized_keys")
	original := "ssh-ed25519 AAAAexisting user@example\n"
	if err := os.WriteFile(authorizedKeys, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	managed := "no-agent-forwarding,no-port-forwarding,no-pty,no-user-rc,no-X11-forwarding ssh-ed25519 AAAAmanaged onecat:gateway=edge-a"
	for range 2 {
		runSSHOwnerScript(t, home, installAuthorizedKeyScript, "edge-a", managed, "0")
	}
	content, err := os.ReadFile(authorizedKeys)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != original+managed+"\n" {
		t.Fatalf("authorized_keys = %q", content)
	}
	runSSHOwnerScript(t, home, revokeAuthorizedKeyScript, "edge-a")
	content, err = os.ReadFile(authorizedKeys)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != original {
		t.Fatalf("revoke changed unrelated keys: %q", content)
	}
}

func TestEnsureManagedSSHIdentityGeneratesAndReusesKey(t *testing.T) {
	home := t.TempDir()
	paths := localstate.ForHome(home, "edge-a")
	fakeSSH := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\ncat >/dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONECAT_TEST_PASSWORD", "bootstrap-secret")
	gateway := config.Gateway{SSH: config.SSH{
		Host: "203.0.113.10", Port: 22, User: "root",
		Bootstrap: &config.SSHBootstrap{PasswordEnv: "ONECAT_TEST_PASSWORD"},
	}}
	var output bytes.Buffer
	runner := &Runner{SSH: remote.Client{Path: fakeSSH, AskPassPath: fakeSSH}, Output: &output}
	if err := runner.ensureManagedSSHIdentity(context.Background(), "edge-a", &gateway, paths); err != nil {
		t.Fatal(err)
	}
	if gateway.SSH.ManagedIdentityFile != paths.SSHPrivateKey {
		t.Fatalf("ManagedIdentityFile = %q", gateway.SSH.ManagedIdentityFile)
	}
	privateInfo, err := os.Stat(paths.SSHPrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if privateInfo.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode = %o", privateInfo.Mode().Perm())
	}
	publicKey, err := os.ReadFile(paths.SSHPublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(publicKey), "onecat:gateway=edge-a") {
		t.Fatalf("public key has no owner marker: %q", publicKey)
	}
	if output.String() != "ssh/edge-a                  bootstrapped\n" {
		t.Fatalf("unexpected output %q", output.String())
	}

	if err := os.Unsetenv("ONECAT_TEST_PASSWORD"); err != nil {
		t.Fatal(err)
	}
	gateway.SSH.ManagedIdentityFile = ""
	if err := runner.ensureManagedSSHIdentity(context.Background(), "edge-a", &gateway, paths); err != nil {
		t.Fatalf("reuse unexpectedly needed password: %v", err)
	}
}

func TestEnsureManagedSSHIdentityRequiresPasswordBeforeGeneratingKey(t *testing.T) {
	home := t.TempDir()
	paths := localstate.ForHome(home, "edge-a")
	gateway := config.Gateway{SSH: config.SSH{Bootstrap: &config.SSHBootstrap{PasswordEnv: "ONECAT_MISSING_PASSWORD"}}}
	runner := &Runner{}
	err := runner.ensureManagedSSHIdentity(context.Background(), "edge-a", &gateway, paths)
	if err == nil || !strings.Contains(err.Error(), `environment variable "ONECAT_MISSING_PASSWORD" is not set`) {
		t.Fatalf("error = %v", err)
	}
	for _, keyPath := range []string{paths.SSHPrivateKey, paths.SSHPublicKey} {
		if _, statErr := os.Stat(keyPath); !os.IsNotExist(statErr) {
			t.Fatalf("key path %s exists after failed bootstrap: %v", keyPath, statErr)
		}
	}
}

func runSSHOwnerScript(t *testing.T, home, script string, arguments ...string) {
	t.Helper()
	encoded := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		encoded = append(encoded, base64.StdEncoding.EncodeToString([]byte(argument)))
	}
	command := exec.Command("/bin/sh", append([]string{"-s", "--"}, encoded...)...)
	command.Env = append(os.Environ(), "HOME="+home)
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("run owner script: %v: %s", err, output)
	}
}
