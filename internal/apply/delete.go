package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"time"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/localstate"
)

func (r *Runner) DeleteGateway(ctx context.Context, gatewayID string, gateway config.Gateway, timeout time.Duration, purge bool) error {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return fmt.Errorf("delete currently supports darwin/arm64, running on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	deleteContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	paths := localstate.ForHome(home, gatewayID)
	releaseLock, err := localstate.AcquireLock(paths.Lock)
	if err != nil {
		return err
	}
	defer func() { _ = releaseLock() }()

	ownerToken, err := randomToken(18)
	if err != nil {
		return err
	}
	if _, err := r.SSH.RunScript(deleteContext, gateway, true, acquireRemoteLockScript, gatewayID, ownerToken); err != nil {
		return err
	}
	stage := "/var/tmp/onecat-stage.unallocated"
	cleanupPending := true
	defer func() {
		if !cleanupPending {
			return
		}
		cleanupContext, cleanupCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cleanupCancel()
		_, _ = r.SSH.RunScript(cleanupContext, gateway, true, cleanupRemoteScript, stage, gatewayID, ownerToken)
	}()
	stage, err = r.prepareRemoteStage(deleteContext, gateway)
	if err != nil {
		return err
	}
	purgeArgument := "0"
	if purge {
		purgeArgument = "1"
	}
	if _, err := r.SSH.RunScript(deleteContext, gateway, true, deleteGatewayScript, gatewayID, ownerToken, purgeArgument); err != nil {
		return err
	}
	if _, err := r.SSH.RunScript(deleteContext, gateway, true, cleanupRemoteScript, stage, gatewayID, ownerToken); err != nil {
		return err
	}
	cleanupPending = false
	if purge && gateway.SSH.Bootstrap != nil && gateway.SSH.ManagedIdentityFile != "" {
		if _, err := r.SSH.RunScript(deleteContext, gateway, false, revokeAuthorizedKeyScript, gatewayID); err != nil {
			return fmt.Errorf("revoke managed SSH identity: %w", err)
		}
	}
	if err := removeLocalGatewayState(gatewayID, paths, purge); err != nil {
		return err
	}
	fmt.Fprintf(r.Output, "gateway/%s              deleted\n", gatewayID)
	if purge {
		fmt.Fprintf(r.Output, "gateway/%s identity     purged\n", gatewayID)
	} else {
		fmt.Fprintf(r.Output, "gateway/%s identity     retained for recovery\n", gatewayID)
	}
	return nil
}

func removeLocalGatewayState(gatewayID string, paths localstate.Paths, purge bool) error {
	_ = bootout(gatewayID)
	reconcileLabel := "dev.onecat.reconcile." + gatewayID
	_ = unloadLaunchAgent(reconcileLabel)
	for _, path := range []string{paths.LaunchAgent, paths.ReconcileAgent, paths.FRPCConfig, paths.ManagedManifest, paths.Provenance} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}
	if !purge {
		return nil
	}
	for _, path := range []string{paths.Gateway, paths.Secrets, paths.SSHDirectory, paths.StdoutLog, paths.StderrLog, paths.ReconcileLog} {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("purge %s: %w", path, err)
		}
	}
	return nil
}

func unloadLaunchAgent(label string) error {
	target := "gui/" + strconv.Itoa(os.Getuid()) + "/" + label
	return exec.Command("/bin/launchctl", "bootout", target).Run()
}
