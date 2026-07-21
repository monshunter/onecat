package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	applycmd "github.com/monshunter/onecat/internal/apply"
	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/discovery"
	"github.com/monshunter/onecat/internal/localstate"
	"github.com/monshunter/onecat/internal/remote"
)

func Run(ctx context.Context, args []string, stdout, stderr io.Writer, version string) int {
	if len(args) == 0 {
		writeUsage(stderr)
		return 2
	}

	switch args[0] {
	case "version":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "version does not accept arguments")
			return 2
		}
		fmt.Fprintf(stdout, "onecat %s\n", version)
		return 0
	case "validate":
		path, code := parseManifestFlags("validate", args[1:], stderr)
		if code >= 0 {
			return code
		}
		manifest, resources, _, err := loadDesired(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "resources valid: %d declared gateway(s), %d declared route(s); %d composed gateway(s), %d composed route(s)\n",
			len(resources.Gateways), len(resources.Routes), len(manifest.Gateways), len(manifest.Routes))
		return 0
	case "apply":
		path, timeout, code := parseApplyFlags(args[1:], stderr)
		if code >= 0 {
			return code
		}
		manifest, resources, touched, err := loadDesired(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		runner := applycmd.New(stdout)
		if err := runner.Apply(ctx, config.SelectGateways(manifest, touched), timeout, resources.Refs()); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case "delete":
		file, resource, cascade, purge, timeout, code := parseDeleteFlags(args[1:], stderr)
		if code >= 0 {
			return code
		}
		if err := deleteResources(ctx, file, resource, cascade, purge, timeout, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case "diff":
		path, code := parseManifestFlags("diff", args[1:], stderr)
		if code >= 0 {
			return code
		}
		manifest, _, _, err := loadDesired(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		inspector := discovery.New(remote.Client{})
		report := inspector.Inspect(ctx, manifest)
		verifications := make(map[string]applycmd.RuntimeVerification)
		for _, gatewayID := range manifest.GatewayIDs() {
			if report.Gateways[gatewayID].Snapshot.OneCatOwned {
				verifications[gatewayID] = applycmd.VerifyGateway(ctx, manifest, gatewayID, remote.Client{})
			}
		}
		entries, err := applycmd.ManagedDiff(manifest, report)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		writeDiff(stdout, entries)
		fmt.Fprintln(stdout)
		writeStatus(stdout, manifest, report, verifications)
		return 0
	case "status":
		path, resource, watch, timeout, code := parseStatusFlags(args[1:], stderr)
		if code >= 0 {
			return code
		}
		manifest, _, _, err := loadDesired(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		manifest, err = selectStatusResource(manifest, resource)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		statusContext := ctx
		cancel := func() {}
		if watch {
			statusContext, cancel = context.WithTimeout(ctx, timeout)
		}
		defer cancel()
		for {
			ready := inspectAndWriteStatus(statusContext, manifest, stdout)
			if !watch || ready {
				return 0
			}
			select {
			case <-statusContext.Done():
				fmt.Fprintf(stderr, "status watch ended before Ready: %v\n", statusContext.Err())
				return 1
			case <-time.After(2 * time.Second):
				fmt.Fprintln(stdout, "---")
			}
		}
	case "logs":
		path, resource, lines, code := parseLogsFlags(args[1:], stderr)
		if code >= 0 {
			return code
		}
		manifest, _, _, err := loadDesired(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := applycmd.Logs(ctx, manifest, resource, lines, remote.Client{}, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case "help", "-h", "--help":
		writeUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		writeUsage(stderr)
		return 2
	}
}

func loadDesired(path string) (*config.Manifest, *config.Resources, []string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("resolve home directory: %w", err)
	}
	return loadDesiredForHome(path, home)
}

func loadDesiredForHome(path, home string) (*config.Manifest, *config.Resources, []string, error) {
	resources, err := config.LoadResources(path)
	if err != nil {
		return nil, nil, nil, err
	}
	current, err := localstate.LoadManagedManifests(home)
	if err != nil {
		return nil, nil, nil, err
	}
	manifest, touched, err := config.MergeResources(current, resources)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := localstate.ResolveManagedIdentityFiles(home, manifest); err != nil {
		return nil, nil, nil, err
	}
	return manifest, resources, touched, nil
}

func parseStatusFlags(args []string, stderr io.Writer) (string, string, bool, time.Duration, int) {
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var path string
	var watch bool
	var timeout time.Duration
	flags.StringVar(&path, "f", "onecat.yaml", "manifest path")
	flags.StringVar(&path, "file", "onecat.yaml", "manifest path")
	flags.BoolVar(&watch, "watch", false, "wait until all selected routes are Ready")
	flags.DurationVar(&timeout, "timeout", 5*time.Minute, "maximum watch duration")
	resource := ""
	flagArgs := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "-f" || argument == "--file" || argument == "--timeout" {
			flagArgs = append(flagArgs, argument)
			if index+1 < len(args) {
				index++
				flagArgs = append(flagArgs, args[index])
			}
			continue
		}
		if strings.HasPrefix(argument, "route/") {
			if resource != "" {
				fmt.Fprintln(stderr, "status accepts at most one route/<id>")
				return "", "", false, 0, 2
			}
			resource = argument
			continue
		}
		flagArgs = append(flagArgs, argument)
	}
	if err := flags.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", "", false, 0, 0
		}
		return "", "", false, 0, 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "status accepts only an optional route/<id>")
		return "", "", false, 0, 2
	}
	if timeout <= 0 {
		fmt.Fprintln(stderr, "status timeout must be positive")
		return "", "", false, 0, 2
	}
	return path, resource, watch, timeout, -1
}

