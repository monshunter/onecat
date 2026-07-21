package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validManifest = `version: 1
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
    domains:
      - monshunter.xyz
    origin:
      host: 127.0.0.1
      port: 8080
    health: {}
`

func TestLoadValidManifestAppliesDefaults(t *testing.T) {
	manifest, err := loadTestManifest(t, validManifest)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	gateway := manifest.Gateways["edge-a"]
	if gateway.SSH.Port != 22 {
		t.Fatalf("ssh.port = %d, want 22", gateway.SSH.Port)
	}
	if gateway.Control.Port != 7000 {
		t.Fatalf("control.port = %d, want 7000", gateway.Control.Port)
	}
	if gateway.ControlAddress() != "8.210.253.206" {
		t.Fatalf("ControlAddress() = %q", gateway.ControlAddress())
	}
	route := manifest.Routes["web"]
	if route.Health.Path != "/" {
		t.Fatalf("health.path = %q, want /", route.Health.Path)
	}
	if !route.AcceptsStatus(200) || !route.AcceptsStatus(399) || route.AcceptsStatus(400) {
		t.Fatal("default success statuses do not equal 200-399")
	}
}

func TestLoadRejectsInvalidManifest(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "unknown field",
			content: strings.Replace(validManifest, "    platform: debian-systemd", "    platform: debian-systemd\n    mystery: true", 1),
			want:    "field mystery not found",
		},
		{
			name:    "special purpose public IP",
			content: strings.ReplaceAll(validManifest, "8.210.253.206", "198.18.1.7"),
			want:    "routable public IPv4",
		},
		{
			name:    "missing gateway reference",
			content: strings.Replace(validManifest, "gateway: edge-a", "gateway: missing", 1),
			want:    `gateway "missing" does not exist`,
		},
		{
			name:    "invalid origin port",
			content: strings.Replace(validManifest, "port: 8080", "port: 70000", 1),
			want:    "origin.port must be between 1 and 65535",
		},
		{
			name:    "uppercase domain",
			content: strings.Replace(validManifest, "monshunter.xyz", "Monshunter.xyz", 1),
			want:    "invalid domain",
		},
		{
			name: "duplicate domain owner",
			content: validManifest + `  web-2:
    gateway: edge-a
    domains:
      - monshunter.xyz
    origin:
      host: 127.0.0.1
      port: 8081
`,
			want: "already owned",
		},
		{
			name:    "multiple YAML documents",
			content: validManifest + "---\nversion: 1\n",
			want:    "multiple YAML documents",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadTestManifest(t, test.content)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestLoadNormalizesIdentityFile(t *testing.T) {
	identityPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(identityPath, []byte("test fixture"), 0o600); err != nil {
		t.Fatalf("write identity fixture: %v", err)
	}
	content := strings.Replace(validManifest, "      user: root", "      user: root\n      identity_file: "+identityPath, 1)
	manifest, err := loadTestManifest(t, content)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := manifest.Gateways["edge-a"].SSH.IdentityFile; got != identityPath {
		t.Fatalf("identity_file = %q, want %q", got, identityPath)
	}
}

func TestLoadAcceptsPasswordBootstrapReference(t *testing.T) {
	content := strings.Replace(validManifest, "      user: root", "      user: root\n      bootstrap:\n        password_env: ONECAT_EDGE_PASSWORD", 1)
	manifest, err := loadTestManifest(t, content)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	bootstrap := manifest.Gateways["edge-a"].SSH.Bootstrap
	if bootstrap == nil || bootstrap.PasswordEnv != "ONECAT_EDGE_PASSWORD" {
		t.Fatalf("unexpected bootstrap: %#v", bootstrap)
	}
}

func TestLoadRejectsInvalidPasswordBootstrap(t *testing.T) {
	identityPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(identityPath, []byte("test fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		fields string
		want   string
	}{
		{name: "empty", fields: "      bootstrap: {}", want: "password_env must be an environment variable name"},
		{name: "shell expansion", fields: "      bootstrap:\n        password_env: ${ONECAT_PASSWORD}", want: "password_env must be an environment variable name"},
		{name: "identity conflict", fields: "      identity_file: " + identityPath + "\n      bootstrap:\n        password_env: ONECAT_PASSWORD", want: "mutually exclusive"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			content := strings.Replace(validManifest, "      user: root", "      user: root\n"+test.fields, 1)
			_, err := loadTestManifest(t, content)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestManagedIdentityFileIsRuntimeOnly(t *testing.T) {
	manifest, err := loadTestManifest(t, validManifest)
	if err != nil {
		t.Fatal(err)
	}
	gateway := manifest.Gateways["edge-a"]
	gateway.SSH.ManagedIdentityFile = "/tmp/managed-key"
	manifest.Gateways["edge-a"] = gateway
	data, err := manifest.MarshalGateway("edge-a")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "managed-key") {
		t.Fatalf("managed identity leaked into manifest:\n%s", data)
	}
}

func TestMarshalGatewayProducesIndependentReloadableManifest(t *testing.T) {
	manifest := &Manifest{
		Version: 1,
		Gateways: map[string]Gateway{
			"edge-a": validGateway(),
			"edge-b": validGateway(),
		},
		Routes: map[string]Route{
			"web-a": validRoute("edge-a", "a.example.com"),
			"web-b": validRoute("edge-b", "b.example.com"),
		},
	}
	data, err := manifest.MarshalGateway("edge-a")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "edge-a.yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load() generated manifest error = %v\n%s", err, data)
	}
	if len(loaded.Gateways) != 1 || len(loaded.Routes) != 1 || loaded.Routes["web-a"].Gateway != "edge-a" {
		t.Fatalf("generated manifest crossed gateway ownership: %#v", loaded)
	}
}

func TestLoadResourcesSupportsIndependentGatewayAndRoutes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resources.yaml")
	content := `apiVersion: onecat.dev/v1alpha1
kind: Gateway
metadata:
  name: edge-a
spec:
  ssh:
    host: 8.210.253.206
    user: root
  control: {}
  public:
    ipv4: 8.210.253.206
  platform: debian-systemd
---
apiVersion: onecat.dev/v1alpha1
kind: Route
metadata:
  name: web
spec:
  gateway: edge-a
  domains:
    - monshunter.xyz
  origin:
    host: 127.0.0.1
    port: 8080
---
apiVersion: onecat.dev/v1alpha1
kind: Route
metadata:
  name: second-web
spec:
  gateway: edge-a
  domains:
    - second.example.com
  origin:
    host: 127.0.0.1
    port: 8083
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	resources, err := LoadResources(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(resources.Gateways) != 1 || len(resources.Routes) != 2 {
		t.Fatalf("unexpected resources: %#v", resources)
	}
	if resources.Routes["second-web"].Origin.Port != 8083 {
		t.Fatalf("second route = %#v", resources.Routes["second-web"])
	}
}

func TestMergeResourcesPreservesUnspecifiedRoutes(t *testing.T) {
	current := &Manifest{
		Version:  1,
		Gateways: map[string]Gateway{"edge-a": validGateway()},
		Routes: map[string]Route{
			"web": validRoute("edge-a", "monshunter.xyz"),
		},
	}
	overlay := &Resources{
		Gateways: map[string]Gateway{},
		Routes: map[string]Route{
			"second-web": validRoute("edge-a", "second.example.com"),
		},
	}

	merged, touched, err := MergeResources(current, overlay)
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.Routes) != 2 || merged.Routes["web"].Domains[0] != "monshunter.xyz" {
		t.Fatalf("merge removed an unspecified route: %#v", merged.Routes)
	}
	if len(touched) != 1 || touched[0] != "edge-a" {
		t.Fatalf("touched gateways = %v", touched)
	}
}

func TestRemoveResourcesRequiresCascadeForGateway(t *testing.T) {
	current := &Manifest{
		Version:  1,
		Gateways: map[string]Gateway{"edge-a": validGateway()},
		Routes:   map[string]Route{"web": validRoute("edge-a", "monshunter.xyz")},
	}
	_, _, err := RemoveResources(current, []ResourceRef{{Kind: "Gateway", Name: "edge-a"}}, false)
	if err == nil || !strings.Contains(err.Error(), "--cascade") {
		t.Fatalf("RemoveResources() error = %v", err)
	}

	remaining, touched, err := RemoveResources(current, []ResourceRef{{Kind: "Gateway", Name: "edge-a"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining.Gateways) != 0 || len(remaining.Routes) != 0 || len(touched) != 1 || touched[0] != "edge-a" {
		t.Fatalf("unexpected cascade result: %#v, %v", remaining, touched)
	}
}

func TestManifestAllowsGatewayWithoutRoutes(t *testing.T) {
	manifest := &Manifest{Version: 1, Gateways: map[string]Gateway{"edge-a": validGateway()}, Routes: map[string]Route{}}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func loadTestManifest(t *testing.T, content string) (*Manifest, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "onecat.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return Load(path)
}

func validGateway() Gateway {
	return Gateway{
		SSH:      SSH{Host: "8.210.253.206", Port: 22, User: "root"},
		Control:  Control{Port: 7000},
		Public:   Public{IPv4: "8.210.253.206"},
		Platform: "debian-systemd",
	}
}

func validRoute(gatewayID, domain string) Route {
	return Route{
		Gateway: gatewayID,
		Domains: []string{domain},
		Origin:  Origin{Host: "127.0.0.1", Port: 8080},
		Health:  Health{Path: "/", SuccessStatuses: []int{200}},
	}
}
