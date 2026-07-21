package remote

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/monshunter/onecat/internal/config"
)

func TestParseSnapshot(t *testing.T) {
	output := strings.Join([]string{
		"fact\tos_id\tubuntu",
		"fact\tos_version\t24.04",
		"fact\tarch\tx86_64",
		"fact\tsystemd\t1",
		"fact\tcaddy_installed\t0",
		"fact\tfrps_installed\t0",
		"fact\tonecat_owned\t0",
		"fact\tlistener_80\t0",
		"fact\tlistener_443\t0",
		"fact\tlistener_7000\t0",
		"fact\tlistener_8080\t0",
		"dns\tmonshunter.xyz\tns44.domaincontrol.com.\t8.210.253.206\t\t8.210.253.206\t",
	}, "\n") + "\n"

	snapshot, err := parseSnapshot(output, []string{"monshunter.xyz"})
	if err != nil {
		t.Fatalf("parseSnapshot() error = %v", err)
	}
	if snapshot.OSID != "ubuntu" || snapshot.OSVersion != "24.04" || snapshot.Arch != "x86_64" {
		t.Fatalf("unexpected platform snapshot: %#v", snapshot)
	}
	if !snapshot.Systemd || snapshot.CaddyInstalled || snapshot.FRPSInstalled || snapshot.OneCatOwned {
		t.Fatalf("unexpected component snapshot: %#v", snapshot)
	}
	dns := snapshot.DNS["monshunter.xyz"]
	if dns.Nameserver != "ns44.domaincontrol.com" || len(dns.AuthoritativeA) != 1 || dns.AuthoritativeA[0] != "8.210.253.206" {
		t.Fatalf("unexpected DNS snapshot: %#v", dns)
	}
}

func TestParseSnapshotRejectsUnexpectedDomain(t *testing.T) {
	_, err := parseSnapshot("dns\tattacker.example\tns.example\t1.1.1.1\t\t1.1.1.1\t\n", []string{"monshunter.xyz"})
	if err == nil || !strings.Contains(err.Error(), "unexpected domain") {
		t.Fatalf("parseSnapshot() error = %v", err)
	}
}

func TestDiscoveryScriptFiltersCNAMEsFromAddressAnswers(t *testing.T) {
	for _, required := range []string{`+short SOA "$zone"`, `zone=${zone#*.}`, `NF >= 7`, `$4 == "A"`, `$4 == "AAAA"`, "+noall +answer"} {
		if !strings.Contains(discoveryScript, required) {
			t.Fatalf("discovery script is missing %q", required)
		}
	}
	if strings.Contains(discoveryScript, `+short SOA "$domain"`) {
		t.Fatal("discovery script still requires an SOA record on the complete route domain")
	}
	if strings.Contains(discoveryScript, "+short A \"$domain\"") {
		t.Fatal("discovery script still treats CNAME text as an A address")
	}
}

func TestDiscoveryScriptFindsParentSOAForSubdomain(t *testing.T) {
	directory := t.TempDir()
	digPath := filepath.Join(directory, "dig")
	digScript := `#!/bin/sh
case "$*" in
  *"+short SOA argocd.monshunter.xyz")
    ;;
  *"+short SOA monshunter.xyz")
    echo "ns43.domaincontrol.com. dns.jomax.net. 1 28800 7200 604800 600"
    ;;
  *"@ns43.domaincontrol.com."*" A argocd.monshunter.xyz")
    echo "argocd.monshunter.xyz. 600 IN A 8.210.253.206"
    ;;
  *" A argocd.monshunter.xyz")
    echo "argocd.monshunter.xyz. 600 IN A 8.210.253.206"
    ;;
esac
`
	if err := os.WriteFile(digPath, []byte(digScript), 0o755); err != nil {
		t.Fatal(err)
	}
	encode := func(value string) string {
		return base64.StdEncoding.EncodeToString([]byte(value))
	}
	command := exec.Command("/bin/sh", "-s", "--", encode("7000"), encode("argocd.monshunter.xyz"))
	command.Env = append(os.Environ(), "PATH="+directory+":"+os.Getenv("PATH"))
	command.Stdin = strings.NewReader(discoveryScript)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("run discovery script: %v: %s", err, output)
	}
	snapshot, err := parseSnapshot(string(output), []string{"argocd.monshunter.xyz"})
	if err != nil {
		t.Fatalf("parseSnapshot() error = %v", err)
	}
	dns := snapshot.DNS["argocd.monshunter.xyz"]
	if dns.Nameserver != "ns43.domaincontrol.com" || len(dns.AuthoritativeA) != 1 || dns.AuthoritativeA[0] != "8.210.253.206" {
		t.Fatalf("unexpected DNS snapshot: %#v", dns)
	}
}

