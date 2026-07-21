package remote

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/monshunter/onecat/internal/config"
)

var stagePathPattern = regexp.MustCompile(`^/var/tmp/onecat-stage\.[A-Za-z0-9]+$`)

const (
	askPassModeEnv   = "ONECAT_INTERNAL_SSH_ASKPASS"
	askPassSecretEnv = "ONECAT_INTERNAL_SSH_PASSWORD"
)

const discoveryScript = `set -eu

fact() {
  printf 'fact\t%s\t%s\n' "$1" "$2"
}

control_port=$(printf '%s' "$1" | base64 -d)
shift
case "$control_port" in ''|*[!0-9]*) echo "invalid control port" >&2; exit 2;; esac
[ "$control_port" -ge 1 ] && [ "$control_port" -le 65535 ] || { echo "invalid control port" >&2; exit 2; }

join_lines() {
  awk 'NF { if (seen++) printf ","; printf "%s", $0 } END { printf "\n" }'
}

os_id=unknown
os_version=unknown
if [ -r /etc/os-release ]; then
  . /etc/os-release
  os_id=${ID:-unknown}
  os_version=${VERSION_ID:-unknown}
fi

fact os_id "$os_id"
fact os_version "$os_version"
fact arch "$(uname -m)"

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  fact systemd 1
else
  fact systemd 0
fi

for binary in caddy frps; do
  if command -v "$binary" >/dev/null 2>&1 || [ -x "/usr/local/lib/onecat/bin/$binary" ]; then
    fact "${binary}_installed" 1
  else
    fact "${binary}_installed" 0
  fi
done

if [ -d /etc/onecat ]; then
  fact onecat_owned 1
else
  fact onecat_owned 0
fi

foreign_conflict=0
if [ ! -d /etc/onecat ]; then
  for existing in /etc/caddy /etc/frp /etc/systemd/system/caddy.service /etc/systemd/system/frps.service /etc/systemd/system/onecat-caddy.service /etc/systemd/system/onecat-frps.service; do
    [ ! -e "$existing" ] || foreign_conflict=1
  done
  id onecat >/dev/null 2>&1 && foreign_conflict=1
fi
fact foreign_conflict "$foreign_conflict"

if [ -r /etc/onecat/gateway-id ]; then
  fact gateway_id "$(tr -d '\r\n' < /etc/onecat/gateway-id)"
fi

for service in onecat-caddy onecat-frps; do
  if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet "$service.service"; then
    fact "${service#onecat-}_active" 1
  else
    fact "${service#onecat-}_active" 0
  fi
done

for entry in \
  frps_config:/etc/onecat/frps.toml \
  caddy_config:/etc/onecat/Caddyfile \
  frp_token:/etc/onecat/secrets/frp.token \
  ca_certificate:/etc/onecat/pki/ca.crt \
  frps_certificate:/etc/onecat/pki/frps.crt \
  frps_key:/etc/onecat/pki/frps.key \
  frps_unit:/etc/systemd/system/onecat-frps.service \
  caddy_unit:/etc/systemd/system/onecat-caddy.service \
  frps_binary:/usr/local/lib/onecat/bin/frps \
  caddy_binary:/usr/local/lib/onecat/bin/caddy
do
  name=${entry%%:*}
  file=${entry#*:}
  if [ -f "$file" ] && command -v sha256sum >/dev/null 2>&1; then
    fact "hash_$name" "$(sha256sum "$file" | awk '{print $1}')"
  fi
done

for port in 80 443 "$control_port" 8080; do
  if command -v ss >/dev/null 2>&1 && ss -H -ltn "sport = :$port" 2>/dev/null | grep -q .; then
    fact "listener_$port" 1
  else
    fact "listener_$port" 0
  fi
done

for encoded_domain in "$@"; do
  domain=$(printf '%s' "$encoded_domain" | base64 -d)
  if ! command -v dig >/dev/null 2>&1; then
    printf 'dns\t%s\t\t\t\t\t\n' "$domain"
    continue
  fi

  zone=$domain
  ns=
  while [ -n "$zone" ]; do
    ns=$(dig +time=3 +tries=1 +short SOA "$zone" 2>/dev/null | awk 'NF >= 7 { print $1; exit }' || true)
    [ -z "$ns" ] || break
    case "$zone" in
      *.*) zone=${zone#*.} ;;
      *) break ;;
    esac
  done
  recursive_a=$(dig +time=3 +tries=1 +noall +answer A "$domain" 2>/dev/null | awk '$4 == "A" { print $5 }' | sort -u | join_lines || true)
  recursive_aaaa=$(dig +time=3 +tries=1 +noall +answer AAAA "$domain" 2>/dev/null | awk '$4 == "AAAA" { print $5 }' | sort -u | join_lines || true)
  authoritative_a=
  authoritative_aaaa=
  if [ -n "$ns" ]; then
    authoritative_a=$(dig +time=3 +tries=1 +noall +answer "@$ns" A "$domain" 2>/dev/null | awk '$4 == "A" { print $5 }' | sort -u | join_lines || true)
    authoritative_aaaa=$(dig +time=3 +tries=1 +noall +answer "@$ns" AAAA "$domain" 2>/dev/null | awk '$4 == "AAAA" { print $5 }' | sort -u | join_lines || true)
  fi
  printf 'dns\t%s\t%s\t%s\t%s\t%s\t%s\n' \
    "$domain" "$ns" "$authoritative_a" "$authoritative_aaaa" "$recursive_a" "$recursive_aaaa"
done
`

