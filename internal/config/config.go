package config

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const CurrentVersion = 1

var (
	resourceIDPattern  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)
	domainLabelPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)
	userPattern        = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	environmentPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

	reservedIPv4 = mustPrefixes(
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"172.16.0.0/12",
		"192.0.0.0/24",
		"192.0.2.0/24",
		"192.168.0.0/16",
		"198.18.0.0/15",
		"198.51.100.0/24",
		"203.0.113.0/24",
		"224.0.0.0/4",
		"240.0.0.0/4",
	)
	reservedIPv6 = mustPrefixes(
		"::/128",
		"::1/128",
		"fc00::/7",
		"fe80::/10",
		"2001:db8::/32",
		"ff00::/8",
	)
)

type Manifest struct {
	Version  int                `yaml:"version"`
	Gateways map[string]Gateway `yaml:"gateways"`
	Routes   map[string]Route   `yaml:"routes"`
}

type Gateway struct {
	SSH      SSH     `yaml:"ssh"`
	Control  Control `yaml:"control"`
	Public   Public  `yaml:"public"`
	Platform string  `yaml:"platform"`
}

type SSH struct {
	Host                string        `yaml:"host"`
	Port                int           `yaml:"port,omitempty"`
	User                string        `yaml:"user"`
	IdentityFile        string        `yaml:"identity_file,omitempty"`
	Bootstrap           *SSHBootstrap `yaml:"bootstrap,omitempty"`
	ManagedIdentityFile string        `yaml:"-"`
}

type SSHBootstrap struct {
	PasswordEnv string `yaml:"password_env"`
}

func (s SSH) EffectiveIdentityFile() string {
	if s.ManagedIdentityFile != "" {
		return s.ManagedIdentityFile
	}
	return s.IdentityFile
}

type Control struct {
	Address string `yaml:"address,omitempty"`
	Port    int    `yaml:"port,omitempty"`
}

type Public struct {
	IPv4 string `yaml:"ipv4"`
	IPv6 string `yaml:"ipv6,omitempty"`
}

type Route struct {
	Gateway string   `yaml:"gateway"`
	Domains []string `yaml:"domains"`
	Origin  Origin   `yaml:"origin"`
	Health  Health   `yaml:"health,omitempty"`
}

type Origin struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
}

type Health struct {
	Path            string `yaml:"path,omitempty"`
	SuccessStatuses []int  `yaml:"success_statuses,omitempty"`
}

func Load(path string) (*Manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open manifest: %w", err)
	}
	defer f.Close()

	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)

	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("decode manifest: multiple YAML documents are not allowed")
		}
		return nil, fmt.Errorf("decode manifest: %w", err)
	}

	manifest.applyDefaults()
	if err := manifest.normalizeIdentityFiles(); err != nil {
		return nil, err
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	return &manifest, nil
}

