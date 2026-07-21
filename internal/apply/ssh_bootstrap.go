package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/localstate"
)

const installAuthorizedKeyScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
gateway_id=$(decode "$1")
key_line=$(decode "$2")
require_sudo=$(decode "$3")
case "$gateway_id" in ''|*[!a-z0-9-]*) echo "invalid gateway ID" >&2; exit 2;; esac
[ "$require_sudo" = 0 ] || [ "$require_sudo" = 1 ] || { echo "invalid sudo requirement" >&2; exit 2; }
if [ "$require_sudo" = 1 ]; then
  command -v sudo >/dev/null 2>&1 && sudo -n true || { echo "passwordless sudo is required" >&2; exit 3; }
fi
ssh_dir=$HOME/.ssh
authorized_keys=$ssh_dir/authorized_keys
[ ! -L "$ssh_dir" ] || { echo "refuse symlinked SSH directory" >&2; exit 4; }
install -d -m 0700 "$ssh_dir"
[ ! -L "$authorized_keys" ] || { echo "refuse symlinked authorized_keys" >&2; exit 4; }
touch "$authorized_keys"
chmod 0600 "$authorized_keys"
temporary=$(mktemp "$ssh_dir/authorized_keys.onecat.XXXXXXXX")
trap 'rm -f "$temporary"' EXIT
marker="onecat:gateway=$gateway_id"
awk -v marker="$marker" '$NF != marker { print }' "$authorized_keys" > "$temporary"
printf '%s\n' "$key_line" >> "$temporary"
chmod 0600 "$temporary"
mv -f "$temporary" "$authorized_keys"
trap - EXIT
`

const revokeAuthorizedKeyScript = `set -eu
decode() { printf '%s' "$1" | base64 -d; }
gateway_id=$(decode "$1")
case "$gateway_id" in ''|*[!a-z0-9-]*) echo "invalid gateway ID" >&2; exit 2;; esac
ssh_dir=$HOME/.ssh
authorized_keys=$ssh_dir/authorized_keys
[ -e "$authorized_keys" ] || exit 0
[ ! -L "$ssh_dir" ] && [ ! -L "$authorized_keys" ] || { echo "refuse symlinked SSH authorization path" >&2; exit 4; }
temporary=$(mktemp "$ssh_dir/authorized_keys.onecat.XXXXXXXX")
trap 'rm -f "$temporary"' EXIT
marker="onecat:gateway=$gateway_id"
awk -v marker="$marker" '$NF != marker { print }' "$authorized_keys" > "$temporary"
chmod 0600 "$temporary"
mv -f "$temporary" "$authorized_keys"
trap - EXIT
`

func (r *Runner) prepareSSHIdentities(ctx context.Context, manifest *config.Manifest) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	if err := localstate.ResolveManagedIdentityFiles(home, manifest); err != nil {
		return err
	}
	for _, gatewayID := range manifest.GatewayIDs() {
		gateway := manifest.Gateways[gatewayID]
		if gateway.SSH.Bootstrap == nil || gateway.SSH.ManagedIdentityFile != "" {
			continue
		}
		paths := localstate.ForHome(home, gatewayID)
		if err := r.ensureManagedSSHIdentity(ctx, gatewayID, &gateway, paths); err != nil {
			return fmt.Errorf("bootstrap SSH gateway/%s: %w", gatewayID, err)
		}
		manifest.Gateways[gatewayID] = gateway
	}
	return nil
}

func (r *Runner) ensureManagedSSHIdentity(ctx context.Context, gatewayID string, gateway *config.Gateway, paths localstate.Paths) error {
	passwordEnv := gateway.SSH.Bootstrap.PasswordEnv
	if err := paths.EnsureDirectories(); err != nil {
		return err
	}
	releaseLock, err := localstate.AcquireLock(paths.Lock)
	if err != nil {
		return err
	}
	defer func() { _ = releaseLock() }()

	if privateInfo, privateErr := os.Stat(paths.SSHPrivateKey); privateErr == nil {
		publicInfo, publicErr := os.Stat(paths.SSHPublicKey)
		if publicErr != nil || !privateInfo.Mode().IsRegular() || !publicInfo.Mode().IsRegular() {
			return errors.New("managed SSH identity is incomplete")
		}
		gateway.SSH.ManagedIdentityFile = paths.SSHPrivateKey
		return nil
	} else if !errors.Is(privateErr, os.ErrNotExist) {
		return fmt.Errorf("inspect managed SSH private key: %w", privateErr)
	}
	if _, publicErr := os.Stat(paths.SSHPublicKey); !errors.Is(publicErr, os.ErrNotExist) {
		if publicErr == nil {
			return errors.New("managed SSH identity is incomplete")
		}
		return fmt.Errorf("inspect managed SSH public key: %w", publicErr)
	}
	password, exists := os.LookupEnv(passwordEnv)
	if !exists || password == "" {
		return fmt.Errorf("environment variable %q is not set or is empty", passwordEnv)
	}
	if strings.ContainsAny(password, "\r\n\x00") {
		return fmt.Errorf("environment variable %q contains an unsupported newline or NUL", passwordEnv)
	}

	stage, err := os.MkdirTemp(paths.SSHDirectory, ".bootstrap-*")
	if err != nil {
		return fmt.Errorf("create SSH bootstrap stage: %w", err)
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0o700); err != nil {
		return fmt.Errorf("secure SSH bootstrap stage: %w", err)
	}
	candidate := filepath.Join(stage, "id_ed25519")
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		return errors.New("find system ssh-keygen: executable not found")
	}
	comment := "onecat:gateway=" + gatewayID
	if output, err := exec.CommandContext(ctx, keygen, "-q", "-t", "ed25519", "-N", "", "-C", comment, "-f", candidate).CombinedOutput(); err != nil {
		return fmt.Errorf("generate managed SSH identity: %w: %s", err, strings.TrimSpace(string(output)))
	}
	privateKey, err := os.ReadFile(candidate)
	if err != nil {
		return fmt.Errorf("read generated SSH private key: %w", err)
	}
	publicKey, err := os.ReadFile(candidate + ".pub")
	if err != nil {
		return fmt.Errorf("read generated SSH public key: %w", err)
	}
	fields := strings.Fields(string(publicKey))
	if len(fields) < 2 || fields[0] != "ssh-ed25519" {
		return errors.New("generated SSH public key is not Ed25519")
	}
	authorizedLine := strings.Join([]string{
		"no-agent-forwarding,no-port-forwarding,no-pty,no-user-rc,no-X11-forwarding",
		fields[0], fields[1], comment,
	}, " ")
	requireSudo := "0"
	if gateway.SSH.User != "root" {
		requireSudo = "1"
	}
	if _, err := r.SSH.RunScriptWithPassword(ctx, *gateway, password, installAuthorizedKeyScript, gatewayID, authorizedLine, requireSudo); err != nil {
		return err
	}
	revoke := func() {
		revokeContext, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = r.SSH.RunScriptWithPassword(revokeContext, *gateway, password, revokeAuthorizedKeyScript, gatewayID)
	}
	if err := localstate.AtomicWrite(paths.SSHPrivateKey, privateKey, 0o600); err != nil {
		revoke()
		return fmt.Errorf("commit managed SSH private key: %w", err)
	}
	if err := localstate.AtomicWrite(paths.SSHPublicKey, []byte(fields[0]+" "+fields[1]+" "+comment+"\n"), 0o644); err != nil {
		_ = os.Remove(paths.SSHPrivateKey)
		revoke()
		return fmt.Errorf("commit managed SSH public key: %w", err)
	}
	gateway.SSH.ManagedIdentityFile = paths.SSHPrivateKey
	if _, err := r.SSH.RunScript(ctx, *gateway, true, "set -eu\n:\n"); err != nil {
		gateway.SSH.ManagedIdentityFile = ""
		_ = os.Remove(paths.SSHPrivateKey)
		_ = os.Remove(paths.SSHPublicKey)
		revoke()
		return fmt.Errorf("verify managed SSH identity: %w", err)
	}
	if r.Output != nil {
		fmt.Fprintf(r.Output, "ssh/%s                  bootstrapped\n", gatewayID)
	}
	return nil
}