func TestParseSnapshotRejectsInvalidBoolean(t *testing.T) {
	_, err := parseSnapshot("fact\tsystemd\tyes\n", nil)
	if err == nil || !strings.Contains(err.Error(), "invalid boolean") {
		t.Fatalf("parseSnapshot() error = %v", err)
	}
}

func TestTarGzipRejectsTraversalAndPreservesMode(t *testing.T) {
	if _, err := tarGzip([]UploadFile{{Name: "../escape", Mode: 0o600, Data: []byte("bad")}}); err == nil {
		t.Fatal("tarGzip() accepted a traversal path")
	}
	archive, err := tarGzip([]UploadFile{{Name: "bin/frps", Mode: 0o755, Data: []byte("binary")}})
	if err != nil {
		t.Fatalf("tarGzip() error = %v", err)
	}
	gzipReader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tarReader := tar.NewReader(gzipReader)
	header, err := tarReader.Next()
	if err != nil {
		t.Fatal(err)
	}
	if header.Name != "bin/frps" || header.Mode != 0o755 {
		t.Fatalf("header = (%q, %o)", header.Name, header.Mode)
	}
	content, err := io.ReadAll(tarReader)
	if err != nil || string(content) != "binary" {
		t.Fatalf("archive content = %q, err=%v", content, err)
	}
}

func TestDiscoveryScriptPassesShellSyntax(t *testing.T) {
	command := exec.Command("/bin/sh", "-n")
	command.Stdin = strings.NewReader(discoveryScript)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("discovery shell syntax: %v: %s", err, output)
	}
}

func TestExplicitIdentityForcesIdentitiesOnly(t *testing.T) {
	gateway := config.Gateway{SSH: config.SSH{Host: "203.0.113.10", Port: 22, User: "root", ManagedIdentityFile: "/tmp/managed-key"}}
	args := strings.Join(sshArguments(gateway, false, "true"), " ")
	if !strings.Contains(args, "IdentitiesOnly=yes -i /tmp/managed-key") {
		t.Fatalf("ssh arguments do not pin the managed identity: %s", args)
	}
}

func TestPasswordBootstrapArgumentsAndEnvironmentDoNotExposeConfiguredVariable(t *testing.T) {
	t.Setenv("ONECAT_TEST_PASSWORD", "top-secret")
	gateway := config.Gateway{SSH: config.SSH{
		Host: "203.0.113.10", Port: 22, User: "root",
		Bootstrap: &config.SSHBootstrap{PasswordEnv: "ONECAT_TEST_PASSWORD"},
	}}
	args := strings.Join(passwordSSHArguments(gateway, "true"), " ")
	for _, required := range []string{"BatchMode=no", "StrictHostKeyChecking=yes", "PreferredAuthentications=password", "PubkeyAuthentication=no", "NumberOfPasswordPrompts=1"} {
		if !strings.Contains(args, required) {
			t.Fatalf("password SSH arguments are missing %q: %s", required, args)
		}
	}
	if strings.Contains(args, "top-secret") {
		t.Fatal("password leaked into SSH arguments")
	}
	environment := passwordSSHEnvironment(gateway, "/onecat", "top-secret")
	joined := strings.Join(environment, "\n")
	if strings.Contains(joined, "ONECAT_TEST_PASSWORD=") {
		t.Fatal("configured password variable was inherited by the SSH child")
	}
	for _, required := range []string{askPassModeEnv + "=1", askPassSecretEnv + "=top-secret", "SSH_ASKPASS=/onecat", "SSH_ASKPASS_REQUIRE=force"} {
		if !strings.Contains(joined, required) {
			t.Fatalf("askpass environment is missing %q", required)
		}
	}
}

func TestWriteAskPassIfRequested(t *testing.T) {
	t.Setenv(askPassModeEnv, "1")
	t.Setenv(askPassSecretEnv, "secret")
	var output bytes.Buffer
	if !WriteAskPassIfRequested(&output) || output.String() != "secret\n" {
		t.Fatalf("unexpected askpass output %q", output.String())
	}
}
