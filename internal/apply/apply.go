package apply

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/discovery"
	"github.com/monshunter/onecat/internal/localstate"
	"github.com/monshunter/onecat/internal/pki"
	"github.com/monshunter/onecat/internal/release"
	"github.com/monshunter/onecat/internal/remote"
	"github.com/monshunter/onecat/internal/render"
)

type Runner struct {
	SSH    remote.Client
	Output io.Writer
	Now    func() time.Time
}

type provenance struct {
	Schema         int               `json:"schema"`
	Gateway        string            `json:"gateway"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	CaddyVersion   string            `json:"caddy_version"`
	FRPVersion     string            `json:"frp_version"`
	RemoteFiles    map[string]string `json:"remote_files"`
	LocalFiles     map[string]string `json:"local_files"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

type desiredBundle struct {
	OneCatBinary []byte
	CaddyBinary  []byte
	FRPSBinary   []byte
	FRPCBinary   []byte
	Caddyfile    []byte
	FRPSConfig   []byte
	FRPCConfig   []byte
	FRPSUnit     []byte
	CaddyUnit    []byte
	FRPCPlist    []byte
	Reconcile    []byte
	Manifest     []byte
	RemoteFiles  map[string]string
	LocalFiles   map[string]string
}

type fileBackup struct {
	path   string
	data   []byte
	mode   os.FileMode
	exists bool
}

type remoteChangePlan struct {
	Gateway bool
	Routes  bool
}

var gatewayRemoteFileNames = []string{
	"caddy_binary",
	"frps_binary",
	"frps_config",
	"caddy_unit",
	"frps_unit",
	"frp_token",
	"ca_certificate",
	"frps_certificate",
	"frps_key",
}

func New(output io.Writer) *Runner {
	return &Runner{Output: output, Now: time.Now}
}

func (r *Runner) Apply(ctx context.Context, manifest *config.Manifest, timeout time.Duration, targets []config.ResourceRef) error {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return fmt.Errorf("apply currently supports darwin/arm64, running on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	applyContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := r.prepareSSHIdentities(applyContext, manifest); err != nil {
		return err
	}

	verificationManifest := selectApplyTargets(manifest, targets)
	inspector := discovery.New(r.SSH)
	initial := inspector.Inspect(applyContext, verificationManifest)
	for _, gatewayID := range manifest.GatewayIDs() {
		if err := validatePreflight(verificationManifest, gatewayID, initial); err != nil {
			return err
		}
	}

	for _, gatewayID := range manifest.GatewayIDs() {
		managedManifest, err := manifest.MarshalGateway(gatewayID)
		if err != nil {
			return err
		}
		if err := r.applyGateway(applyContext, manifest, verificationManifest, managedManifest, gatewayID, initial.Gateways[gatewayID], targets); err != nil {
			return fmt.Errorf("apply gateway/%s: %w", gatewayID, err)
		}
	}
	return nil
}

func (r *Runner) applyGateway(ctx context.Context, manifest, verificationManifest *config.Manifest, manifestBytes []byte, gatewayID string, initial discovery.GatewayResult, targets []config.ResourceRef) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	paths := localstate.ForHome(home, gatewayID)
	if err := paths.EnsureDirectories(); err != nil {
		return err
	}
	releaseLock, err := localstate.AcquireLock(paths.Lock)
	if err != nil {
		return err
	}
	defer func() { _ = releaseLock() }()

	gateway := manifest.Gateways[gatewayID]
	workDirectory, err := os.MkdirTemp("", "onecat-apply-*")
	if err != nil {
		return fmt.Errorf("create apply workspace: %w", err)
	}
	defer os.RemoveAll(workDirectory)

	ownerToken, err := randomToken(18)
	if err != nil {
		return err
	}
	if _, err := r.SSH.RunScript(ctx, gateway, true, acquireRemoteLockScript, gatewayID, ownerToken); err != nil {
		return err
	}
	stage := "/var/tmp/onecat-stage.unallocated"
	defer func() {
		cleanupContext, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = r.SSH.RunScript(cleanupContext, gateway, true, cleanupRemoteScript, stage, gatewayID, ownerToken)
	}()

	bundle, material, token, err := r.buildBundle(ctx, manifest, manifestBytes, gatewayID, paths, workDirectory)
	if err != nil {
		return err
	}
	manifestHash := hashBytes(manifestBytes)

	remoteChanges := planRemoteChanges(initial.Snapshot, bundle.RemoteFiles, material.Rotated)
	remoteChanged := remoteChanges.Gateway || remoteChanges.Routes
	clientFiles := map[string]string{
		paths.FRPCBinary:    bundle.LocalFiles[paths.FRPCBinary],
		paths.FRPCConfig:    bundle.LocalFiles[paths.FRPCConfig],
		paths.CACertificate: bundle.LocalFiles[paths.CACertificate],
		paths.LaunchAgent:   bundle.LocalFiles[paths.LaunchAgent],
		paths.Token:         bundle.LocalFiles[paths.Token],
	}
	maintenanceFiles := map[string]string{
		paths.OneCatBinary:    bundle.LocalFiles[paths.OneCatBinary],
		paths.ManagedManifest: bundle.LocalFiles[paths.ManagedManifest],
		paths.ReconcileAgent:  bundle.LocalFiles[paths.ReconcileAgent],
	}
	tokenChanged := initial.Snapshot.Hashes["frp_token"] != hashBytes(token)
	clientChanged := !localMatches(clientFiles) || material.Rotated || tokenChanged || !launchAgentLoaded("dev.onecat.frpc."+gatewayID)
	maintenanceChanged := !localMatches(maintenanceFiles) || !launchAgentLoaded("dev.onecat.reconcile."+gatewayID)
	localChanged := clientChanged || maintenanceChanged
	if !remoteChanged && !localChanged {
		if err := r.verifyRunning(ctx, verificationManifest, gatewayID, paths, material.CACertificate); err == nil {
			fmt.Fprintf(r.Output, "gateway/%s              unchanged\n", gatewayID)
			fmt.Fprintf(r.Output, "client/%s               unchanged\n", gatewayID)
			writeReadyRoutes(r.Output, manifest, gatewayID, targets)
			fmt.Fprintln(r.Output, "Applied: 0 changed")
			fmt.Fprintln(r.Output, "Result: READY")
			return nil
		}
	}
	if remoteChanged {
		stage, err = r.prepareRemoteStage(ctx, gateway)
		if err != nil {
			return err
		}
	}

	remoteProvenance := provenance{
		Schema:         1,
		Gateway:        gatewayID,
		ManifestSHA256: manifestHash,
		CaddyVersion:   "2.11.3",
		FRPVersion:     "0.70.0",
		RemoteFiles:    bundle.RemoteFiles,
		LocalFiles:     bundle.LocalFiles,
		UpdatedAt:      r.Now().UTC(),
	}
	provenanceBytes, err := json.MarshalIndent(remoteProvenance, "", "  ")
	if err != nil {
		return err
	}
	provenanceBytes = append(provenanceBytes, '\n')

	if remoteChanged {
		verifyPaths := render.FRPSPaths{
			Token:       filepath.Join(stage, "frp.token"),
			Certificate: filepath.Join(stage, "frps.crt"),
			Key:         filepath.Join(stage, "frps.key"),
		}
		files := []remote.UploadFile{
			{Name: "caddy", Mode: 0o755, Data: bundle.CaddyBinary},
			{Name: "Caddyfile", Mode: 0o640, Data: bundle.Caddyfile},
			{Name: "provenance.json", Mode: 0o640, Data: provenanceBytes},
		}
		if remoteChanges.Gateway {
			files = append(files,
				remote.UploadFile{Name: "frps", Mode: 0o755, Data: bundle.FRPSBinary},
				remote.UploadFile{Name: "frps.toml", Mode: 0o640, Data: bundle.FRPSConfig},
				remote.UploadFile{Name: "frps.verify.toml", Mode: 0o600, Data: render.FRPS(gateway, verifyPaths)},
				remote.UploadFile{Name: "frp.token", Mode: 0o600, Data: token},
				remote.UploadFile{Name: "ca.crt", Mode: 0o644, Data: material.CACertificate},
				remote.UploadFile{Name: "frps.crt", Mode: 0o644, Data: material.ServerCertificate},
				remote.UploadFile{Name: "frps.key", Mode: 0o600, Data: material.ServerKey},
				remote.UploadFile{Name: "onecat-frps.service", Mode: 0o644, Data: bundle.FRPSUnit},
				remote.UploadFile{Name: "onecat-caddy.service", Mode: 0o644, Data: bundle.CaddyUnit},
			)
		}
		files = append(files, remote.UploadFile{Name: "checksums.sha256", Mode: 0o600, Data: checksumFile(files)})
		if err := r.SSH.Upload(ctx, gateway, stage, files); err != nil {
			return err
		}
		if remoteChanges.Gateway {
			if _, err := r.SSH.RunScript(ctx, gateway, true, installGatewayScript, stage, gatewayID, ownerToken, strconv.Itoa(gateway.Control.Port)); err != nil {
				return err
			}
		}
	}
	if err := probeControlTLS(ctx, gateway, material.CACertificate, render.ServerName(gatewayID)); err != nil {
		return err
	}

	var rollbackLocal func() error
	installedLocal := false
	if clientChanged {
		rollbackLocal, installedLocal, err = installLocalClient(ctx, gatewayID, paths, workDirectory, bundle, token, material)
		if err != nil {
			return err
		}
	}
	rollbackNeeded := installedLocal
	defer func() {
		if rollbackNeeded {
			_ = rollbackLocal()
		}
	}()
	if err := waitForTunnel(ctx, r.SSH, verificationManifest, gatewayID); err != nil {
		return err
	}

	remoteRouteRollbackNeeded := false
	defer func() {
		if remoteRouteRollbackNeeded {
			rollbackContext, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, _ = r.SSH.RunScript(rollbackContext, gateway, true, rollbackCaddyScript, stage, gatewayID, ownerToken)
		}
	}()
	if remoteChanges.Routes {
		expectPublic := "0"
		if hasRoutesForGateway(manifest, gatewayID) {
			expectPublic = "1"
		}
		if _, err := r.SSH.RunScript(ctx, gateway, true, publishCaddyScript, stage, gatewayID, ownerToken, expectPublic); err != nil {
			return err
		}
		remoteRouteRollbackNeeded = true
	}
	if err := waitForPublicHTTPS(ctx, verificationManifest, gatewayID); err != nil {
		return err
	}
	if err := installReconcileAgent(ctx, gatewayID, paths, bundle.OneCatBinary, bundle.Manifest, bundle.Reconcile); err != nil {
		return err
	}
	localProvenance, err := json.MarshalIndent(remoteProvenance, "", "  ")
	if err != nil {
		return err
	}
	if err := localstate.AtomicWrite(paths.Provenance, append(localProvenance, '\n'), 0o600); err != nil {
		return err
	}
	rollbackNeeded = false
	remoteRouteRollbackNeeded = false

	changed := 0
	if remoteChanges.Gateway {
		changed++
		fmt.Fprintf(r.Output, "gateway/%s              configured\n", gatewayID)
	} else {
		fmt.Fprintf(r.Output, "gateway/%s              unchanged\n", gatewayID)
	}
	if localChanged || installedLocal {
		changed++
		fmt.Fprintf(r.Output, "client/%s               configured\n", gatewayID)
	} else {
		fmt.Fprintf(r.Output, "client/%s               unchanged\n", gatewayID)
	}
	writeReadyRoutes(r.Output, manifest, gatewayID, targets)
	fmt.Fprintf(r.Output, "Applied: %d changed\n", changed)
	fmt.Fprintln(r.Output, "Result: READY")
	return nil
}

