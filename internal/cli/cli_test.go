package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/localstate"
)

func TestRunVersion(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := Run(context.Background(), []string{"version"}, &stdout, &stderr, "v0.1.0-test")
	if code != 0 || stdout.String() != "onecat v0.1.0-test\n" || stderr.Len() != 0 {
		t.Fatalf("Run() = %d, stdout=%q, stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestRunValidateRejectsUnknownField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "onecat.yaml")
	content := "version: 1\ngateways: {}\nroutes: {}\nunknown: true\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := Run(context.Background(), []string{"validate", "-f", path}, &stdout, &stderr, "dev")
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "field unknown not found") {
		t.Fatalf("Run() = %d, stdout=%q, stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestParseStatusFlagsAcceptsResourceBeforeWatch(t *testing.T) {
	var stderr bytes.Buffer
	path, resource, watch, timeout, code := parseStatusFlags(
		[]string{"route/web", "--watch", "--timeout", "30s", "-f", "custom.yaml"},
		&stderr,
	)
	if code != -1 || path != "custom.yaml" || resource != "route/web" || !watch || timeout != 30*time.Second || stderr.Len() != 0 {
		t.Fatalf("parseStatusFlags() = %q, %q, %t, %s, %d, stderr=%q", path, resource, watch, timeout, code, stderr.String())
	}
}

func TestParseStatusFlagsDoesNotTreatManifestPathAsResource(t *testing.T) {
	var stderr bytes.Buffer
	path, resource, _, _, code := parseStatusFlags([]string{"-f", "route/manifest.yaml"}, &stderr)
	if code != -1 || path != "route/manifest.yaml" || resource != "" || stderr.Len() != 0 {
		t.Fatalf("parseStatusFlags() = %q, %q, code=%d, stderr=%q", path, resource, code, stderr.String())
	}
}

func TestSelectStatusResourceKeepsOnlyRouteGateway(t *testing.T) {
	manifest := &config.Manifest{
		Version: 1,
		Gateways: map[string]config.Gateway{
			"edge-a": {},
			"edge-b": {},
		},
		Routes: map[string]config.Route{
			"web": {Gateway: "edge-b"},
			"api": {Gateway: "edge-a"},
		},
	}
	selected, err := selectStatusResource(manifest, "route/web")
	if err != nil {
		t.Fatal(err)
	}
	if len(selected.Gateways) != 1 || len(selected.Routes) != 1 || selected.Routes["web"].Gateway != "edge-b" {
		t.Fatalf("unexpected selected manifest: %#v", selected)
	}
}

func TestParseDeleteFlagsAcceptsExplicitGatewayCascade(t *testing.T) {
	var stderr bytes.Buffer
	file, resource, cascade, purge, timeout, code := parseDeleteFlags(
		[]string{"--cascade", "--purge", "--timeout", "30s", "gateway/edge-a"},
		&stderr,
	)
	if code != -1 || file != "" || resource != "gateway/edge-a" || !cascade || !purge || timeout != 30*time.Second || stderr.Len() != 0 {
		t.Fatalf("parseDeleteFlags() = %q, %q, %t, %t, %s, %d, stderr=%q", file, resource, cascade, purge, timeout, code, stderr.String())
	}
}

func TestLoadDesiredForHomePreservesManagedRouteOnPartialApply(t *testing.T) {
	home := t.TempDir()
	paths := localstate.ForHome(home, "edge-a")
	if err := paths.EnsureDirectories(); err != nil {
		t.Fatal(err)
	}
	current := `version: 1
gateways:
  edge-a:
    ssh:
      host: 8.210.253.206
      user: root
    control: {}
    public:
      ipv4: 8.210.253.206
    platform: debian-systemd
routes:
  web:
    gateway: edge-a
    domains: [monshunter.xyz]
    origin:
      host: 127.0.0.1
      port: 8080
`
	if err := localstate.AtomicWrite(paths.ManagedManifest, []byte(current), 0o600); err != nil {
		t.Fatal(err)
	}
	resourcePath := filepath.Join(t.TempDir(), "route.yaml")
	resource := `apiVersion: onecat.dev/v1alpha1
kind: Route
metadata:
  name: second-web
spec:
  gateway: edge-a
  domains: [second.example.com]
  origin:
    host: 127.0.0.1
    port: 8083
`
	if err := os.WriteFile(resourcePath, []byte(resource), 0o600); err != nil {
		t.Fatal(err)
	}

	manifest, _, touched, err := loadDesiredForHome(resourcePath, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Routes) != 2 || manifest.Routes["web"].Origin.Port != 8080 || manifest.Routes["second-web"].Origin.Port != 8083 {
		t.Fatalf("unexpected composed routes: %#v", manifest.Routes)
	}
	if len(touched) != 1 || touched[0] != "edge-a" {
		t.Fatalf("touched gateways = %v", touched)
	}
}