type Client struct {
	Path        string
	AskPassPath string
}

func WriteAskPassIfRequested(output io.Writer) bool {
	if os.Getenv(askPassModeEnv) != "1" {
		return false
	}
	fmt.Fprintln(output, os.Getenv(askPassSecretEnv))
	return true
}

type Snapshot struct {
	OSID            string
	OSVersion       string
	Arch            string
	Systemd         bool
	CaddyInstalled  bool
	FRPSInstalled   bool
	CaddyActive     bool
	FRPSActive      bool
	ForeignConflict bool
	OneCatOwned     bool
	GatewayID       string
	Listeners       map[int]bool
	Hashes          map[string]string
	DNS             map[string]DNSResult
}

type DNSResult struct {
	Nameserver        string
	AuthoritativeA    []string
	AuthoritativeAAAA []string
	RecursiveA        []string
	RecursiveAAAA     []string
}

type UploadFile struct {
	Name string
	Mode int64
	Data []byte
}

func (c Client) Discover(ctx context.Context, gateway config.Gateway, domains []string) (Snapshot, error) {
	if err := validateSteadyStateSSH(gateway); err != nil {
		return Snapshot{}, err
	}
	sshPath := c.Path
	if sshPath == "" {
		var err error
		sshPath, err = exec.LookPath("ssh")
		if err != nil {
			return Snapshot{}, errors.New("find system ssh: executable not found")
		}
	}

	args := sshArguments(gateway, true, "sh", "-s", "--")
	args = append(args, base64.StdEncoding.EncodeToString([]byte(strconv.Itoa(gateway.Control.Port))))
	for _, domain := range domains {
		args = append(args, base64.StdEncoding.EncodeToString([]byte(domain)))
	}

	command := exec.CommandContext(ctx, sshPath, args...)
	command.Env = sshEnvironment(gateway)
	command.Stdin = strings.NewReader(discoveryScript)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return Snapshot{}, fmt.Errorf("ssh discovery failed: %s", message)
	}

	return parseSnapshot(string(output), domains)
}

func (c Client) RunScript(ctx context.Context, gateway config.Gateway, privileged bool, script string, arguments ...string) (string, error) {
	if err := validateSteadyStateSSH(gateway); err != nil {
		return "", err
	}
	sshPath, err := c.sshPath()
	if err != nil {
		return "", err
	}
	args := sshArguments(gateway, privileged, "sh", "-s", "--")
	for _, argument := range arguments {
		args = append(args, base64.StdEncoding.EncodeToString([]byte(argument)))
	}
	command := exec.CommandContext(ctx, sshPath, args...)
	command.Env = sshEnvironment(gateway)
	command.Stdin = strings.NewReader(script)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		message := strings.TrimSpace(strings.Join([]string{stderr.String(), stdout.String()}, "\n"))
		if message == "" {
			message = err.Error()
		}
		return "", fmt.Errorf("SSH script failed: %s", message)
	}
	return stdout.String(), nil
}

func (c Client) RunScriptWithPassword(ctx context.Context, gateway config.Gateway, password string, script string, arguments ...string) (string, error) {
	sshPath, err := c.sshPath()
	if err != nil {
		return "", err
	}
	askPassPath := c.AskPassPath
	if askPassPath == "" {
		askPassPath, err = os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate onecat askpass helper: %w", err)
		}
	}
	args := passwordSSHArguments(gateway, "sh", "-s", "--")
	for _, argument := range arguments {
		args = append(args, base64.StdEncoding.EncodeToString([]byte(argument)))
	}
	command := exec.CommandContext(ctx, sshPath, args...)
	command.Env = passwordSSHEnvironment(gateway, askPassPath, password)
	command.Stdin = strings.NewReader(script)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		message := strings.TrimSpace(strings.Join([]string{stderr.String(), stdout.String()}, "\n"))
		if message == "" {
			message = err.Error()
		}
		return "", fmt.Errorf("SSH password bootstrap failed: %s", message)
	}
	return stdout.String(), nil
}