func writeReadyRoutes(output io.Writer, manifest *config.Manifest, gatewayID string, targets []config.ResourceRef) {
	if targets == nil {
		for _, routeID := range manifest.RouteIDs() {
			if manifest.Routes[routeID].Gateway == gatewayID {
				fmt.Fprintf(output, "route/%s                 ready\n", routeID)
			}
		}
		return
	}
	for _, target := range targets {
		route, exists := manifest.Routes[target.Name]
		if target.Kind == "Route" && exists && route.Gateway == gatewayID {
			fmt.Fprintf(output, "route/%s                 ready\n", target.Name)
		}
	}
}

func selectApplyTargets(manifest *config.Manifest, targets []config.ResourceRef) *config.Manifest {
	if targets == nil {
		return manifest
	}
	selected := &config.Manifest{
		Version:  manifest.Version,
		Gateways: make(map[string]config.Gateway, len(manifest.Gateways)),
		Routes:   make(map[string]config.Route),
	}
	for gatewayID, gateway := range manifest.Gateways {
		selected.Gateways[gatewayID] = gateway
	}
	for _, target := range targets {
		if route, exists := manifest.Routes[target.Name]; target.Kind == "Route" && exists {
			selected.Routes[target.Name] = route
		}
	}
	return selected
}

func (r *Runner) buildBundle(ctx context.Context, manifest *config.Manifest, manifestBytes []byte, gatewayID string, paths localstate.Paths, workDirectory string) (desiredBundle, pki.Material, []byte, error) {
	executable, err := os.Executable()
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, fmt.Errorf("locate onecat executable: %w", err)
	}
	onecatBinary, err := os.ReadFile(executable)
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, fmt.Errorf("read onecat executable: %w", err)
	}
	frpcAsset, err := release.Lookup("frpc", "darwin", "arm64")
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}
	frpsAsset, err := release.Lookup("frps", "linux", "amd64")
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}
	caddyAsset, err := release.Lookup("caddy", "linux", "amd64")
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}
	frpcPath := filepath.Join(workDirectory, "frpc")
	frpsPath := filepath.Join(workDirectory, "frps")
	caddyPath := filepath.Join(workDirectory, "caddy")
	for _, item := range []struct {
		asset release.Asset
		path  string
	}{{frpcAsset, frpcPath}, {frpsAsset, frpsPath}, {caddyAsset, caddyPath}} {
		if err := item.asset.Materialize(ctx, paths.Cache, item.path); err != nil {
			return desiredBundle{}, pki.Material{}, nil, err
		}
	}
	frpcBinary, err := os.ReadFile(frpcPath)
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}
	frpsBinary, err := os.ReadFile(frpsPath)
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}
	caddyBinary, err := os.ReadFile(caddyPath)
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}

	token, err := ensureToken(paths.Token)
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}
	material, err := pki.Ensure(paths, gatewayID, render.ServerName(gatewayID), r.Now().UTC())
	if err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}
	frpsConfig := render.FRPS(manifest.Gateways[gatewayID], render.FRPSPaths{
		Token:       "/etc/onecat/secrets/frp.token",
		Certificate: "/etc/onecat/pki/frps.crt",
		Key:         "/etc/onecat/pki/frps.key",
	})
	bundle := desiredBundle{
		OneCatBinary: onecatBinary,
		CaddyBinary:  caddyBinary,
		FRPSBinary:   frpsBinary,
		FRPCBinary:   frpcBinary,
		Caddyfile:    render.Caddyfile(manifest, gatewayID),
		FRPSConfig:   frpsConfig,
		FRPCConfig:   render.FRPC(manifest, gatewayID, paths),
		FRPSUnit:     render.FRPSSystemdUnit(),
		CaddyUnit:    render.CaddySystemdUnit(),
		FRPCPlist:    render.FRPCLaunchAgent(gatewayID, paths),
		Reconcile:    render.ReconcileLaunchAgent(gatewayID, paths),
		Manifest:     append([]byte(nil), manifestBytes...),
	}
	bundle.RemoteFiles = map[string]string{
		"caddy_binary":     hashBytes(bundle.CaddyBinary),
		"frps_binary":      hashBytes(bundle.FRPSBinary),
		"caddy_config":     hashBytes(bundle.Caddyfile),
		"frps_config":      hashBytes(bundle.FRPSConfig),
		"caddy_unit":       hashBytes(bundle.CaddyUnit),
		"frps_unit":        hashBytes(bundle.FRPSUnit),
		"frp_token":        hashBytes(token),
		"ca_certificate":   hashBytes(material.CACertificate),
		"frps_certificate": hashBytes(material.ServerCertificate),
		"frps_key":         hashBytes(material.ServerKey),
	}
	bundle.LocalFiles = map[string]string{
		paths.OneCatBinary:    hashBytes(bundle.OneCatBinary),
		paths.FRPCBinary:      hashBytes(bundle.FRPCBinary),
		paths.FRPCConfig:      hashBytes(bundle.FRPCConfig),
		paths.CACertificate:   hashBytes(material.CACertificate),
		paths.Token:           hashBytes(token),
		paths.LaunchAgent:     hashBytes(bundle.FRPCPlist),
		paths.ReconcileAgent:  hashBytes(bundle.Reconcile),
		paths.ManagedManifest: hashBytes(bundle.Manifest),
	}
	if err := validateLocalBundle(ctx, workDirectory, bundle); err != nil {
		return desiredBundle{}, pki.Material{}, nil, err
	}
	return bundle, material, token, nil
}

