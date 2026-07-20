package discovery

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/remote"
)

const (
	StatusTrue    = "True"
	StatusFalse   = "False"
	StatusUnknown = "Unknown"
)

type RemoteDiscoverer interface {
	Discover(context.Context, config.Gateway, []string) (remote.Snapshot, error)
}

type Inspector struct {
	Remote     RemoteDiscoverer
	HTTPClient *http.Client
	LookupHost func(context.Context, string) ([]string, error)
	Now        func() time.Time
}

type Report struct {
	ObservedAt time.Time
	Gateways   map[string]GatewayResult
	Routes     map[string]RouteResult
}

type GatewayResult struct {
	Snapshot   remote.Snapshot
	RemoteErr  error
	Conditions []Condition
}

type RouteResult struct {
	Conditions []Condition
}

type Condition struct {
	Type       string
	Status     string
	Reason     string
	Message    string
	ObservedAt time.Time
}

func New(remoteDiscoverer RemoteDiscoverer) *Inspector {
	transport := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout: 3 * time.Second,
		}).DialContext,
		DisableKeepAlives: true,
	}
	return &Inspector{
		Remote: remoteDiscoverer,
		HTTPClient: &http.Client{
			Transport: transport,
			Timeout:   5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		LookupHost: net.DefaultResolver.LookupHost,
		Now:        time.Now,
	}
}

func (i *Inspector) Inspect(ctx context.Context, manifest *config.Manifest) Report {
	now := i.Now().UTC()
	report := Report{
		ObservedAt: now,
		Gateways:   make(map[string]GatewayResult, len(manifest.Gateways)),
		Routes:     make(map[string]RouteResult, len(manifest.Routes)),
	}

	for _, gatewayID := range manifest.GatewayIDs() {
		gateway := manifest.Gateways[gatewayID]
		domains := domainsForGateway(manifest, gatewayID)
		remoteContext, cancel := context.WithTimeout(ctx, 20*time.Second)
		snapshot, err := i.Remote.Discover(remoteContext, gateway, domains)
		cancel()

		gatewayReady := gatewayCondition(gateway, snapshot, err, len(domains) > 0, now)
		controlReady := i.controlCondition(ctx, gateway, snapshot, err, now)
		report.Gateways[gatewayID] = GatewayResult{
			Snapshot:  snapshot,
			RemoteErr: err,
			Conditions: []Condition{
				validCondition(now),
				controlReady,
				gatewayReady,
			},
		}
	}

	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		gateway := manifest.Gateways[route.Gateway]
		gatewayResult := report.Gateways[route.Gateway]
		originReady := i.originCondition(route, now)
		dnsReady := dnsCondition(route, gateway, gatewayResult, now)
		gatewayReady := findCondition(gatewayResult.Conditions, "GatewayReady")
		controlReady := findCondition(gatewayResult.Conditions, "ControlReady")
		ready := aggregateReady(now, controlReady, dnsReady, originReady, gatewayReady)
		report.Routes[routeID] = RouteResult{
			Conditions: []Condition{
				validCondition(now),
				controlReady,
				dnsReady,
				originReady,
				gatewayReady,
				ready,
			},
		}
	}

	return report
}

func (i *Inspector) originCondition(route config.Route, now time.Time) Condition {
	requestURL := url.URL{
		Scheme: "http",
		Host:   net.JoinHostPort(route.Origin.Host, strconv.Itoa(route.Origin.Port)),
		Path:   route.Health.Path,
	}
	request, err := http.NewRequest(http.MethodGet, requestURL.String(), nil)
	if err != nil {
		return condition("OriginReady", StatusFalse, "RequestInvalid", err.Error(), now)
	}
	response, err := i.HTTPClient.Do(request)
	if err != nil {
		return condition("OriginReady", StatusFalse, "ProbeFailed", err.Error(), now)
	}
	response.Body.Close()
	if !route.AcceptsStatus(response.StatusCode) {
		return condition("OriginReady", StatusFalse, "UnexpectedStatus", fmt.Sprintf("HTTP %d is not accepted", response.StatusCode), now)
	}
	return condition("OriginReady", StatusTrue, "ProbeSucceeded", fmt.Sprintf("HTTP %d from %s", response.StatusCode, requestURL.String()), now)
}

