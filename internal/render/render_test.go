package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/localstate"
)

func TestRenderGatewayBundleIsDeterministicAndSeparatesIdentities(t *testing.T) {
	manifest := testManifest()
	paths := localstate.ForHome("/Users/test", "monshunter-edge")

	frps := FRPS(manifest.Gateways["monshunter-edge"], FRPSPaths{
		Token:       "/etc/onecat/secrets/frp.token",
		Certificate: "/etc/onecat/pki/frps.crt",
		Key:         "/etc/onecat/pki/frps.key",
	})
	frpc := FRPC(manifest, "monshunter-edge", paths)
	caddy := Caddyfile(manifest, "monshunter-edge")

	if !bytes.Equal(frpc, FRPC(manifest, "monshunter-edge", paths)) || !bytes.Equal(caddy, Caddyfile(manifest, "monshunter-edge")) {
		t.Fatal("render output is not deterministic")
	}
	assertContains(t, string(frps), `proxyBindAddr = "127.0.0.1"`, `vhostHTTPPort = 8080`, `transport.tls.force = true`)
	if strings.Contains(string(frps), "monshunter.xyz") || strings.Contains(string(frps), "disableCustomTLSFirstByte") {
		t.Fatal("public route domain leaked into frps config")
	}
	assertContains(t, string(frpc), `serverAddr = "8.210.253.206"`, `transport.dialServerTimeout = 10`, `transport.tls.serverName = "monshunter-edge.gateway.onecat.internal"`, `customDomains = ["monshunter.xyz"]`)
	if strings.Contains(string(frpc), "proxyURL") || strings.Contains(string(frpc), "monshunter.local") {
		t.Fatal("frpc config contains a proxy or convenience alias")
	}
	assertContains(t, string(caddy), "monshunter.xyz {", "reverse_proxy 127.0.0.1:8080", "flush_interval -1")
}

func TestLaunchAgentsHaveExpectedLifecycle(t *testing.T) {
	paths := localstate.ForHome("/Users/test", "monshunter-edge")
	frpc := string(FRPCLaunchAgent("monshunter-edge", paths))
	reconcile := string(ReconcileLaunchAgent("monshunter-edge", paths))
	assertContains(t, frpc, "dev.onecat.frpc.monshunter-edge", "<key>RunAtLoad</key>\n  <true/>", "<key>KeepAlive</key>")
	assertContains(t, reconcile, "dev.onecat.reconcile.monshunter-edge", "<key>RunAtLoad</key>\n  <false/>", "<key>StartInterval</key>", "<integer>86400</integer>")
}

func TestRenderOneGatewayWithMultipleRoutesAndDomains(t *testing.T) {
	manifest := testManifest()
	manifest.Routes["second-web"] = config.Route{
		Gateway: "monshunter-edge",
		Domains: []string{"second.example.com", "www.second.example.com"},
		Origin:  config.Origin{Host: "127.0.0.1", Port: 8083},
		Health:  config.Health{Path: "/", SuccessStatuses: []int{200}},
	}
	paths := localstate.ForHome("/Users/test", "monshunter-edge")

	frpc := string(FRPC(manifest, "monshunter-edge", paths))
	caddy := string(Caddyfile(manifest, "monshunter-edge"))
	assertContains(t, frpc,
		`name = "monshunter-web"`,
		`localPort = 8080`,
		`name = "second-web"`,
		`localPort = 8083`,
		`customDomains = ["second.example.com", "www.second.example.com"]`,
	)
	assertContains(t, caddy, "monshunter.xyz {", "second.example.com, www.second.example.com {")
}

func testManifest() *config.Manifest {
	return &config.Manifest{
		Version: 1,
		Gateways: map[string]config.Gateway{
			"monshunter-edge": {
				SSH:      config.SSH{Host: "8.210.253.206", Port: 22, User: "root"},
				Control:  config.Control{Port: 7000},
				Public:   config.Public{IPv4: "8.210.253.206"},
				Platform: "debian-systemd",
			},
		},
		Routes: map[string]config.Route{
			"monshunter-web": {
				Gateway: "monshunter-edge",
				Domains: []string{"monshunter.xyz"},
				Origin:  config.Origin{Host: "127.0.0.1", Port: 8080},
				Health:  config.Health{Path: "/", SuccessStatuses: []int{200}},
			},
		},
	}
}

func assertContains(t *testing.T, value string, expected ...string) {
	t.Helper()
	for _, item := range expected {
		if !strings.Contains(value, item) {
			t.Fatalf("output does not contain %q:\n%s", item, value)
		}
	}
}