func validateLocalBundle(ctx context.Context, workDirectory string, bundle desiredBundle) error {
	configCandidate := filepath.Join(workDirectory, "frpc.toml")
	if err := localstate.AtomicWrite(configCandidate, bundle.FRPCConfig, 0o600); err != nil {
		return err
	}
	command := exec.CommandContext(ctx, filepath.Join(workDirectory, "frpc"), "verify", "-c", configCandidate)
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("frpc candidate validation failed: %s", strings.TrimSpace(string(output)))
	}
	for name, candidate := range map[string][]byte{"frpc": bundle.FRPCPlist, "reconcile": bundle.Reconcile} {
		plutil := exec.CommandContext(ctx, "/usr/bin/plutil", "-lint", "-")
		plutil.Stdin = bytes.NewReader(candidate)
		if output, err := plutil.CombinedOutput(); err != nil {
			return fmt.Errorf("%s LaunchAgent validation failed: %s", name, strings.TrimSpace(string(output)))
		}
	}
	return nil
}

func (r *Runner) prepareRemoteStage(ctx context.Context, gateway config.Gateway) (string, error) {
	output, err := r.SSH.RunScript(ctx, gateway, false, prepareStageScript)
	if err != nil {
		return "", err
	}
	stage := strings.TrimSpace(output)
	if !strings.HasPrefix(stage, "/var/tmp/onecat-stage.") || strings.ContainsAny(stage, " \t\r\n") {
		return "", fmt.Errorf("remote returned invalid stage path %q", stage)
	}
	return stage, nil
}