func selectStatusResource(manifest *config.Manifest, resource string) (*config.Manifest, error) {
	if resource == "" {
		return manifest, nil
	}
	routeID := strings.TrimPrefix(resource, "route/")
	route, ok := manifest.Routes[routeID]
	if !ok || routeID == resource {
		return nil, fmt.Errorf("route %q does not exist in manifest", routeID)
	}
	return &config.Manifest{
		Version:  manifest.Version,
		Gateways: map[string]config.Gateway{route.Gateway: manifest.Gateways[route.Gateway]},
		Routes:   map[string]config.Route{routeID: route},
	}, nil
}

func inspectAndWriteStatus(ctx context.Context, manifest *config.Manifest, output io.Writer) bool {
	inspector := discovery.New(remote.Client{})
	report := inspector.Inspect(ctx, manifest)
	verifications := make(map[string]applycmd.RuntimeVerification)
	for _, gatewayID := range manifest.GatewayIDs() {
		if report.Gateways[gatewayID].Snapshot.OneCatOwned {
			verifications[gatewayID] = applycmd.VerifyGateway(ctx, manifest, gatewayID, remote.Client{})
		}
	}
	writeStatus(output, manifest, report, verifications)
	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		conditions := report.Routes[routeID].Conditions
		verification, ok := verifications[route.Gateway]
		if !ok || aggregateStatus(
			conditionStatus(conditions, "Valid"),
			errorStatus(verification.Control),
			conditionStatus(conditions, "DNSReady"),
			conditionStatus(conditions, "OriginReady"),
			conditionStatus(conditions, "GatewayReady"),
			errorStatus(verification.Tunnel),
			errorStatus(verification.TLS),
			errorStatus(verification.HTTPS),
		) != discovery.StatusTrue {
			return false
		}
	}
	return true
}

func parseLogsFlags(args []string, stderr io.Writer) (string, string, int, int) {
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var path string
	var lines int
	flags.StringVar(&path, "f", "onecat.yaml", "manifest path")
	flags.StringVar(&path, "file", "onecat.yaml", "manifest path")
	flags.IntVar(&lines, "lines", 100, "maximum recent lines")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", "", 0, 0
		}
		return "", "", 0, 2
	}
	if flags.NArg() != 1 {
		fmt.Fprintln(stderr, "logs requires exactly one gateway/<id> or route/<id>")
		return "", "", 0, 2
	}
	if lines < 1 || lines > 1000 {
		fmt.Fprintln(stderr, "logs --lines must be between 1 and 1000")
		return "", "", 0, 2
	}
	return path, flags.Arg(0), lines, -1
}

func parseApplyFlags(args []string, stderr io.Writer) (string, time.Duration, int) {
	flags := flag.NewFlagSet("apply", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var path string
	var timeout time.Duration
	flags.StringVar(&path, "f", "onecat.yaml", "manifest path")
	flags.StringVar(&path, "file", "onecat.yaml", "manifest path")
	flags.DurationVar(&timeout, "timeout", 5*time.Minute, "maximum apply duration")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", 0, 0
		}
		return "", 0, 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "apply does not accept positional arguments")
		return "", 0, 2
	}
	if timeout <= 0 {
		fmt.Fprintln(stderr, "apply timeout must be positive")
		return "", 0, 2
	}
	return path, timeout, -1
}

