package apply

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailLinesBoundsReadAndReturnsNewestLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "frpc.log")
	prefix := strings.Repeat("discarded-prefix-data", 140000) + "\n"
	if err := os.WriteFile(path, []byte(prefix+"first\nsecond\nthird\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := tailLines(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got != "second\nthird\n" {
		t.Fatalf("tailLines() = %q", got)
	}
}

func TestRemoteScriptsContainUpdateRollback(t *testing.T) {
	for _, required := range []string{
		"trap restore_gateway EXIT",
		"previous OneCat-owned gateway state restored",
		"restore_caddy",
		"previous config restored",
		"previous OneCat-owned route state restored",
		"control_port=$(decode \"$4\")",
		"sport = :$control_port",
	} {
		if !strings.Contains(installGatewayScript+publishCaddyScript+rollbackCaddyScript, required) {
			t.Fatalf("remote scripts are missing %q", required)
		}
	}
}

func TestRemoteScriptsPassShellSyntax(t *testing.T) {
	for name, script := range map[string]string{
		"acquire-lock": acquireRemoteLockScript,
		"install":      installGatewayScript,
		"publish":      publishCaddyScript,
		"rollback":     rollbackCaddyScript,
		"cleanup":      cleanupRemoteScript,
		"delete":       deleteGatewayScript,
		"logs":         logsScript,
	} {
		command := exec.Command("/bin/sh", "-n")
		command.Stdin = strings.NewReader(script)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s shell syntax: %v: %s", name, err, output)
		}
	}
}
