package render

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"

	"github.com/monshunter/onecat/internal/config"
	"github.com/monshunter/onecat/internal/localstate"
)

type FRPSPaths struct {
	Token       string
	Certificate string
	Key         string
}

func ServerName(gatewayID string) string {
	return gatewayID + ".gateway.onecat.internal"
}

func FRPS(gateway config.Gateway, paths FRPSPaths) []byte {
	return []byte(fmt.Sprintf(`bindAddr = "0.0.0.0"
bindPort = %d
proxyBindAddr = "127.0.0.1"
vhostHTTPPort = 8080
vhostHTTPTimeout = 60
detailedErrorsToClient = false

auth.method = "token"
auth.tokenSource.type = "file"
auth.tokenSource.file.path = %s

transport.tls.force = true
transport.tls.certFile = %s
transport.tls.keyFile = %s

log.to = "console"
log.level = "info"
log.maxDays = 7
`, gateway.Control.Port, tomlString(paths.Token), tomlString(paths.Certificate), tomlString(paths.Key)))
}

func FRPC(manifest *config.Manifest, gatewayID string, paths localstate.Paths) []byte {
	gateway := manifest.Gateways[gatewayID]
	var output strings.Builder
	fmt.Fprintf(&output, "serverAddr = %s\n", tomlString(gateway.ControlAddress()))
	fmt.Fprintf(&output, "serverPort = %d\n", gateway.Control.Port)
	output.WriteString("loginFailExit = false\n\n")
	output.WriteString("auth.method = \"token\"\n")
	fmt.Fprintf(&output, "auth.tokenSource.type = \"file\"\n")
	fmt.Fprintf(&output, "auth.tokenSource.file.path = %s\n\n", tomlString(paths.Token))
	output.WriteString("transport.tls.enable = true\n")
	output.WriteString("transport.dialServerTimeout = 10\n")
	output.WriteString("transport.tls.disableCustomTLSFirstByte = true\n")
	fmt.Fprintf(&output, "transport.tls.trustedCaFile = %s\n", tomlString(paths.CACertificate))
	fmt.Fprintf(&output, "transport.tls.serverName = %s\n\n", tomlString(ServerName(gatewayID)))
	output.WriteString("log.to = \"console\"\n")
	output.WriteString("log.level = \"info\"\n")
	output.WriteString("log.maxDays = 7\n")

	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		if route.Gateway != gatewayID {
			continue
		}
		output.WriteString("\n[[proxies]]\n")
		fmt.Fprintf(&output, "name = %s\n", tomlString(routeID))
		output.WriteString("type = \"http\"\n")
		fmt.Fprintf(&output, "localIP = %s\n", tomlString(route.Origin.Host))
		fmt.Fprintf(&output, "localPort = %d\n", route.Origin.Port)
		fmt.Fprintf(&output, "customDomains = %s\n", tomlStringList(route.Domains))
	}
	return []byte(output.String())
}

func Caddyfile(manifest *config.Manifest, gatewayID string) []byte {
	var output strings.Builder
	output.WriteString("{\n\tadmin 127.0.0.1:2019\n}\n")
	for _, routeID := range manifest.RouteIDs() {
		route := manifest.Routes[routeID]
		if route.Gateway != gatewayID {
			continue
		}
		output.WriteString("\n")
		output.WriteString(strings.Join(route.Domains, ", "))
		output.WriteString(" {\n")
		output.WriteString("\tlog\n")
		output.WriteString("\treverse_proxy 127.0.0.1:8080 {\n")
		output.WriteString("\t\tflush_interval -1\n")
		output.WriteString("\t}\n")
		output.WriteString("}\n")
	}
	return []byte(output.String())
}

func FRPSSystemdUnit() []byte {
	return []byte(`[Unit]
Description=OneCat FRP server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=onecat
Group=onecat
ExecStart=/usr/local/lib/onecat/bin/frps -c /etc/onecat/frps.toml
Restart=on-failure
RestartSec=3s
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict

[Install]
WantedBy=multi-user.target
`)
}

func CaddySystemdUnit() []byte {
	return []byte(`[Unit]
Description=OneCat Caddy gateway
Documentation=https://caddyserver.com/docs/
After=network-online.target onecat-frps.service
Wants=network-online.target
Requires=onecat-frps.service

[Service]
Type=notify
User=onecat
Group=onecat
Environment=XDG_DATA_HOME=/var/lib/onecat/caddy
Environment=XDG_CONFIG_HOME=/var/lib/onecat/caddy/config
ExecStart=/usr/local/lib/onecat/bin/caddy run --environ --config /etc/onecat/Caddyfile --adapter caddyfile
ExecReload=/usr/local/lib/onecat/bin/caddy reload --config /etc/onecat/Caddyfile --adapter caddyfile --force
TimeoutStopSec=5s
LimitNOFILE=1048576
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/var/lib/onecat/caddy

[Install]
WantedBy=multi-user.target
`)
}

func FRPCLaunchAgent(gatewayID string, paths localstate.Paths) []byte {
	return launchAgent(
		"dev.onecat.frpc."+gatewayID,
		[]string{paths.FRPCBinary, "-c", paths.FRPCConfig},
		paths.StdoutLog,
		paths.StderrLog,
		true,
		true,
		0,
	)
}

func ReconcileLaunchAgent(gatewayID string, paths localstate.Paths) []byte {
	return launchAgent(
		"dev.onecat.reconcile."+gatewayID,
		[]string{paths.OneCatBinary, "apply", "-f", paths.ManagedManifest, "--timeout", "5m"},
		paths.ReconcileLog,
		paths.ReconcileLog,
		false,
		false,
		86400,
	)
}

func launchAgent(label string, arguments []string, stdout, stderr string, runAtLoad, keepAlive bool, startInterval int) []byte {
	var output strings.Builder
	output.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	output.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	output.WriteString("<plist version=\"1.0\">\n<dict>\n")
	writePlistKeyString(&output, "Label", label)
	output.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	for _, argument := range arguments {
		fmt.Fprintf(&output, "    <string>%s</string>\n", xmlEscape(argument))
	}
	output.WriteString("  </array>\n")
	output.WriteString("  <key>RunAtLoad</key>\n")
	if runAtLoad {
		output.WriteString("  <true/>\n")
	} else {
		output.WriteString("  <false/>\n")
	}
	if keepAlive {
		output.WriteString("  <key>KeepAlive</key>\n  <true/>\n")
	}
	if startInterval > 0 {
		fmt.Fprintf(&output, "  <key>StartInterval</key>\n  <integer>%d</integer>\n", startInterval)
	}
	writePlistKeyString(&output, "StandardOutPath", stdout)
	writePlistKeyString(&output, "StandardErrorPath", stderr)
	output.WriteString("  <key>ProcessType</key>\n  <string>Background</string>\n")
	output.WriteString("  <key>ThrottleInterval</key>\n  <integer>10</integer>\n")
	output.WriteString("</dict>\n</plist>\n")
	return []byte(output.String())
}

func writePlistKeyString(output *strings.Builder, key, value string) {
	fmt.Fprintf(output, "  <key>%s</key>\n  <string>%s</string>\n", xmlEscape(key), xmlEscape(value))
}

func xmlEscape(value string) string {
	var output bytes.Buffer
	_ = xml.EscapeText(&output, []byte(value))
	return output.String()
}

func tomlString(value string) string {
	return strconv.Quote(value)
}

func tomlStringList(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, tomlString(value))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