func (c Client) Upload(ctx context.Context, gateway config.Gateway, remoteDirectory string, files []UploadFile) error {
	if err := validateSteadyStateSSH(gateway); err != nil {
		return err
	}
	if !stagePathPattern.MatchString(remoteDirectory) {
		return fmt.Errorf("refuse upload to invalid stage path %q", remoteDirectory)
	}
	archive, err := tarGzip(files)
	if err != nil {
		return err
	}
	sshPath, err := c.sshPath()
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, sshPath, sshArguments(gateway, false, "tar", "-xzf", "-", "-C", remoteDirectory)...)
	command.Env = sshEnvironment(gateway)
	command.Stdin = bytes.NewReader(archive)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("SSH upload failed: %s", message)
	}
	return nil
}

func (c Client) sshPath() (string, error) {
	if c.Path != "" {
		return c.Path, nil
	}
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		return "", errors.New("find system ssh: executable not found")
	}
	return sshPath, nil
}

func validateSteadyStateSSH(gateway config.Gateway) error {
	if gateway.SSH.Bootstrap != nil && gateway.SSH.ManagedIdentityFile == "" {
		return errors.New("managed SSH identity is not initialized; run onecat apply with the bootstrap password environment variable set")
	}
	return nil
}

func sshArguments(gateway config.Gateway, privileged bool, remoteCommand ...string) []string {
	args := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10",
		"-p", strconv.Itoa(gateway.SSH.Port),
	}
	if identityFile := gateway.SSH.EffectiveIdentityFile(); identityFile != "" {
		args = append(args, "-o", "IdentitiesOnly=yes", "-i", identityFile)
	}
	args = append(args, gateway.SSH.User+"@"+gateway.SSH.Host)
	if privileged && gateway.SSH.User != "root" {
		args = append(args, "sudo", "-n")
	}
	return append(args, remoteCommand...)
}

func passwordSSHArguments(gateway config.Gateway, remoteCommand ...string) []string {
	args := []string{
		"-o", "BatchMode=no",
		"-o", "ConnectTimeout=10",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "PreferredAuthentications=password",
		"-o", "PubkeyAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-o", "NumberOfPasswordPrompts=1",
		"-p", strconv.Itoa(gateway.SSH.Port),
		gateway.SSH.User + "@" + gateway.SSH.Host,
	}
	return append(args, remoteCommand...)
}

func sshEnvironment(gateway config.Gateway) []string {
	passwordEnv := ""
	if gateway.SSH.Bootstrap != nil {
		passwordEnv = gateway.SSH.Bootstrap.PasswordEnv
	}
	return filteredEnvironment(passwordEnv, askPassModeEnv, askPassSecretEnv, "SSH_ASKPASS", "SSH_ASKPASS_REQUIRE")
}

func passwordSSHEnvironment(gateway config.Gateway, askPassPath, password string) []string {
	environment := sshEnvironment(gateway)
	return append(environment,
		askPassModeEnv+"=1",
		askPassSecretEnv+"="+password,
		"SSH_ASKPASS="+askPassPath,
		"SSH_ASKPASS_REQUIRE=force",
	)
}

func filteredEnvironment(names ...string) []string {
	blocked := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name != "" {
			blocked[name] = struct{}{}
		}
	}
	environment := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if _, remove := blocked[name]; !remove {
			environment = append(environment, entry)
		}
	}
	return environment
}