func gatewayCondition(gateway config.Gateway, snapshot remote.Snapshot, err error, expectPublicListeners bool, now time.Time) Condition {
	if err != nil {
		return condition("GatewayReady", StatusUnknown, "SSHDiscoveryFailed", err.Error(), now)
	}
	if snapshot.OSID != "ubuntu" || snapshot.OSVersion != "24.04" || snapshot.Arch != "x86_64" {
		return condition("GatewayReady", StatusFalse, "UnsupportedOS", fmt.Sprintf("remote OS %q is not supported", snapshot.OSID), now)
	}
	if !snapshot.Systemd {
		return condition("GatewayReady", StatusFalse, "SystemdUnavailable", "systemd is not running", now)
	}
	if !snapshot.OneCatOwned && (snapshot.CaddyInstalled || snapshot.FRPSInstalled || snapshot.ForeignConflict) {
		return condition("GatewayReady", StatusFalse, "OwnerConflict", "Caddy or frps exists without OneCat ownership", now)
	}
	if !snapshot.CaddyInstalled || !snapshot.FRPSInstalled {
		return condition("GatewayReady", StatusFalse, "ComponentsAbsent", fmt.Sprintf("%s %s; Caddy/frps and listeners are not fully ready", snapshot.OSID, snapshot.OSVersion), now)
	}
	if !snapshot.CaddyActive || !snapshot.FRPSActive || !snapshot.Listeners[gateway.Control.Port] || !snapshot.Listeners[8080] {
		return condition("GatewayReady", StatusFalse, "ComponentsNotReady", "managed services or listeners are not fully ready", now)
	}
	if expectPublicListeners && (!snapshot.Listeners[80] || !snapshot.Listeners[443]) {
		return condition("GatewayReady", StatusFalse, "ComponentsNotReady", "managed services or listeners are not fully ready", now)
	}
	return condition("GatewayReady", StatusTrue, "ComponentsReady", fmt.Sprintf("%s %s (%s) components are active", snapshot.OSID, snapshot.OSVersion, snapshot.Arch), now)
}

func (i *Inspector) controlCondition(ctx context.Context, gateway config.Gateway, snapshot remote.Snapshot, err error, now time.Time) Condition {
	address := net.JoinHostPort(gateway.ControlAddress(), strconv.Itoa(gateway.Control.Port))
	if _, parseErr := netip.ParseAddr(gateway.ControlAddress()); parseErr != nil {
		lookupContext, cancel := context.WithTimeout(ctx, 3*time.Second)
		resolved, lookupErr := i.LookupHost(lookupContext, gateway.ControlAddress())
		cancel()
		if lookupErr != nil {
			return condition("ControlReady", StatusFalse, "ControlAddressUnresolved", lookupErr.Error(), now)
		}
		if !matchesDeclaredAddresses(resolved, gateway.Public) {
			return condition("ControlReady", StatusFalse, "ControlAddressMismatch", fmt.Sprintf("%s resolves to %s, not the declared gateway addresses", gateway.ControlAddress(), printableAddresses(resolved)), now)
		}
	}
	if err != nil {
		return condition("ControlReady", StatusUnknown, "SSHDiscoveryFailed", err.Error(), now)
	}
	if !snapshot.FRPSInstalled {
		return condition("ControlReady", StatusFalse, "FRPSAbsent", fmt.Sprintf("frps is not installed; planned serverAddr is %s", address), now)
	}
	if !snapshot.Listeners[gateway.Control.Port] {
		return condition("ControlReady", StatusFalse, "ControlNotListening", fmt.Sprintf("remote port %d is not listening", gateway.Control.Port), now)
	}
	return condition("ControlReady", StatusUnknown, "TLSNotProbed", fmt.Sprintf("%s listens; authenticated TLS requires a runtime probe", address), now)
}

