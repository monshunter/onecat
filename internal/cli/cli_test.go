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