func (m *Manifest) Validate() error {
	var problems []string
	if m.Version != CurrentVersion {
		problems = append(problems, fmt.Sprintf("version must be %d", CurrentVersion))
	}
	if len(m.Gateways) == 0 {
		problems = append(problems, "gateways must contain at least one gateway")
	}
	gatewayIDs := sortedKeys(m.Gateways)
	for _, id := range gatewayIDs {
		gateway := m.Gateways[id]
		prefix := fmt.Sprintf("gateway %q", id)
		if !validResourceID(id) {
			problems = append(problems, prefix+": invalid resource ID")
		}
		if !validHost(gateway.SSH.Host) {
			problems = append(problems, prefix+": ssh.host must be an IP address or lowercase hostname")
		}
		if !validPort(gateway.SSH.Port) {
			problems = append(problems, prefix+": ssh.port must be between 1 and 65535")
		}
		if !userPattern.MatchString(gateway.SSH.User) {
			problems = append(problems, prefix+": ssh.user is invalid")
		}
		if gateway.SSH.Bootstrap != nil {
			if gateway.SSH.IdentityFile != "" {
				problems = append(problems, prefix+": ssh.identity_file and ssh.bootstrap are mutually exclusive")
			}
			if !environmentPattern.MatchString(gateway.SSH.Bootstrap.PasswordEnv) {
				problems = append(problems, prefix+": ssh.bootstrap.password_env must be an environment variable name")
			}
		}
		if !validPort(gateway.Control.Port) {
			problems = append(problems, prefix+": control.port must be between 1 and 65535")
		}
		ipv4, err := netip.ParseAddr(gateway.Public.IPv4)
		if err != nil || !ipv4.Is4() || isReserved(ipv4, reservedIPv4) {
			problems = append(problems, prefix+": public.ipv4 must be a routable public IPv4 address")
		}
		var ipv6 netip.Addr
		if gateway.Public.IPv6 != "" {
			ipv6, err = netip.ParseAddr(gateway.Public.IPv6)
			if err != nil || !ipv6.Is6() || isReserved(ipv6, reservedIPv6) {
				problems = append(problems, prefix+": public.ipv6 must be a routable public IPv6 address")
			}
		}
		if gateway.Control.Address != "" {
			if !validHost(gateway.Control.Address) {
				problems = append(problems, prefix+": control.address must be an IP address or lowercase hostname")
			} else if address, parseErr := netip.ParseAddr(gateway.Control.Address); parseErr == nil && address != ipv4 && address != ipv6 {
				problems = append(problems, prefix+": control.address IP must equal public.ipv4 or public.ipv6")
			}
		}
		if gateway.Platform != "debian-systemd" {
			problems = append(problems, prefix+`: platform must be "debian-systemd"`)
		}
	}

	ownedDomains := make(map[string]string)
	routeIDs := sortedKeys(m.Routes)
	for _, id := range routeIDs {
		route := m.Routes[id]
		prefix := fmt.Sprintf("route %q", id)
		if !validResourceID(id) {
			problems = append(problems, prefix+": invalid resource ID")
		}
		if _, ok := m.Gateways[route.Gateway]; !ok {
			problems = append(problems, prefix+fmt.Sprintf(": gateway %q does not exist", route.Gateway))
		}
		if len(route.Domains) == 0 {
			problems = append(problems, prefix+": domains must not be empty")
		}
		for _, domain := range route.Domains {
			if !validDomain(domain, true) {
				problems = append(problems, prefix+fmt.Sprintf(": invalid domain %q", domain))
				continue
			}
			if owner, exists := ownedDomains[domain]; exists {
				problems = append(problems, prefix+fmt.Sprintf(": domain %q is already owned by route %q", domain, owner))
			} else {
				ownedDomains[domain] = id
			}
		}
		if route.Origin.Host != "127.0.0.1" && route.Origin.Host != "localhost" {
			problems = append(problems, prefix+`: origin.host must be "127.0.0.1" or "localhost"`)
		}
		if !validPort(route.Origin.Port) {
			problems = append(problems, prefix+": origin.port must be between 1 and 65535")
		}
		if !strings.HasPrefix(route.Health.Path, "/") {
			problems = append(problems, prefix+": health.path must start with /")
		}
		seenStatuses := make(map[int]struct{})
		for _, status := range route.Health.SuccessStatuses {
			if status < 100 || status > 599 {
				problems = append(problems, prefix+fmt.Sprintf(": invalid health success status %d", status))
			}
			if _, exists := seenStatuses[status]; exists {
				problems = append(problems, prefix+fmt.Sprintf(": duplicate health success status %d", status))
			}
			seenStatuses[status] = struct{}{}
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("invalid manifest:\n- %s", strings.Join(problems, "\n- "))
	}
	return nil
}

func (m *Manifest) GatewayIDs() []string {
	return sortedKeys(m.Gateways)
}

func (m *Manifest) RouteIDs() []string {
	return sortedKeys(m.Routes)
}

func (m *Manifest) MarshalGateway(gatewayID string) ([]byte, error) {
	gateway, ok := m.Gateways[gatewayID]
	if !ok {
		return nil, fmt.Errorf("gateway %q does not exist", gatewayID)
	}
	subset := Manifest{
		Version:  m.Version,
		Gateways: map[string]Gateway{gatewayID: gateway},
		Routes:   make(map[string]Route),
	}
	for routeID, route := range m.Routes {
		if route.Gateway == gatewayID {
			subset.Routes[routeID] = route
		}
	}
	data, err := yaml.Marshal(&subset)
	if err != nil {
		return nil, fmt.Errorf("marshal gateway manifest: %w", err)
	}
	return data, nil
}

func (g Gateway) ControlAddress() string {
	if g.Control.Address != "" {
		return g.Control.Address
	}
	return g.Public.IPv4
}

func (p Public) Addresses() []string {
	addresses := []string{p.IPv4}
	if p.IPv6 != "" {
		addresses = append(addresses, p.IPv6)
	}
	return addresses
}

func (r Route) AcceptsStatus(status int) bool {
	for _, accepted := range r.Health.SuccessStatuses {
		if status == accepted {
			return true
		}
	}
	return false
}

func (m *Manifest) applyDefaults() {
	for id, gateway := range m.Gateways {
		if gateway.SSH.Port == 0 {
			gateway.SSH.Port = 22
		}
		if gateway.Control.Port == 0 {
			gateway.Control.Port = 7000
		}
		m.Gateways[id] = gateway
	}
	for id, route := range m.Routes {
		if route.Health.Path == "" {
			route.Health.Path = "/"
		}
		if len(route.Health.SuccessStatuses) == 0 {
			route.Health.SuccessStatuses = make([]int, 0, 200)
			for status := 200; status <= 399; status++ {
				route.Health.SuccessStatuses = append(route.Health.SuccessStatuses, status)
			}
		}
		m.Routes[id] = route
	}
}

func (m *Manifest) normalizeIdentityFiles() error {
	for _, id := range sortedKeys(m.Gateways) {
		gateway := m.Gateways[id]
		path := gateway.SSH.IdentityFile
		if path == "" {
			continue
		}
		if strings.HasPrefix(path, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("invalid manifest:\n- gateway %q: resolve ssh.identity_file: %w", id, err)
			}
			path = filepath.Join(home, strings.TrimPrefix(path, "~/"))
		} else if !filepath.IsAbs(path) {
			return fmt.Errorf("invalid manifest:\n- gateway %q: ssh.identity_file must be absolute or start with ~/", id)
		}
		path = filepath.Clean(path)
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("invalid manifest:\n- gateway %q: ssh.identity_file: %w", id, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("invalid manifest:\n- gateway %q: ssh.identity_file is not a regular file", id)
		}
		gateway.SSH.IdentityFile = path
		m.Gateways[id] = gateway
	}
	return nil
}

func validResourceID(value string) bool {
	return len(value) <= 63 && resourceIDPattern.MatchString(value)
}

func validHost(value string) bool {
	if address, err := netip.ParseAddr(value); err == nil {
		return !address.IsUnspecified()
	}
	return validDomain(value, false)
}

func validDomain(value string, requireDot bool) bool {
	if value == "" || len(value) > 253 || value != strings.ToLower(value) || strings.HasSuffix(value, ".") {
		return false
	}
	labels := strings.Split(value, ".")
	if requireDot && len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || !domainLabelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

func validPort(port int) bool {
	return port >= 1 && port <= 65535
}

func isReserved(address netip.Addr, prefixes []netip.Prefix) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func mustPrefixes(values ...string) []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefixes = append(prefixes, netip.MustParsePrefix(value))
	}
	return prefixes
}

func sortedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
