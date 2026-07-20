package apply

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/localstate"
	"github.com/monshunter/onecat/internal/remote"
)

func Logs(ctx context.Context, manifest *config.Manifest, resource string, lines int, client remote.Client, output io.Writer) error {
	if lines < 1 || lines > 1000 {
		return errors.New("log line count must be between 1 and 1000")
	}
	parts := strings.SplitN(resource, "/", 2)
	if len(parts) != 2 || parts[1] == "" {
		return fmt.Errorf("resource must be gateway/<id> or route/<id>")
	}
	mode, resourceID := parts[0], parts[1]
	var gatewayID string
	var domains []string
	switch mode {
	case "gateway":
		if _, ok := manifest.Gateways[resourceID]; !ok {
			return fmt.Errorf("gateway %q does not exist in manifest", resourceID)
		}
		gatewayID = resourceID
	case "route":
		route, ok := manifest.Routes[resourceID]
		if !ok {
			return fmt.Errorf("route %q does not exist in manifest", resourceID)
		}
		gatewayID = route.Gateway
		domains = route.Domains
	default:
		return fmt.Errorf("resource must be gateway/<id> or route/<id>")
	}

	gateway := manifest.Gateways[gatewayID]
	remoteDomains := domains
	if len(remoteDomains) == 0 {
		remoteDomains = []string{"-"}
	}
	for _, remoteDomain := range remoteDomains {
		remoteLogs, err := client.RunScript(ctx, gateway, true, logsScript, mode, remoteDomain, fmt.Sprint(lines))
		if err != nil {
			return err
		}
		header := resource
		if mode == "route" && len(remoteDomains) > 1 {
			header += " domain=" + remoteDomain
		}
		fmt.Fprintf(output, "== remote %s ==\n%s", header, remoteLogs)
		if !strings.HasSuffix(remoteLogs, "\n") {
			fmt.Fprintln(output)
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	paths := localstate.ForHome(home, gatewayID)
	for _, logPath := range []string{paths.StderrLog, paths.StdoutLog} {
		content, readErr := tailLines(logPath, lines)
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			return readErr
		}
		fmt.Fprintf(output, "== local %s ==\n%s", logPath, content)
		if !strings.HasSuffix(content, "\n") {
			fmt.Fprintln(output)
		}
	}
	return nil
}

func tailLines(path string, count int) (string, error) {
	const maxRead = int64(2 << 20)
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	offset := info.Size() - maxRead
	if offset < 0 {
		offset = 0
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxRead))
	if err != nil {
		return "", err
	}
	if offset > 0 {
		if firstNewline := strings.IndexByte(string(data), '\n'); firstNewline >= 0 {
			data = data[firstNewline+1:]
		}
	}
	lines := strings.Split(string(data), "\n")
	trailingNewline := len(lines) > 0 && lines[len(lines)-1] == ""
	if trailingNewline {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	result := strings.Join(lines, "\n")
	if trailingNewline && result != "" {
		result += "\n"
	}
	return result, nil
}
