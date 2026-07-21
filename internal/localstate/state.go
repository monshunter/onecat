package localstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/monshunter/onecat/internal/config"
)

type Paths struct {
	Root              string
	Cache             string
	Bin               string
	FRPCBinary        string
	OneCatBinary      string
	Gateway           string
	FRPCConfig        string
	CACertificate     string
	ServerCertificate string
	Secrets           string
	Token             string
	CAKey             string
	ServerKey         string
	State             string
	ManagedManifest   string
	Provenance        string
	Lock              string
	LaunchAgent       string
	ReconcileAgent    string
	StdoutLog         string
	StderrLog         string
	ReconcileLog      string
	SSHDirectory      string
	SSHPrivateKey     string
	SSHPublicKey      string
}

func LoadManagedManifests(home string) (*config.Manifest, error) {
	stateDirectory := filepath.Join(home, ".onecat", "state", "manifests")
	entries, err := os.ReadDir(stateDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return &config.Manifest{Version: config.CurrentVersion, Gateways: map[string]config.Gateway{}, Routes: map[string]config.Route{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read managed manifests: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	merged := &config.Manifest{Version: config.CurrentVersion, Gateways: map[string]config.Gateway{}, Routes: map[string]config.Route{}}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		gatewayID := strings.TrimSuffix(entry.Name(), ".yaml")
		manifest, err := config.Load(filepath.Join(stateDirectory, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("load managed gateway %q: %w", gatewayID, err)
		}
		if len(manifest.Gateways) != 1 {
			return nil, fmt.Errorf("managed gateway %q must contain exactly one gateway", gatewayID)
		}
		gateway, ok := manifest.Gateways[gatewayID]
		if !ok {
			return nil, fmt.Errorf("managed gateway %q contains a different gateway ID", gatewayID)
		}
		if _, exists := merged.Gateways[gatewayID]; exists {
			return nil, fmt.Errorf("duplicate managed gateway %q", gatewayID)
		}
		merged.Gateways[gatewayID] = gateway
		for routeID, route := range manifest.Routes {
			if route.Gateway != gatewayID {
				return nil, fmt.Errorf("managed route %q belongs to gateway %q, expected %q", routeID, route.Gateway, gatewayID)
			}
			if _, exists := merged.Routes[routeID]; exists {
				return nil, fmt.Errorf("duplicate managed route %q", routeID)
			}
			merged.Routes[routeID] = route
		}
	}
	if len(merged.Gateways) > 0 {
		if err := merged.Validate(); err != nil {
			return nil, fmt.Errorf("validate managed resources: %w", err)
		}
	}
	return merged, nil
}

type lockOwner struct {
	PID       int       `json:"pid"`
	CreatedAt time.Time `json:"created_at"`
}

func ForHome(home, gatewayID string) Paths {
	root := filepath.Join(home, ".onecat")
	state := filepath.Join(root, "state")
	sshDirectory := filepath.Join(root, ".ssh", gatewayID)
	return Paths{
		Root:              root,
		Cache:             filepath.Join(root, "cache"),
		Bin:               filepath.Join(root, "bin"),
		FRPCBinary:        filepath.Join(root, "bin", "frpc"),
		OneCatBinary:      filepath.Join(root, "bin", "onecat"),
		Gateway:           filepath.Join(root, "gateways", gatewayID),
		FRPCConfig:        filepath.Join(root, "gateways", gatewayID, "frpc.toml"),
		CACertificate:     filepath.Join(root, "gateways", gatewayID, "ca.crt"),
		ServerCertificate: filepath.Join(root, "gateways", gatewayID, "frps.crt"),
		Secrets:           filepath.Join(root, "secrets", gatewayID),
		Token:             filepath.Join(root, "secrets", gatewayID, "frp.token"),
		CAKey:             filepath.Join(root, "secrets", gatewayID, "gateway-ca.key"),
		ServerKey:         filepath.Join(root, "secrets", gatewayID, "frps.key"),
		State:             state,
		ManagedManifest:   filepath.Join(state, "manifests", gatewayID+".yaml"),
		Provenance:        filepath.Join(state, "gateways", gatewayID+".json"),
		Lock:              filepath.Join(state, "locks", gatewayID),
		LaunchAgent:       filepath.Join(home, "Library", "LaunchAgents", "dev.onecat.frpc."+gatewayID+".plist"),
		ReconcileAgent:    filepath.Join(home, "Library", "LaunchAgents", "dev.onecat.reconcile."+gatewayID+".plist"),
		StdoutLog:         filepath.Join(root, "logs", "frpc-"+gatewayID+".stdout.log"),
		StderrLog:         filepath.Join(root, "logs", "frpc-"+gatewayID+".stderr.log"),
		ReconcileLog:      filepath.Join(root, "logs", "reconcile-"+gatewayID+".log"),
		SSHDirectory:      sshDirectory,
		SSHPrivateKey:     filepath.Join(sshDirectory, "id_ed25519"),
		SSHPublicKey:      filepath.Join(sshDirectory, "id_ed25519.pub"),
	}
}

func ResolveManagedIdentityFiles(home string, manifest *config.Manifest) error {
	for _, gatewayID := range manifest.GatewayIDs() {
		gateway := manifest.Gateways[gatewayID]
		if gateway.SSH.Bootstrap == nil {
			continue
		}
		paths := ForHome(home, gatewayID)
		privateInfo, privateErr := os.Stat(paths.SSHPrivateKey)
		publicInfo, publicErr := os.Stat(paths.SSHPublicKey)
		if errors.Is(privateErr, os.ErrNotExist) && errors.Is(publicErr, os.ErrNotExist) {
			continue
		}
		if privateErr != nil || publicErr != nil || !privateInfo.Mode().IsRegular() || !publicInfo.Mode().IsRegular() {
			return fmt.Errorf("gateway %q managed SSH identity is incomplete", gatewayID)
		}
		if privateInfo.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("gateway %q managed SSH private key permissions must not exceed 0600", gatewayID)
		}
		gateway.SSH.ManagedIdentityFile = paths.SSHPrivateKey
		manifest.Gateways[gatewayID] = gateway
	}
	return nil
}

func (p Paths) EnsureDirectories() error {
	directories := []struct {
		path string
		mode os.FileMode
	}{
		{p.Root, 0o700},
		{p.Cache, 0o755},
		{p.Bin, 0o755},
		{p.Gateway, 0o700},
		{p.Secrets, 0o700},
		{filepath.Dir(p.SSHDirectory), 0o700},
		{p.SSHDirectory, 0o700},
		{filepath.Join(p.State, "locks"), 0o700},
		{filepath.Dir(p.ManagedManifest), 0o700},
		{filepath.Dir(p.Provenance), 0o700},
		{filepath.Dir(p.LaunchAgent), 0o755},
		{filepath.Dir(p.StdoutLog), 0o700},
	}
	for _, directory := range directories {
		if err := os.MkdirAll(directory.path, directory.mode); err != nil {
			return fmt.Errorf("create %s: %w", directory.path, err)
		}
		if err := os.Chmod(directory.path, directory.mode); err != nil {
			return fmt.Errorf("set permissions on %s: %w", directory.path, err)
		}
	}
	return nil
}

func AcquireLock(path string) (func() error, error) {
	if err := os.Mkdir(path, 0o700); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("acquire apply lock: %w", err)
		}
		stale, inspectErr := staleLock(path)
		if inspectErr != nil {
			return nil, inspectErr
		}
		if !stale {
			return nil, fmt.Errorf("apply lock is held: %s", path)
		}
		if err := os.RemoveAll(path); err != nil {
			return nil, fmt.Errorf("remove stale apply lock: %w", err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			return nil, fmt.Errorf("reacquire apply lock: %w", err)
		}
	}
	owner, err := json.Marshal(lockOwner{PID: os.Getpid(), CreatedAt: time.Now().UTC()})
	if err != nil {
		return nil, err
	}
	if err := AtomicWrite(filepath.Join(path, "owner.json"), owner, 0o600); err != nil {
		_ = os.RemoveAll(path)
		return nil, err
	}
	return func() error {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("release apply lock: %w", err)
		}
		return nil
	}, nil
}