func parseDeleteFlags(args []string, stderr io.Writer) (string, string, bool, bool, time.Duration, int) {
	flags := flag.NewFlagSet("delete", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var file string
	var cascade bool
	var purge bool
	var timeout time.Duration
	flags.StringVar(&file, "f", "", "resource file")
	flags.StringVar(&file, "file", "", "resource file")
	flags.BoolVar(&cascade, "cascade", false, "delete routes owned by a gateway")
	flags.BoolVar(&purge, "purge", false, "also delete retained gateway identity and certificate state")
	flags.DurationVar(&timeout, "timeout", 5*time.Minute, "maximum delete duration")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", "", false, false, 0, 0
		}
		return "", "", false, false, 0, 2
	}
	if timeout <= 0 {
		fmt.Fprintln(stderr, "delete timeout must be positive")
		return "", "", false, false, 0, 2
	}
	if file != "" && flags.NArg() != 0 {
		fmt.Fprintln(stderr, "delete accepts either -f FILE or one resource, not both")
		return "", "", false, false, 0, 2
	}
	if file == "" && flags.NArg() != 1 {
		fmt.Fprintln(stderr, "delete requires -f FILE or exactly one route/<id> or gateway/<id>")
		return "", "", false, false, 0, 2
	}
	resource := ""
	if flags.NArg() == 1 {
		resource = flags.Arg(0)
		if _, err := parseResourceRef(resource); err != nil {
			fmt.Fprintln(stderr, err)
			return "", "", false, false, 0, 2
		}
	}
	return file, resource, cascade, purge, timeout, -1
}

func deleteResources(ctx context.Context, file, resource string, cascade, purge bool, timeout time.Duration, output io.Writer) error {
	var refs []config.ResourceRef
	if file != "" {
		resources, err := config.LoadResources(file)
		if err != nil {
			return err
		}
		refs = resources.Refs()
	} else {
		ref, err := parseResourceRef(resource)
		if err != nil {
			return err
		}
		refs = []config.ResourceRef{ref}
	}
	hasGateway := false
	for _, ref := range refs {
		if ref.Kind == "Gateway" {
			hasGateway = true
		}
	}
	if purge && !hasGateway {
		return errors.New("--purge requires deleting a Gateway")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory: %w", err)
	}
	current, err := localstate.LoadManagedManifests(home)
	if err != nil {
		return err
	}
	if err := localstate.ResolveManagedIdentityFiles(home, current); err != nil {
		return err
	}
	remaining, touched, err := config.RemoveResources(current, refs, cascade)
	if err != nil {
		return err
	}
	runner := applycmd.New(output)
	var reconcileGatewayIDs []string
	var deleteGatewayIDs []string
	for _, gatewayID := range touched {
		if _, remains := remaining.Gateways[gatewayID]; remains {
			reconcileGatewayIDs = append(reconcileGatewayIDs, gatewayID)
		} else if _, existed := current.Gateways[gatewayID]; existed {
			deleteGatewayIDs = append(deleteGatewayIDs, gatewayID)
		}
	}
	if len(reconcileGatewayIDs) > 0 {
		if err := runner.Apply(ctx, config.SelectGateways(remaining, reconcileGatewayIDs), timeout, nil); err != nil {
			return err
		}
	}
	for _, gatewayID := range deleteGatewayIDs {
		if err := runner.DeleteGateway(ctx, gatewayID, current.Gateways[gatewayID], timeout, purge); err != nil {
			return fmt.Errorf("delete gateway/%s: %w", gatewayID, err)
		}
	}
	for _, routeID := range current.RouteIDs() {
		if _, remains := remaining.Routes[routeID]; !remains {
			fmt.Fprintf(output, "route/%s                 deleted\n", routeID)
		}
	}
	return nil
}

func parseResourceRef(value string) (config.ResourceRef, error) {
	parts := strings.Split(value, "/")
	if len(parts) != 2 || parts[1] == "" {
		return config.ResourceRef{}, fmt.Errorf("invalid resource %q; expected route/<id> or gateway/<id>", value)
	}
	switch parts[0] {
	case "route":
		return config.ResourceRef{Kind: "Route", Name: parts[1]}, nil
	case "gateway":
		return config.ResourceRef{Kind: "Gateway", Name: parts[1]}, nil
	default:
		return config.ResourceRef{}, fmt.Errorf("invalid resource %q; expected route/<id> or gateway/<id>", value)
	}
}

func parseManifestFlags(command string, args []string, stderr io.Writer) (string, int) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var path string
	flags.StringVar(&path, "f", "onecat.yaml", "manifest path")
	flags.StringVar(&path, "file", "onecat.yaml", "manifest path")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", 0
		}
		return "", 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "%s does not accept positional arguments\n", command)
		return "", 2
	}
	return path, -1
}

func writeDiff(output io.Writer, entries []applycmd.DiffEntry) {
	writer := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "RESOURCE\tACTION\tREASON")
	for _, entry := range entries {
		fmt.Fprintf(writer, "%s\t%s\t%s\n", entry.Resource, entry.Action, entry.Reason)
	}
	writer.Flush()
}