func validatePreflight(manifest *config.Manifest, gatewayID string, report discovery.Report) error {
	gatewayResult := report.Gateways[gatewayID]
	if gatewayResult.RemoteErr != nil {
		return fmt.Errorf("gateway/%s SSH discovery failed: %w", gatewayID, gatewayResult.RemoteErr)
	}
	snapshot := gatewayResult.Snapshot
	if snapshot.OSID != "ubuntu" || snapshot.OSVersion != "24.04" || snapshot.Arch != "x86_64" || !snapshot.Systemd {
		return fmt.Errorf("gateway/%s must be Ubuntu x86_64 with systemd", gatewayID)
	}
	if snapshot.OneCatOwned && snapshot.GatewayID != gatewayID {
		return fmt.Errorf("OWNERSHIP_CONFLICT: gateway/%s reports owner %q", gatewayID, snapshot.GatewayID)
	}
	if !snapshot.OneCatOwned {
		if snapshot.CaddyInstalled || snapshot.FRPSInstalled || snapshot.ForeignConflict {
			return errors.New("OWNERSHIP_CONFLICT: Caddy or frps exists without OneCat provenance")
		}
		for _, port := range []int{80, 443, manifest.Gateways[gatewayID].Control.Port, 8080} {
			if snapshot.Listeners[port] {
				return fmt.Errorf("OWNERSHIP_CONFLICT: gateway TCP port %d is already listening", port)
			}
		}
	}
	control := findCondition(gatewayResult.Conditions, "ControlReady")
	if control.Reason == "ControlAddressUnresolved" || control.Reason == "ControlAddressMismatch" {
		return fmt.Errorf("gateway/%s %s=%s (%s): %s", gatewayID, control.Type, control.Status, control.Reason, control.Message)
	}
	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		if route.Gateway != gatewayID {
			continue
		}
		for _, required := range []string{"DNSReady", "OriginReady"} {
			item := findCondition(report.Routes[routeID].Conditions, required)
			if item.Status != discovery.StatusTrue {
				return fmt.Errorf("route/%s %s=%s (%s): %s", routeID, item.Type, item.Status, item.Reason, item.Message)
			}
		}
	}
	return nil
}

