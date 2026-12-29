package vpn

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/curve25519"
)

type ComposeRequest struct {
	Provider            string   `json:"provider"`
	VPNType             string   `json:"vpn_type"` // wireguard | openvpn
	ServerCountries     string   `json:"server_countries"`
	ServerRegions       string   `json:"server_regions"`
	PortForwarding      bool     `json:"port_forwarding"`
	StaticForwardedPort int      `json:"static_forwarded_port"`
	Clients             []string `json:"clients"`      // vibarr, qbittorrent, transmission
	ControlAuth         string   `json:"control_auth"` // apikey | basic | none
	ControlPort         int      `json:"control_port"` // default 8000
}

// vibarrPort is the web port Vibarr listens on inside its container.
const vibarrPort = 9705

type ComposeResult struct {
	ComposeYAML string            `json:"compose_yaml"`
	EnvExample  string            `json:"env_example"`
	Warnings    []string          `json:"warnings"`
	Hints       map[string]string `json:"hints"`
}

func safeYAMLScalar(s string) (string, error) {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "\r\n\t$`\"'\\#{}[]|>*&!%@:") {
		return "", errors.New("field contains disallowed characters")
	}
	if len(s) > 120 {
		return "", errors.New("field exceeds 120 character limit")
	}
	return s, nil
}