func writeStatus(output io.Writer, manifest *config.Manifest, report discovery.Report, verifications map[string]applycmd.RuntimeVerification) {
	fmt.Fprintf(output, "Observed: %s\n", report.ObservedAt.Format("2006-01-02T15:04:05Z"))
	writer := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "NAME\tVALID\tCONTROL\tDNS\tORIGIN\tGATEWAY\tTUNNEL\tTLS\tHTTPS\tREADY")
	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		conditions := report.Routes[routeID].Conditions
		control := conditionStatus(conditions, "ControlReady")
		tunnel := discovery.StatusUnknown
		tlsStatus := discovery.StatusUnknown
		https := discovery.StatusUnknown
		ready := conditionStatus(conditions, "Ready")
		if verification, ok := verifications[route.Gateway]; ok {
			control = errorStatus(verification.Control)
			tunnel = errorStatus(verification.Tunnel)
			tlsStatus = errorStatus(verification.TLS)
			https = errorStatus(verification.HTTPS)
			ready = aggregateStatus(
				conditionStatus(conditions, "Valid"),
				control,
				conditionStatus(conditions, "DNSReady"),
				conditionStatus(conditions, "OriginReady"),
				conditionStatus(conditions, "GatewayReady"),
				tunnel,
				tlsStatus,
				https,
			)
		}
		fmt.Fprintf(
			writer,
			"route/%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			routeID,
			conditionStatus(conditions, "Valid"),
			control,
			conditionStatus(conditions, "DNSReady"),
			conditionStatus(conditions, "OriginReady"),
			conditionStatus(conditions, "GatewayReady"),
			tunnel,
			tlsStatus,
			https,
			ready,
		)
	}
	writer.Flush()

	fmt.Fprintln(output, "Details:")
	for _, gatewayID := range manifest.GatewayIDs() {
		for _, item := range report.Gateways[gatewayID].Conditions {
			if item.Type == "Valid" || (item.Type == "ControlReady" && report.Gateways[gatewayID].Snapshot.OneCatOwned) {
				continue
			}
			fmt.Fprintf(output, "- gateway/%s %s=%s (%s): %s\n", gatewayID, item.Type, item.Status, item.Reason, item.Message)
		}
		if verification, ok := verifications[gatewayID]; ok {
			writeRuntimeDetail(output, gatewayID, "ControlReady", verification.Control)
			writeRuntimeDetail(output, gatewayID, "TunnelReady", verification.Tunnel)
			writeRuntimeDetail(output, gatewayID, "TLSReady", verification.TLS)
			writeRuntimeDetail(output, gatewayID, "HTTPSReady", verification.HTTPS)
			if verification.Message != "" {
				fmt.Fprintf(output, "- gateway/%s certificate: %s\n", gatewayID, verification.Message)
			}
		}
	}
	for _, routeID := range manifest.RouteIDs() {
		for _, item := range report.Routes[routeID].Conditions {
			if item.Type == "Valid" || item.Type == "ControlReady" || item.Type == "GatewayReady" || item.Type == "Ready" {
				continue
			}
			fmt.Fprintf(output, "- route/%s %s=%s (%s): %s\n", routeID, item.Type, item.Status, item.Reason, item.Message)
		}
	}
}

func errorStatus(err error) string {
	if err != nil {
		return discovery.StatusFalse
	}
	return discovery.StatusTrue
}

func aggregateStatus(statuses ...string) string {
	for _, status := range statuses {
		if status == discovery.StatusFalse {
			return discovery.StatusFalse
		}
	}
	for _, status := range statuses {
		if status == discovery.StatusUnknown {
			return discovery.StatusUnknown
		}
	}
	return discovery.StatusTrue
}

func writeRuntimeDetail(output io.Writer, gatewayID, condition string, err error) {
	if err != nil {
		fmt.Fprintf(output, "- gateway/%s %s=False: %s\n", gatewayID, condition, err)
		return
	}
	fmt.Fprintf(output, "- gateway/%s %s=True\n", gatewayID, condition)
}

func conditionStatus(conditions []discovery.Condition, kind string) string {
	for _, item := range conditions {
		if item.Type == kind {
			return item.Status
		}
	}
	return discovery.StatusUnknown
}

func writeUsage(output io.Writer) {
	fmt.Fprintln(output, "Usage: onecat <command> [options]")
	fmt.Fprintln(output, "Commands:")
	fmt.Fprintln(output, "  version             print the CLI version")
	fmt.Fprintln(output, "  validate -f FILE    strictly validate a manifest")
	fmt.Fprintln(output, "  diff -f FILE        discover live state and show planned changes")
	fmt.Fprintln(output, "  apply -f FILE       create or update declared gateways and routes")
	fmt.Fprintln(output, "  delete RESOURCE     explicitly delete a managed route or gateway")
	fmt.Fprintln(output, "  status -f FILE      show or watch current read-only conditions")
	fmt.Fprintln(output, "  logs RESOURCE       show recent gateway or route logs")
}