func AtomicWrite(destination string, data []byte, mode os.FileMode) error {
	if info, err := os.Lstat(destination); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refuse to replace symlink %s", destination)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", destination, err)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return fmt.Errorf("create parent directory for %s: %w", destination, err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".onecat-write-*")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", destination, err)
	}
	temporaryPath := temporary.Name()
	keep := false
	defer func() {
		temporary.Close()
		if !keep {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(mode); err != nil {
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return err
	}
	keep = true
	return nil
}

func CopyFile(source, destination string, mode os.FileMode) error {
	file, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open %s: %w", source, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 256<<20))
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}
	return AtomicWrite(destination, data, mode)
}

func staleLock(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, fmt.Errorf("inspect apply lock: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("apply lock path is not an owned directory: %s", path)
	}
	data, err := os.ReadFile(filepath.Join(path, "owner.json"))
	if err != nil {
		return time.Since(info.ModTime()) > 30*time.Minute, nil
	}
	var owner lockOwner
	if err := json.Unmarshal(data, &owner); err != nil || owner.PID <= 0 {
		return time.Since(info.ModTime()) > 30*time.Minute, nil
	}
	process, err := os.FindProcess(owner.PID)
	if err != nil {
		return true, nil
	}
	if err := process.Signal(syscall.Signal(0)); err != nil {
		return true, nil
	}
	return false, nil
}