// GenerateCompose builds a hardened, ready-to-run Gluetun v3 + torrent client docker-compose.yml
// and .env.example template. It never embeds real secrets — only ${ENV_VAR} placeholders.
func GenerateCompose(req ComposeRequest) (ComposeResult, error) {
	providerID := strings.ToLower(strings.TrimSpace(req.Provider))
	if providerID == "" {
		providerID = "protonvpn"
	}
	preset, ok := FindPreset(providerID)
	if !ok {
		return ComposeResult{}, fmt.Errorf("unknown VPN provider %q", req.Provider)
	}

	vpnType := strings.ToLower(strings.TrimSpace(req.VPNType))
	if vpnType == "" {
		vpnType = preset.Protocols[0]
	}
	if !preset.SupportsProtocol(vpnType) {
		return ComposeResult{}, fmt.Errorf("%s does not support %s in Gluetun (supported: %s)", preset.Name, vpnType, strings.Join(preset.Protocols, ", "))
	}

	ctrlPort := req.ControlPort
	if ctrlPort == 0 {
		ctrlPort = 8000
	}
	if ctrlPort < 1024 || ctrlPort > 65535 {
		return ComposeResult{}, errors.New("control_port must be between 1024 and 65535")
	}

	ctrlAuth := strings.ToLower(strings.TrimSpace(req.ControlAuth))
	if ctrlAuth == "" {
		ctrlAuth = "apikey"
	}
	if ctrlAuth != "apikey" && ctrlAuth != "basic" && ctrlAuth != "none" {
		return ComposeResult{}, errors.New("control_auth must be apikey, basic, or none")
	}

	countries, err := safeYAMLScalar(req.ServerCountries)
	if err != nil {
		return ComposeResult{}, fmt.Errorf("server_countries: %w", err)
	}
	regions, err := safeYAMLScalar(req.ServerRegions)
	if err != nil {
		return ComposeResult{}, fmt.Errorf("server_regions: %w", err)
	}

	if req.StaticForwardedPort != 0 && (req.StaticForwardedPort < 1024 || req.StaticForwardedPort > 65535) {
		return ComposeResult{}, errors.New("static_forwarded_port must be 0 or between 1024 and 65535")
	}

	wantVibarr := false
	wantQBT := false
	wantTR := false
	for _, c := range req.Clients {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case "vibarr":
			wantVibarr = true
		case "qbittorrent":
			wantQBT = true
		case "transmission":
			wantTR = true
		case "":
		default:
			return ComposeResult{}, fmt.Errorf("unsupported torrent client %q", c)
		}
	}
	if !wantVibarr && !wantQBT && !wantTR {
		// The built-in torrent engine runs inside Vibarr, so Vibarr itself joins the tunnel.
		wantVibarr = true
	}

	warnings := []string{}
	envLines := []string{
		"# Vibarr + Gluetun v3 Environment Template",
		"# Copy to .env and fill in your credentials — never commit .env to git.",
		"",
	}

	var gluetunEnv []string
	gluetunEnv = append(gluetunEnv,
		fmt.Sprintf("      - VPN_SERVICE_PROVIDER=%s", preset.GluetunName),
		fmt.Sprintf("      - VPN_TYPE=%s", vpnType),
	)

	// Provider-specific credential placeholders
	var credVars []string
	if vpnType == "wireguard" {
		credVars = preset.WireGuardEnv
	} else {
		credVars = preset.OpenVPNEnv
	}
	for _, v := range credVars {
		gluetunEnv = append(gluetunEnv, fmt.Sprintf("      - %s=${%s}", v, v))
		envLines = append(envLines, fmt.Sprintf("%s=REPLACE_ME", v))
	}
	if preset.ID == "airvpn" && vpnType == "openvpn" {
		warnings = append(warnings, "AirVPN with OpenVPN needs the certificate and key from AirVPN's config generator. "+
			"Paste each as one line, without the BEGIN and END lines.")
	}

	// Region / country selector
	if preset.RegionVar == "SERVER_COUNTRIES" {
		val := countries
		if val == "" {
			val = preset.DefaultRegion
		}
		if val != "" {
			gluetunEnv = append(gluetunEnv, fmt.Sprintf("      - SERVER_COUNTRIES=%s", val))
		}
	} else if preset.RegionVar == "SERVER_REGIONS" {
		val := regions
		if val == "" {
			val = preset.DefaultRegion
		}
		if val != "" {
			gluetunEnv = append(gluetunEnv, fmt.Sprintf("      - SERVER_REGIONS=%s", val))
		}
	}

	// Port forwarding
	if req.PortForwarding {
		switch preset.PortForward {
		case "auto":
			gluetunEnv = append(gluetunEnv, "      - VPN_PORT_FORWARDING=on")
			if preset.ID == "protonvpn" {
				gluetunEnv = append(gluetunEnv, "      - PORT_FORWARD_ONLY=on")
			}
		case "static":
			port := req.StaticForwardedPort
			if port == 0 {
				port = 51413
				warnings = append(warnings, "Static port forwarding enabled without a port; defaulted to 51413 (replace with your provider's assigned port).")
			}
			gluetunEnv = append(gluetunEnv, fmt.Sprintf("      - FIREWALL_VPN_INPUT_PORTS=%d", port))
		default:
			warnings = append(warnings, fmt.Sprintf("%s does not support port forwarding; omitted VPN_PORT_FORWARDING.", preset.Name))
		}
	}

	// Gluetun v3 HTTP control server
	gluetunEnv = append(gluetunEnv, "      - HTTP_CONTROL_SERVER_ADDRESS=:8000")
	switch ctrlAuth {
	case "apikey":
		gluetunEnv = append(gluetunEnv, `      - HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE={"auth":"apikey","apikey":"${GLUETUN_API_KEY}"}`)
		envLines = append(envLines, "GLUETUN_API_KEY=change-me-to-a-long-random-token")
	case "basic":
		gluetunEnv = append(gluetunEnv, `      - HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE={"auth":"basic","username":"${GLUETUN_CONTROL_USER}","password":"${GLUETUN_CONTROL_PASS}"}`)
		envLines = append(envLines, "GLUETUN_CONTROL_USER=vibarr", "GLUETUN_CONTROL_PASS=change-me-to-a-long-random-password")
	case "none":
		gluetunEnv = append(gluetunEnv, `      - HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE={"auth":"none"}`)
		warnings = append(warnings, "Gluetun control server auth is set to none — bound to 127.0.0.1 only for safety.")
	}

	gluetunPorts := []string{
		fmt.Sprintf("      - \"127.0.0.1:%d:8000\" # Gluetun HTTP control API for Vibarr Kill-Switch", ctrlPort),
	}
	if wantVibarr {
		gluetunPorts = append(gluetunPorts, fmt.Sprintf(`      - "%d:%d" # Vibarr web UI (Vibarr runs inside Gluetun's network)`, vibarrPort, vibarrPort))
		warnings = append(warnings, "Vibarr runs inside Gluetun's network, so all of its traffic uses the VPN. "+
			"If Vibarr must reach other apps on your network (media server, download clients), add your LAN range to FIREWALL_OUTBOUND_SUBNETS on the gluetun service.")
	}
	if wantQBT {
		gluetunPorts = append(gluetunPorts, `      - "127.0.0.1:8080:8080" # qBittorrent WebUI (routed through Gluetun)`)
	}
	if wantTR {
		gluetunPorts = append(gluetunPorts, `      - "127.0.0.1:9091:9091" # Transmission WebUI (routed through Gluetun)`)
	}

	var b strings.Builder
	b.WriteString("# Generated by Vibarr — Gluetun v3 VPN sidecar + torrent client stack\n")
	b.WriteString("services:\n")
	b.WriteString("  gluetun:\n")
	b.WriteString("    image: qmcgaw/gluetun:v3\n")
	b.WriteString("    container_name: gluetun\n")
	b.WriteString("    cap_add:\n")
	b.WriteString("      - NET_ADMIN\n")
	b.WriteString("    devices:\n")
	b.WriteString("      - /dev/net/tun:/dev/net/tun\n")
	b.WriteString("    ports:\n")
	for _, p := range gluetunPorts {
		b.WriteString(p + "\n")
	}
	b.WriteString("    environment:\n")
	for _, e := range gluetunEnv {
		b.WriteString(e + "\n")
	}
	b.WriteString("    volumes:\n")
	b.WriteString("      - ./gluetun:/gluetun\n")
	b.WriteString("    restart: unless-stopped\n")

	if wantVibarr {
		b.WriteString("\n  vibarr:\n")
		b.WriteString("    image: ghcr.io/vibarr-com/vibarr.com:latest\n")
		b.WriteString("    container_name: vibarr\n")
		b.WriteString("    network_mode: \"service:gluetun\"\n")
		b.WriteString("    depends_on:\n")
		b.WriteString("      gluetun:\n")
		b.WriteString("        condition: service_healthy\n")
		b.WriteString("    environment:\n")
		b.WriteString("      - TZ=${TZ:-UTC}\n")
		b.WriteString("      - PUID=${PUID:-1000}\n")
		b.WriteString("      - PGID=${PGID:-1000}\n")
		b.WriteString("    volumes:\n")
		b.WriteString("      - vibarr-config:/config\n")
		b.WriteString("      - ./data:/data\n")
		b.WriteString("    restart: unless-stopped\n")
		b.WriteString("    stop_grace_period: 30s\n")
	}

	if wantQBT {
		b.WriteString("\n  qbittorrent:\n")
		b.WriteString("    image: lscr.io/linuxserver/qbittorrent:latest\n")
		b.WriteString("    container_name: qbittorrent\n")
		b.WriteString("    network_mode: \"service:gluetun\"\n")
		b.WriteString("    depends_on:\n")
		b.WriteString("      gluetun:\n")
		b.WriteString("        condition: service_healthy\n")
		b.WriteString("    environment:\n")
		b.WriteString("      - PUID=1000\n")
		b.WriteString("      - PGID=1000\n")
		b.WriteString("      - WEBUI_PORT=8080\n")
		b.WriteString("    volumes:\n")
		b.WriteString("      - ./qbittorrent:/config\n")
		b.WriteString("      - ./downloads:/downloads\n")
		b.WriteString("    restart: unless-stopped\n")
	}

	if wantTR {
		b.WriteString("\n  transmission:\n")
		b.WriteString("    image: lscr.io/linuxserver/transmission:latest\n")
		b.WriteString("    container_name: transmission\n")
		b.WriteString("    network_mode: \"service:gluetun\"\n")
		b.WriteString("    depends_on:\n")
		b.WriteString("      gluetun:\n")
		b.WriteString("        condition: service_healthy\n")
		b.WriteString("    environment:\n")
		b.WriteString("      - PUID=1000\n")
		b.WriteString("      - PGID=1000\n")
		b.WriteString("      - USER=${TRANSMISSION_USER}\n")
		b.WriteString("      - PASS=${TRANSMISSION_PASS}\n")
		b.WriteString("    volumes:\n")
		b.WriteString("      - ./transmission:/config\n")
		b.WriteString("      - ./downloads:/downloads\n")
		b.WriteString("    restart: unless-stopped\n")
		envLines = append(envLines, "TRANSMISSION_USER=vibarr", "TRANSMISSION_PASS=change-me-transmission-pass")
	}

	if wantVibarr {
		b.WriteString("\nvolumes:\n")
		b.WriteString("  vibarr-config:\n")
		b.WriteString("    name: vibarr-config\n")
	}

	hints := map[string]string{
		"gluetun_control_url": "http://127.0.0.1:" + strconv.Itoa(ctrlPort),
		"gluetun_auth":        ctrlAuth,
	}
	if wantVibarr {
		// Inside Gluetun's network the control server is reached on its own port.
		hints["gluetun_control_url"] = "http://127.0.0.1:8000"
	}
	if wantQBT {
		hints["qbittorrent_url"] = "http://127.0.0.1:8080"
	}
	if wantTR {
		hints["transmission_url"] = "http://127.0.0.1:9091"
	}

	return ComposeResult{
		ComposeYAML: b.String(),
		EnvExample:  strings.Join(envLines, "\n") + "\n",
		Warnings:    warnings,
		Hints:       hints,
	}, nil
}

