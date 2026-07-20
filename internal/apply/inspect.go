package apply

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/discovery"
	"github.com/monshunter/onecat/internal/localstate"
	"github.com/monshunter/onecat/internal/remote"
	"github.com/monshunter/onecat/internal/render"
)

type RuntimeVerification struct {
	Control error
	Tunnel  error
	TLS     error
	HTTPS   error
	Message string
}

type DiffEntry struct {
	Resource string
	Action   string
	Reason   string
}

func VerifyGateway(ctx context.Context, manifest *config.Manifest, gatewayID string, client remote.Client) RuntimeVerification {
	home, err := os.UserHomeDir()
	if err != nil {
		return RuntimeVerification{Control: err, Tunnel: err, TLS: err, HTTPS: err}
	}
	paths := localstate.ForHome(home, gatewayID)
	ca, err := os.ReadFile(paths.CACertificate)
	if err != nil {
		return RuntimeVerification{Control: err, Tunnel: err, TLS: err, HTTPS: err}
	}
	gateway := manifest.Gateways[gatewayID]
	result := RuntimeVerification{}
	result.Control = probeControlTLS(ctx, gateway, ca, render.ServerName(gatewayID))
	result.Tunnel = probeTunnelOnce(ctx, client, manifest, gatewayID)
	var certificateMessages []string
	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		if route.Gateway != gatewayID {
			continue
		}
		for _, domain := range route.Domains {
			for addressIndex, publicAddress := range gateway.Public.Addresses() {
				certificate, tlsErr := probePublicTLS(ctx, publicAddress, domain)
				if tlsErr != nil && result.TLS == nil {
					result.TLS = fmt.Errorf("%s via %s: %w", domain, publicAddress, tlsErr)
				}
				if certificate != nil && addressIndex == 0 {
					certificateMessages = append(certificateMessages, fmt.Sprintf("%s issuer=%s expires=%s", domain, certificate.Issuer.CommonName, certificate.NotAfter.UTC().Format(time.RFC3339)))
				}
				if httpsErr := probePublicRoute(ctx, publicAddress, domain, route); httpsErr != nil && result.HTTPS == nil {
					result.HTTPS = fmt.Errorf("%s via %s: %w", domain, publicAddress, httpsErr)
				}
			}
		}
	}
	result.Message = strings.Join(certificateMessages, "; ")
	return result
}

func ManagedDiff(manifest *config.Manifest, report discovery.Report) ([]DiffEntry, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var entries []DiffEntry
	for _, gatewayID := range manifest.GatewayIDs() {
		manifestBytes, err := manifest.MarshalGateway(gatewayID)
		if err != nil {
			return nil, err
		}
		result := report.Gateways[gatewayID]
		action, reason := gatewayDiff(localstate.ForHome(home, gatewayID), gatewayID, hashBytes(manifestBytes), result)
		entries = append(entries, DiffEntry{Resource: "gateway/" + gatewayID, Action: action, Reason: reason})
		for _, routeID := range manifest.RouteIDs() {
			if manifest.Routes[routeID].Gateway == gatewayID {
				entries = append(entries, DiffEntry{Resource: "route/" + routeID, Action: action, Reason: routeReason(action)})
			}
		}
	}
	orphans, err := orphanGateways(home, manifest)
	if err != nil {
		return nil, err
	}
	entries = append(entries, orphans...)
	return entries, nil
}

func gatewayDiff(paths localstate.Paths, gatewayID, manifestHash string, result discovery.GatewayResult) (string, string) {
	if result.RemoteErr != nil {
		return "UNKNOWN", "SSH discovery failed"
	}
	if !result.Snapshot.OneCatOwned {
		return "CREATE", "/etc/onecat is absent"
	}
	if result.Snapshot.GatewayID != gatewayID {
		return "CONFLICT", "remote gateway owner differs"
	}
	data, err := os.ReadFile(paths.Provenance)
	if err != nil {
		return "UPDATE", "local provenance is missing"
	}
	var state provenance
	if err := json.Unmarshal(data, &state); err != nil || state.Schema != 1 || state.Gateway != gatewayID {
		return "CONFLICT", "local provenance is invalid"
	}
	if state.ManifestSHA256 != manifestHash {
		return "UPDATE", "manifest changed since the last successful apply"
	}
	var drift []string
	for name, expected := range state.RemoteFiles {
		if result.Snapshot.Hashes[name] != expected {
			drift = append(drift, "remote:"+name)
		}
	}
	for filePath, expected := range state.LocalFiles {
		actual, hashErr := hashFile(filePath)
		if hashErr != nil || actual != expected {
			drift = append(drift, "local:"+filepath.Base(filePath))
		}
	}
	if !result.Snapshot.FRPSActive || !result.Snapshot.CaddyActive {
		drift = append(drift, "service-state")
	}
	if len(drift) > 0 {
		sort.Strings(drift)
		return "UPDATE", "drift: " + strings.Join(drift, ",")
	}
	return "UNCHANGED", "desired files and managed live state match"
}

func routeReason(action string) string {
	switch action {
	case "CREATE":
		return "OneCat route state is absent"
	case "UNCHANGED":
		return "gateway and route declaration match managed state"
	default:
		return "gateway reconciliation is required"
	}
}

func orphanGateways(home string, manifest *config.Manifest) ([]DiffEntry, error) {
	stateDirectory := filepath.Join(home, "Library", "Application Support", "OneCat", "state", "gateways")
	directoryEntries, err := os.ReadDir(stateDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []DiffEntry
	for _, entry := range directoryEntries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		gatewayID := strings.TrimSuffix(entry.Name(), ".json")
		if _, desired := manifest.Gateways[gatewayID]; desired {
			continue
		}
		entries = append(entries, DiffEntry{
			Resource: "gateway/" + gatewayID,
			Action:   "ORPHANED",
			Reason:   "managed gateway is absent from desired state; explicit delete required",
		})
	}
	return entries, nil
}

func probePublicTLS(ctx context.Context, publicIP, domain string) (*x509.Certificate, error) {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	connection, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(publicIP, "443"))
	if err != nil {
		return nil, err
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	tlsConnection := tls.Client(connection, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: domain})
	if err := tlsConnection.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	state := tlsConnection.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return nil, errors.New("public TLS endpoint returned no certificate")
	}
	return state.PeerCertificates[0], nil
}