func tarGzip(files []UploadFile) ([]byte, error) {
	var buffer bytes.Buffer
	gzipWriter := gzip.NewWriter(&buffer)
	tarWriter := tar.NewWriter(gzipWriter)
	for _, file := range files {
		cleanName := path.Clean(file.Name)
		if cleanName == "." || cleanName != file.Name || strings.HasPrefix(cleanName, "../") || path.IsAbs(cleanName) {
			return nil, fmt.Errorf("invalid upload file name %q", file.Name)
		}
		header := &tar.Header{
			Name: cleanName,
			Mode: file.Mode,
			Size: int64(len(file.Data)),
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			return nil, fmt.Errorf("archive %s: %w", file.Name, err)
		}
		if _, err := tarWriter.Write(file.Data); err != nil {
			return nil, fmt.Errorf("archive %s: %w", file.Name, err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		return nil, fmt.Errorf("close tar archive: %w", err)
	}
	if err := gzipWriter.Close(); err != nil {
		return nil, fmt.Errorf("close gzip archive: %w", err)
	}
	return buffer.Bytes(), nil
}

func parseSnapshot(output string, expectedDomains []string) (Snapshot, error) {
	snapshot := Snapshot{
		Listeners: make(map[int]bool),
		DNS:       make(map[string]DNSResult),
		Hashes:    make(map[string]string),
	}
	expected := make(map[string]struct{}, len(expectedDomains))
	for _, domain := range expectedDomains {
		expected[domain] = struct{}{}
	}

	for lineNumber, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		switch fields[0] {
		case "fact":
			if len(fields) != 3 {
				return Snapshot{}, fmt.Errorf("parse SSH discovery line %d: malformed fact", lineNumber+1)
			}
			if err := setFact(&snapshot, fields[1], fields[2]); err != nil {
				return Snapshot{}, fmt.Errorf("parse SSH discovery line %d: %w", lineNumber+1, err)
			}
		case "dns":
			if len(fields) != 7 {
				return Snapshot{}, fmt.Errorf("parse SSH discovery line %d: malformed DNS result", lineNumber+1)
			}
			domain := fields[1]
			if _, ok := expected[domain]; !ok {
				return Snapshot{}, fmt.Errorf("parse SSH discovery line %d: unexpected domain %q", lineNumber+1, domain)
			}
			if _, exists := snapshot.DNS[domain]; exists {
				return Snapshot{}, fmt.Errorf("parse SSH discovery line %d: duplicate domain %q", lineNumber+1, domain)
			}
			snapshot.DNS[domain] = DNSResult{
				Nameserver:        strings.TrimSuffix(fields[2], "."),
				AuthoritativeA:    splitList(fields[3]),
				AuthoritativeAAAA: splitList(fields[4]),
				RecursiveA:        splitList(fields[5]),
				RecursiveAAAA:     splitList(fields[6]),
			}
		default:
			return Snapshot{}, fmt.Errorf("parse SSH discovery line %d: unknown record type %q", lineNumber+1, fields[0])
		}
	}

	for _, domain := range expectedDomains {
		if _, ok := snapshot.DNS[domain]; !ok {
			return Snapshot{}, fmt.Errorf("parse SSH discovery: missing DNS result for %q", domain)
		}
	}
	return snapshot, nil
}

func setFact(snapshot *Snapshot, name, value string) error {
	switch name {
	case "os_id":
		snapshot.OSID = value
	case "os_version":
		snapshot.OSVersion = value
	case "arch":
		snapshot.Arch = value
	case "systemd":
		return setBool(&snapshot.Systemd, name, value)
	case "caddy_installed":
		return setBool(&snapshot.CaddyInstalled, name, value)
	case "frps_installed":
		return setBool(&snapshot.FRPSInstalled, name, value)
	case "onecat_owned":
		return setBool(&snapshot.OneCatOwned, name, value)
	case "foreign_conflict":
		return setBool(&snapshot.ForeignConflict, name, value)
	case "caddy_active":
		return setBool(&snapshot.CaddyActive, name, value)
	case "frps_active":
		return setBool(&snapshot.FRPSActive, name, value)
	case "gateway_id":
		snapshot.GatewayID = value
	default:
		if strings.HasPrefix(name, "hash_") {
			snapshot.Hashes[strings.TrimPrefix(name, "hash_")] = value
			return nil
		}
		if strings.HasPrefix(name, "listener_") {
			port, err := strconv.Atoi(strings.TrimPrefix(name, "listener_"))
			if err != nil {
				return fmt.Errorf("invalid listener fact %q", name)
			}
			var listening bool
			if err := setBool(&listening, name, value); err != nil {
				return err
			}
			snapshot.Listeners[port] = listening
			return nil
		}
		return fmt.Errorf("unknown fact %q", name)
	}
	return nil
}

func setBool(target *bool, name, value string) error {
	switch value {
	case "0":
		*target = false
	case "1":
		*target = true
	default:
		return fmt.Errorf("fact %q has invalid boolean %q", name, value)
	}
	return nil
}

func splitList(value string) []string {
	if value == "" {
		return nil
	}
	return strings.Split(value, ",")
}
