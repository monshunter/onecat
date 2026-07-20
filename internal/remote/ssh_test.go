package remote

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os/exec"
	"strings"
	"testing"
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
	for _, required := range []string{`+short SOA`, `NF >= 7`, `$4 == "A"`, `$4 == "AAAA"`, "+noall +answer"} {
		if !strings.Contains(discoveryScript, required) {
			t.Fatalf("discovery script is missing %q", required)
		}
	}
	if strings.Contains(discoveryScript, "+short A \"$domain\"") {
		t.Fatal("discovery script still treats CNAME text as an A address")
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