func probeControlTLS(ctx context.Context, gateway config.Gateway, caPEM []byte, serverName string) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return errors.New("parse gateway CA for control probe")
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	connection, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(gateway.ControlAddress(), strconv.Itoa(gateway.Control.Port)))
	if err != nil {
		return fmt.Errorf("CONTROL_DIRECT_CONNECT_FAILED: %w", err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(8 * time.Second))
	tlsConnection := tls.Client(connection, &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: serverName,
	})
	if err := tlsConnection.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("control TLS identity verification failed: %w", err)
	}
	return nil
}

func installLocalClient(ctx context.Context, gatewayID string, paths localstate.Paths, workDirectory string, bundle desiredBundle, token []byte, material pki.Material) (func() error, bool, error) {
	configCandidate := filepath.Join(workDirectory, "frpc.toml")
	if err := localstate.AtomicWrite(configCandidate, bundle.FRPCConfig, 0o600); err != nil {
		return nil, false, err
	}
	frpcCandidate := filepath.Join(workDirectory, "frpc")
	command := exec.CommandContext(ctx, frpcCandidate, "verify", "-c", configCandidate)
	if output, err := command.CombinedOutput(); err != nil {
		return nil, false, fmt.Errorf("frpc candidate validation failed: %s", strings.TrimSpace(string(output)))
	}
	plutil := exec.CommandContext(ctx, "/usr/bin/plutil", "-lint", "-")
	plutil.Stdin = strings.NewReader(string(bundle.FRPCPlist))
	if output, err := plutil.CombinedOutput(); err != nil {
		return nil, false, fmt.Errorf("LaunchAgent validation failed: %s", strings.TrimSpace(string(output)))
	}

	backups, err := backupFiles(paths.FRPCBinary, paths.FRPCConfig, paths.Token, paths.CACertificate, paths.LaunchAgent)
	if err != nil {
		return nil, false, err
	}
	rollback := func() error {
		_ = bootout(gatewayID)
		if err := restoreFiles(backups); err != nil {
			return err
		}
		if backups[len(backups)-1].exists {
			return bootstrap(paths.LaunchAgent)
		}
		return nil
	}

	if err := localstate.AtomicWrite(paths.Token, token, 0o600); err != nil {
		return nil, false, err
	}
	if err := localstate.AtomicWrite(paths.CACertificate, material.CACertificate, 0o644); err != nil {
		return nil, false, err
	}
	if err := localstate.AtomicWrite(paths.FRPCConfig, bundle.FRPCConfig, 0o600); err != nil {
		return nil, false, err
	}
	if err := localstate.AtomicWrite(paths.FRPCBinary, bundle.FRPCBinary, 0o755); err != nil {
		return nil, false, err
	}
	if err := localstate.AtomicWrite(paths.LaunchAgent, bundle.FRPCPlist, 0o600); err != nil {
		return nil, false, err
	}
	_ = bootout(gatewayID)
	if err := bootstrap(paths.LaunchAgent); err != nil {
		_ = rollback()
		return nil, false, err
	}
	return rollback, true, nil
}