// GenerateSampleWireGuard generates a valid throwaway Curve25519 WireGuard .conf template
// using an RFC 5737 TEST-NET-3 documentation endpoint (203.0.113.10:51820) so users can test
// Vibarr's offline WireGuard validator without pasting real keys.
func GenerateSampleWireGuard(providerID string) (string, error) {
	label := "Custom Provider"
	if p, ok := FindPreset(providerID); ok {
		label = p.Name
	}

	var ifacePriv, peerPriv [32]byte
	if _, err := rand.Read(ifacePriv[:]); err != nil {
		return "", err
	}
	if _, err := rand.Read(peerPriv[:]); err != nil {
		return "", err
	}
	peerPub, err := curve25519.X25519(peerPriv[:], curve25519.Basepoint)
	if err != nil {
		return "", err
	}
	privB64 := base64.StdEncoding.EncodeToString(ifacePriv[:])
	pubB64 := base64.StdEncoding.EncodeToString(peerPub)
	clear(ifacePriv[:])
	clear(peerPriv[:])

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# SAMPLE WireGuard configuration for %s (throwaway test keys — replace with your real provider .conf)\n", label))
	sb.WriteString("[Interface]\n")
	sb.WriteString("PrivateKey = " + privB64 + "\n")
	sb.WriteString("Address = 10.2.0.2/32, fc00:bbbb:bbbb:bb01::2/128\n")
	sb.WriteString("DNS = 10.2.0.1\n")
	sb.WriteString("MTU = 1420\n\n")
	sb.WriteString("[Peer]\n")
	sb.WriteString("PublicKey = " + pubB64 + "\n")
	sb.WriteString("AllowedIPs = 0.0.0.0/0, ::/0\n")
	sb.WriteString("Endpoint = 203.0.113.10:51820\n")
	sb.WriteString("PersistentKeepalive = 25\n")
	return sb.String(), nil
}
