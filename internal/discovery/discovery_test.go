package discovery

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/remote"
)

type fakeRemote struct {
	snapshot remote.Snapshot
	err      error
}

func (f fakeRemote) Discover(context.Context, config.Gateway, []string) (remote.Snapshot, error) {
	return f.snapshot, f.err
}

func TestInspectReportsPreInstallStateWithoutChangingIt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	host, portText, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort() error = %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("Atoi() error = %v", err)
	}

	manifest := &config.Manifest{
		Version: 1,
		Gateways: map[string]config.Gateway{
			"edge-a": {
				SSH:      config.SSH{Host: "8.210.253.206", Port: 22, User: "root"},
				Control:  config.Control{Port: 7000},
				Public:   config.Public{IPv4: "8.210.253.206"},
				Platform: "debian-systemd",
			},
		},
		Routes: map[string]config.Route{
			"web": {
				Gateway: "edge-a",
				Domains: []string{"monshunter.xyz"},
				Origin:  config.Origin{Host: host, Port: port},
				Health:  config.Health{Path: "/", SuccessStatuses: []int{200}},
			},
		},
	}

	inspector := New(fakeRemote{snapshot: remote.Snapshot{
		OSID:      "ubuntu",
		OSVersion: "24.04",
		Arch:      "x86_64",
		Systemd:   true,
		Listeners: map[int]bool{80: false, 443: false, 7000: false},
		DNS: map[string]remote.DNSResult{
			"monshunter.xyz": {
				Nameserver:     "ns44.domaincontrol.com",
				AuthoritativeA: []string{"8.210.253.206"},
			},
		},
	}})
	observedAt := time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC)
	inspector.Now = func() time.Time { return observedAt }
	report := inspector.Inspect(context.Background(), manifest)

	conditions := report.Routes["web"].Conditions
	assertCondition(t, conditions, "OriginReady", StatusTrue, "ProbeSucceeded")
	assertCondition(t, conditions, "DNSReady", StatusTrue, "AuthoritativeDNSMatched")
	assertCondition(t, conditions, "ControlReady", StatusFalse, "FRPSAbsent")
	assertCondition(t, conditions, "GatewayReady", StatusFalse, "ComponentsAbsent")
	assertCondition(t, conditions, "Ready", StatusFalse, "DependenciesNotReady")
	if report.ObservedAt != observedAt {
		t.Fatalf("ObservedAt = %s, want %s", report.ObservedAt, observedAt)
	}
}

func TestOriginConditionChecksRedirectStatusWithoutFollowingIt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/" {
			http.Redirect(writer, request, "/login", http.StatusFound)
			return
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	host, portText, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort() error = %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("Atoi() error = %v", err)
	}

	inspector := New(fakeRemote{})
	item := inspector.originCondition(config.Route{
		Origin: config.Origin{Host: host, Port: port},
		Health: config.Health{Path: "/", SuccessStatuses: []int{http.StatusFound}},
	}, time.Now())
	if item.Status != StatusTrue || item.Reason != "ProbeSucceeded" {
		t.Fatalf("OriginReady = (%s, %s), want (True, ProbeSucceeded): %s", item.Status, item.Reason, item.Message)
	}
}

func TestControlConditionRejectsAliasResolvingElsewhere(t *testing.T) {
	inspector := New(fakeRemote{})
	inspector.LookupHost = func(context.Context, string) ([]string, error) {
		return []string{"198.18.1.7"}, nil
	}
	gateway := config.Gateway{
		Control: config.Control{Address: "monshunter.local", Port: 7000},
		Public:  config.Public{IPv4: "8.210.253.206"},
	}
	item := inspector.controlCondition(context.Background(), gateway, remote.Snapshot{}, nil, time.Now())
	if item.Status != StatusFalse || item.Reason != "ControlAddressMismatch" {
		t.Fatalf("control condition = (%s, %s), want (False, ControlAddressMismatch)", item.Status, item.Reason)
	}
}

func TestDNSConditionRejectsUnexpectedAAAA(t *testing.T) {
	route := config.Route{Domains: []string{"monshunter.xyz"}}
	gateway := config.Gateway{Public: config.Public{IPv4: "8.210.253.206"}}
	result := GatewayResult{Snapshot: remote.Snapshot{DNS: map[string]remote.DNSResult{
		"monshunter.xyz": {
			Nameserver:        "ns44.domaincontrol.com",
			AuthoritativeA:    []string{"8.210.253.206"},
			AuthoritativeAAAA: []string{"2001:4860:4860::8888"},
		},
	}}}
	item := dnsCondition(route, gateway, result, time.Now())
	if item.Status != StatusFalse || item.Reason != "IPv6Mismatch" {
		t.Fatalf("DNSReady = (%s, %s), want (False, IPv6Mismatch)", item.Status, item.Reason)
	}
}

func TestGatewayWithoutRoutesDoesNotRequirePublicListeners(t *testing.T) {
	gateway := config.Gateway{Control: config.Control{Port: 7000}}
	snapshot := remote.Snapshot{
		OSID: "ubuntu", OSVersion: "24.04", Arch: "x86_64", Systemd: true, OneCatOwned: true,
		CaddyInstalled: true, FRPSInstalled: true, CaddyActive: true, FRPSActive: true,
		Listeners: map[int]bool{7000: true, 8080: true},
	}
	item := gatewayCondition(gateway, snapshot, nil, false, time.Now())
	if item.Status != StatusTrue {
		t.Fatalf("GatewayReady = (%s, %s), want True", item.Status, item.Reason)
	}
}

func assertCondition(t *testing.T, conditions []Condition, kind, status, reason string) {
	t.Helper()
	for _, item := range conditions {
		if item.Type == kind {
			if item.Status != status || item.Reason != reason {
				t.Fatalf("%s = (%s, %s), want (%s, %s)", kind, item.Status, item.Reason, status, reason)
			}
			return
		}
	}
	t.Fatalf("condition %s not found", kind)
}