func installReconcileAgent(ctx context.Context, gatewayID string, paths localstate.Paths, binary, manifest, plist []byte) error {
	if err := localstate.AtomicWrite(paths.OneCatBinary, binary, 0o755); err != nil {
		return err
	}
	if err := localstate.AtomicWrite(paths.ManagedManifest, manifest, 0o600); err != nil {
		return err
	}
	plutil := exec.CommandContext(ctx, "/usr/bin/plutil", "-lint", "-")
	plutil.Stdin = strings.NewReader(string(plist))
	if output, err := plutil.CombinedOutput(); err != nil {
		return fmt.Errorf("reconcile LaunchAgent validation failed: %s", strings.TrimSpace(string(output)))
	}
	if err := localstate.AtomicWrite(paths.ReconcileAgent, plist, 0o600); err != nil {
		return err
	}
	label := "dev.onecat.reconcile." + gatewayID
	_ = exec.CommandContext(ctx, "/bin/launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+label).Run()
	return bootstrap(paths.ReconcileAgent)
}

func waitForTunnel(ctx context.Context, client remote.Client, manifest *config.Manifest, gatewayID string) error {
	var lastErr error
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		lastErr = probeTunnelOnce(ctx, client, manifest, gatewayID)
		if lastErr == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("TUNNEL_ROUTE_FAILED: %w: %v", ctx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}

func probeTunnelOnce(ctx context.Context, client remote.Client, manifest *config.Manifest, gatewayID string) error {
	gateway := manifest.Gateways[gatewayID]
	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		if route.Gateway != gatewayID {
			continue
		}
		accepted := make([]string, 0, len(route.Health.SuccessStatuses))
		for _, status := range route.Health.SuccessStatuses {
			accepted = append(accepted, strconv.Itoa(status))
		}
		for _, domain := range route.Domains {
			if _, err := client.RunScript(ctx, gateway, false, tunnelProbeScript, domain, route.Health.Path, strings.Join(accepted, ",")); err != nil {
				return err
			}
		}
	}
	return nil
}

func waitForPublicHTTPS(ctx context.Context, manifest *config.Manifest, gatewayID string) error {
	gateway := manifest.Gateways[gatewayID]
	var lastErr error
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		allReady := true
		for _, routeID := range manifest.RouteIDs() {
			route := manifest.Routes[routeID]
			if route.Gateway != gatewayID {
				continue
			}
			for _, domain := range route.Domains {
				for _, publicAddress := range gateway.Public.Addresses() {
					if err := probePublicRoute(ctx, publicAddress, domain, route); err != nil {
						lastErr = err
						allReady = false
						break
					}
				}
				if !allReady {
					break
				}
			}
		}
		if allReady {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("HTTPS_UNHEALTHY: %w: %v", ctx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}

func probePublicRoute(ctx context.Context, publicIP, domain string, route config.Route) error {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dialContext context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(dialContext, network, net.JoinHostPort(publicIP, "443"))
		},
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, ServerName: domain},
		DisableKeepAlives: true,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+route.Health.Path, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if !route.AcceptsStatus(response.StatusCode) {
		return fmt.Errorf("https://%s returned HTTP %d", domain, response.StatusCode)
	}
	if response.TLS == nil || len(response.TLS.PeerCertificates) == 0 {
		return errors.New("HTTPS response has no peer certificate")
	}
	certificate := response.TLS.PeerCertificates[0]
	if err := certificate.VerifyHostname(domain); err != nil {
		return err
	}
	if time.Now().Before(certificate.NotBefore) || time.Now().After(certificate.NotAfter) {
		return errors.New("public certificate is outside its validity period")
	}
	if err := probeHTTPRedirect(ctx, publicIP, domain); err != nil {
		return err
	}
	return nil
}

func probeHTTPRedirect(ctx context.Context, publicIP, domain string) error {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dialContext context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(dialContext, network, net.JoinHostPort(publicIP, "80"))
		},
		DisableKeepAlives: true,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+domain+"/", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 300 || response.StatusCode > 399 || !strings.HasPrefix(response.Header.Get("Location"), "https://"+domain) {
		return fmt.Errorf("HTTP redirect is invalid: status=%d location=%q", response.StatusCode, response.Header.Get("Location"))
	}
	return nil
}