func matchesDeclaredAddresses(actual []string, public config.Public) bool {
	if len(actual) == 0 {
		return false
	}
	allowed := make(map[netip.Addr]struct{}, 2)
	for _, value := range []string{public.IPv4, public.IPv6} {
		if value == "" {
			continue
		}
		address, err := netip.ParseAddr(value)
		if err == nil {
			allowed[address] = struct{}{}
		}
	}
	for _, value := range actual {
		address, err := netip.ParseAddr(value)
		if err != nil {
			return false
		}
		if _, ok := allowed[address]; !ok {
			return false
		}
	}
	return true
}

func dnsCondition(route config.Route, gateway config.Gateway, gatewayResult GatewayResult, now time.Time) Condition {
	if gatewayResult.RemoteErr != nil {
		return condition("DNSReady", StatusUnknown, "GatewayDiscoveryFailed", gatewayResult.RemoteErr.Error(), now)
	}
	for _, domain := range route.Domains {
		result, ok := gatewayResult.Snapshot.DNS[domain]
		if !ok || result.Nameserver == "" {
			return condition("DNSReady", StatusFalse, "AuthoritativeDNSUnavailable", fmt.Sprintf("no authoritative DNS result for %s", domain), now)
		}
		if !exactAddresses(result.AuthoritativeA, []string{gateway.Public.IPv4}) {
			return condition("DNSReady", StatusFalse, "IPv4Mismatch", fmt.Sprintf("%s authoritative A is %s; expected %s", domain, printableAddresses(result.AuthoritativeA), gateway.Public.IPv4), now)
		}
		expectedIPv6 := []string(nil)
		if gateway.Public.IPv6 != "" {
			expectedIPv6 = []string{gateway.Public.IPv6}
		}
		if !exactAddresses(result.AuthoritativeAAAA, expectedIPv6) {
			return condition("DNSReady", StatusFalse, "IPv6Mismatch", fmt.Sprintf("%s authoritative AAAA is %s", domain, printableAddresses(result.AuthoritativeAAAA)), now)
		}
	}
	return condition("DNSReady", StatusTrue, "AuthoritativeDNSMatched", fmt.Sprintf("%s matches the declared gateway addresses", strings.Join(route.Domains, ",")), now)
}

func aggregateReady(now time.Time, conditions ...Condition) Condition {
	for _, item := range conditions {
		if item.Status == StatusFalse {
			return condition("Ready", StatusFalse, "DependenciesNotReady", item.Type+" is False", now)
		}
	}
	for _, item := range conditions {
		if item.Status == StatusUnknown {
			return condition("Ready", StatusUnknown, "DependenciesUnknown", item.Type+" is Unknown", now)
		}
	}
	return condition("Ready", StatusTrue, "DiscoveryChecksReady", "all discovery conditions are True", now)
}

func validCondition(now time.Time) Condition {
	return condition("Valid", StatusTrue, "ManifestValid", "manifest passed strict validation", now)
}

func condition(kind, status, reason, message string, now time.Time) Condition {
	return Condition{Type: kind, Status: status, Reason: reason, Message: message, ObservedAt: now}
}

func findCondition(conditions []Condition, kind string) Condition {
	for _, item := range conditions {
		if item.Type == kind {
			return item
		}
	}
	panic("missing condition: " + kind)
}

func domainsForGateway(manifest *config.Manifest, gatewayID string) []string {
	var domains []string
	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		if route.Gateway == gatewayID {
			domains = append(domains, route.Domains...)
		}
	}
	sort.Strings(domains)
	return domains
}

func exactAddresses(actual, expected []string) bool {
	if len(actual) != len(expected) {
		return false
	}
	actualCopy := append([]string(nil), actual...)
	expectedCopy := append([]string(nil), expected...)
	sort.Strings(actualCopy)
	sort.Strings(expectedCopy)
	for index := range actualCopy {
		if actualCopy[index] != expectedCopy[index] {
			return false
		}
	}
	return true
}

func printableAddresses(addresses []string) string {
	if len(addresses) == 0 {
		return "<none>"
	}
	return strings.Join(addresses, ",")
}
