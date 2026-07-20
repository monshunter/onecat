package apply

import (
	"strings"
	"testing"
	"time"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/discovery"
	"github.com/monshunter/onecat/internal/remote"
)

func TestValidatePreflightRejectsUnownedExistingComponents(t *testing.T) {
	manifest := preflightManifest()
	report := preflightReport()
	result := report.Gateways["edge-a"]
	result.Snapshot.CaddyInstalled = true
	report.Gateways["edge-a"] = result

	err := validatePreflight(manifest, "edge-a", report)
	if err == nil || !strings.Contains(err.Error(), "OWNERSHIP_CONFLICT") {
		t.Fatalf("validatePreflight() error = %v", err)
	}
}

func TestValidatePreflightRejectsWrongControlAliasBeforeMutation(t *testing.T) {
	manifest := preflightManifest()
	report := preflightReport()
	result := report.Gateways["edge-a"]
	result.Conditions[0] = discovery.Condition{
		Type: "ControlReady", Status: discovery.StatusFalse, Reason: "ControlAddressMismatch", Message: "wrong address",
	}
	report.Gateways["edge-a"] = result

	err := validatePreflight(manifest, "edge-a", report)
	if err == nil || !strings.Contains(err.Error(), "ControlAddressMismatch") {
		t.Fatalf("validatePreflight() error = %v", err)
	}
}

func TestPlanRemoteChangesSeparatesRouteConfigFromGatewayInfrastructure(t *testing.T) {
	expected := map[string]string{
		"caddy_binary": "caddy", "frps_binary": "frps", "caddy_config": "new-routes", "frps_config": "frps-config",
		"caddy_unit": "caddy-unit", "frps_unit": "frps-unit", "frp_token": "token", "ca_certificate": "ca",
		"frps_certificate": "certificate", "frps_key": "key",
	}
	snapshot := remote.Snapshot{
		OneCatOwned: true, GatewayID: "edge-a", CaddyActive: true, FRPSActive: true,
		Hashes: map[string]string{
			"caddy_binary": "caddy", "frps_binary": "frps", "caddy_config": "old-routes", "frps_config": "frps-config",
			"caddy_unit": "caddy-unit", "frps_unit": "frps-unit", "frp_token": "token", "ca_certificate": "ca",
			"frps_certificate": "certificate", "frps_key": "key",
		},
	}

	plan := planRemoteChanges(snapshot, expected, false)
	if plan.Gateway {
		t.Fatal("route-only Caddyfile change unexpectedly requires gateway infrastructure reconciliation")
	}
	if !plan.Routes {
		t.Fatal("route-only Caddyfile change was not detected")
	}
}

func preflightManifest() *config.Manifest {
	return &config.Manifest{
		Version: 1,
		Gateways: map[string]config.Gateway{
			"edge-a": {
				SSH:     config.SSH{Host: "8.210.253.206", Port: 22, User: "root"},
				Control: config.Control{Port: 7000}, Public: config.Public{IPv4: "8.210.253.206"}, Platform: "debian-systemd",
			},
		},
		Routes: map[string]config.Route{
			"web": {Gateway: "edge-a", Domains: []string{"example.com"}, Origin: config.Origin{Host: "127.0.0.1", Port: 8080}},
		},
	}
}

func preflightReport() discovery.Report {
	trueCondition := func(kind string) discovery.Condition {
		return discovery.Condition{Type: kind, Status: discovery.StatusTrue, Reason: "Ready", ObservedAt: time.Now()}
	}
	return discovery.Report{
		Gateways: map[string]discovery.GatewayResult{
			"edge-a": {
				Snapshot:   remote.Snapshot{OSID: "ubuntu", OSVersion: "24.04", Arch: "x86_64", Systemd: true, Listeners: map[int]bool{}},
				Conditions: []discovery.Condition{trueCondition("ControlReady")},
			},
		},
		Routes: map[string]discovery.RouteResult{
			"web": {Conditions: []discovery.Condition{trueCondition("DNSReady"), trueCondition("OriginReady")}},
		},
	}
}