func (r *Runner) verifyRunning(ctx context.Context, manifest *config.Manifest, gatewayID string, paths localstate.Paths, ca []byte) error {
	gateway := manifest.Gateways[gatewayID]
	if err := probeControlTLS(ctx, gateway, ca, render.ServerName(gatewayID)); err != nil {
		return err
	}
	if err := waitForTunnel(ctx, r.SSH, manifest, gatewayID); err != nil {
		return err
	}
	return waitForPublicHTTPS(ctx, manifest, gatewayID)
}

func ensureToken(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		if len(data) < 32 {
			return nil, errors.New("existing frp token is unexpectedly short")
		}
		return data, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	token, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	data = []byte(token)
	if err := localstate.AtomicWrite(path, data, 0o600); err != nil {
		return nil, err
	}
	return data, nil
}

func randomToken(bytesCount int) (string, error) {
	data := make([]byte, bytesCount)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func checksumFile(files []remote.UploadFile) []byte {
	var lines []string
	for _, file := range files {
		lines = append(lines, hashBytes(file.Data)+"  "+file.Name)
	}
	sort.Strings(lines)
	return []byte(strings.Join(lines, "\n") + "\n")
}

func hashBytes(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func planRemoteChanges(snapshot remote.Snapshot, expected map[string]string, materialRotated bool) remoteChangePlan {
	if !snapshot.OneCatOwned || snapshot.GatewayID == "" {
		return remoteChangePlan{Gateway: true, Routes: true}
	}
	plan := remoteChangePlan{
		Gateway: materialRotated || !snapshot.FRPSActive,
		Routes:  !snapshot.CaddyActive || snapshot.Hashes["caddy_config"] != expected["caddy_config"],
	}
	for _, name := range gatewayRemoteFileNames {
		if snapshot.Hashes[name] != expected[name] {
			plan.Gateway = true
		}
	}
	return plan
}

func hasRoutesForGateway(manifest *config.Manifest, gatewayID string) bool {
	for _, route := range manifest.Routes {
		if route.Gateway == gatewayID {
			return true
		}
	}
	return false
}

func localMatches(expected map[string]string) bool {
	for path, hash := range expected {
		actual, err := hashFile(path)
		if err != nil || actual != hash {
			return false
		}
	}
	return true
}

func findCondition(conditions []discovery.Condition, kind string) discovery.Condition {
	for _, item := range conditions {
		if item.Type == kind {
			return item
		}
	}
	return discovery.Condition{Type: kind, Status: discovery.StatusUnknown, Reason: "MissingCondition", Message: "condition was not produced"}
}

func backupFiles(paths ...string) ([]fileBackup, error) {
	backups := make([]fileBackup, 0, len(paths))
	for _, path := range paths {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			backups = append(backups, fileBackup{path: path})
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("refuse to replace non-regular file %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		backups = append(backups, fileBackup{path: path, data: data, mode: info.Mode().Perm(), exists: true})
	}
	return backups, nil
}

func restoreFiles(backups []fileBackup) error {
	for _, backup := range backups {
		if backup.exists {
			if err := localstate.AtomicWrite(backup.path, backup.data, backup.mode); err != nil {
				return err
			}
		} else if err := os.Remove(backup.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func bootout(gatewayID string) error {
	label := "dev.onecat.frpc." + gatewayID
	return exec.Command("/bin/launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+label).Run()
}

func bootstrap(plist string) error {
	var lastOutput []byte
	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		lastOutput, lastErr = exec.Command("/bin/launchctl", "bootstrap", "gui/"+strconv.Itoa(os.Getuid()), plist).CombinedOutput()
		if lastErr == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("load LaunchAgent: %s", strings.TrimSpace(string(lastOutput)))
}

func launchAgentLoaded(label string) bool {
	target := "gui/" + strconv.Itoa(os.Getuid()) + "/" + label
	return exec.Command("/bin/launchctl", "print", target).Run() == nil
}
