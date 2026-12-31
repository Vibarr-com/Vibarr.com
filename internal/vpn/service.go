package vpn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/movies"
)

const maxProbeBodyBytes = 64 << 10 // 64 KiB cap on Gluetun JSON responses

// ErrAuthFailed is returned when Gluetun's HTTP control server rejects credentials (HTTP 401/403).
var ErrAuthFailed = errors.New("gluetun control server authentication failed")

// ErrRedirect is returned when Gluetun's HTTP control server responds with an unexpected redirect.
var ErrRedirect = errors.New("gluetun probe refused HTTP redirect")

// ErrUnexpectedHTTP is returned when a reachable Gluetun control server responds with a non-200 status.
var ErrUnexpectedHTTP = errors.New("gluetun control server returned unexpected HTTP status")

// ControlAuth configures optional authentication against Gluetun v3's HTTP control server.
type ControlAuth struct {
	Mode     string `json:"mode"`     // none | apikey | basic
	Username string `json:"username"` // used when mode == "basic"
	Secret   string `json:"-"`        // X-API-Key value or Basic password; never serialized
}

type ProviderPreset struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	GluetunName     string   `json:"gluetun_name"`
	Protocol        string   `json:"protocol"`
	Protocols       []string `json:"protocols"`
	PortForward     string   `json:"port_forward"` // auto | static | none
	PortForwarding  bool     `json:"port_forwarding"`
	RegionVar       string   `json:"region_var"` // SERVER_COUNTRIES | SERVER_REGIONS | ""
	DefaultRegion   string   `json:"default_region"`
	QuickRegions    []string `json:"quick_regions,omitempty"` // names Gluetun knows for this provider
	WireGuardEnv    []string `json:"wireguard_env"`
	OpenVPNEnv      []string `json:"openvpn_env"`
	PortForwardNote string   `json:"port_forward_note"`
}

type GluetunStatus struct {
	ControlURL         string `json:"control_url"`
	Connected          bool   `json:"connected"`
	VPNStatus          string `json:"vpn_status,omitempty"`
	StatusRouteMissing bool   `json:"status_route_missing,omitempty"`
	PublicIP           string `json:"public_ip"`
	Country            string `json:"country"`
	ForwardedPort      int    `json:"forwarded_port"`
	PortForwardDetail  string `json:"port_forward_detail,omitempty"`
	Detail             string `json:"detail"`
	Saved              bool   `json:"saved,omitempty"`
}

// quickCountries are spelled the way Gluetun lists them for most providers.
var quickCountries = []string{"Switzerland", "Netherlands", "Sweden", "Germany", "Canada", "United States", "United Kingdom"}

// BuiltinPresets lists popular homelab VPN providers for rootless WireGuard / OpenVPN + Gluetun integration.
func BuiltinPresets() []ProviderPreset {
	return []ProviderPreset{
		{
			ID:              "protonvpn",
			Name:            "ProtonVPN",
			GluetunName:     "protonvpn",
			Protocol:        "WireGuard / OpenVPN",
			Protocols:       []string{"wireguard", "openvpn"},
			PortForward:     "auto",
			PortForwarding:  true,
			RegionVar:       "SERVER_COUNTRIES",
			DefaultRegion:   "Switzerland",
			QuickRegions:    quickCountries,
			WireGuardEnv:    []string{"WIREGUARD_PRIVATE_KEY"},
			OpenVPNEnv:      []string{"OPENVPN_USER", "OPENVPN_PASSWORD"},
			PortForwardNote: "NAT-PMP dynamic port forwarding supported (WireGuard or OpenVPN)",
		},
		{
			ID:              "airvpn",
			Name:            "AirVPN",
			GluetunName:     "airvpn",
			Protocol:        "WireGuard / OpenVPN",
			Protocols:       []string{"wireguard", "openvpn"},
			PortForward:     "static",
			PortForwarding:  true,
			RegionVar:       "SERVER_COUNTRIES",
			DefaultRegion:   "Netherlands",
			QuickRegions:    quickCountries,
			WireGuardEnv:    []string{"WIREGUARD_PRIVATE_KEY", "WIREGUARD_PRESHARED_KEY", "WIREGUARD_ADDRESSES"},
			OpenVPNEnv:      []string{"OPENVPN_CERT", "OPENVPN_KEY"},
			PortForwardNote: "Static forwarded ports via FIREWALL_VPN_INPUT_PORTS",
		},
		{
			ID:             "pia",
			Name:           "Private Internet Access (PIA)",
			GluetunName:    "private internet access",
			Protocol:       "OpenVPN",
			Protocols:      []string{"openvpn"},
			PortForward:    "auto",
			PortForwarding: true,
			RegionVar:      "SERVER_REGIONS",
			DefaultRegion:  "Netherlands",
			// Regions that also support port forwarding.
			QuickRegions:    []string{"Netherlands", "Switzerland", "SE Stockholm", "DE Berlin", "CA Toronto", "UK London"},
			WireGuardEnv:    []string{},
			OpenVPNEnv:      []string{"OPENVPN_USER", "OPENVPN_PASSWORD"},
			PortForwardNote: "Dynamic port forwarding on supported regions (OpenVPN in Gluetun)",
		},
		{
			ID:              "mullvad",
			Name:            "Mullvad",
			GluetunName:     "mullvad",
			Protocol:        "WireGuard",
			Protocols:       []string{"wireguard"},
			PortForward:     "none",
			PortForwarding:  false,
			RegionVar:       "SERVER_COUNTRIES",
			DefaultRegion:   "Sweden",
			QuickRegions:    []string{"Switzerland", "Netherlands", "Sweden", "Germany", "Canada", "USA", "UK"},
			WireGuardEnv:    []string{"WIREGUARD_PRIVATE_KEY", "WIREGUARD_ADDRESSES"},
			OpenVPNEnv:      []string{},
			PortForwardNote: "Strict privacy; WireGuard-only, no port forwarding",
		},
		{
			ID:              "ivpn",
			Name:            "IVPN",
			GluetunName:     "ivpn",
			Protocol:        "WireGuard / OpenVPN",
			Protocols:       []string{"wireguard", "openvpn"},
			PortForward:     "none",
			PortForwarding:  false,
			RegionVar:       "SERVER_COUNTRIES",
			DefaultRegion:   "Switzerland",
			QuickRegions:    quickCountries,
			WireGuardEnv:    []string{"WIREGUARD_PRIVATE_KEY", "WIREGUARD_ADDRESSES"},
			OpenVPNEnv:      []string{"OPENVPN_USER"},
			PortForwardNote: "Audited privacy VPN; no port forwarding",
		},
		{
			ID:              "surfshark",
			Name:            "Surfshark",
			GluetunName:     "surfshark",
			Protocol:        "WireGuard / OpenVPN",
			Protocols:       []string{"wireguard", "openvpn"},
			PortForward:     "none",
			PortForwarding:  false,
			RegionVar:       "SERVER_COUNTRIES",
			DefaultRegion:   "Netherlands",
			QuickRegions:    quickCountries,
			WireGuardEnv:    []string{"WIREGUARD_PRIVATE_KEY", "WIREGUARD_ADDRESSES"},
			OpenVPNEnv:      []string{"OPENVPN_USER", "OPENVPN_PASSWORD"},
			PortForwardNote: "Standard WireGuard or OpenVPN config",
		},
		{
			ID:              "nordvpn",
			Name:            "NordVPN",
			GluetunName:     "nordvpn",
			Protocol:        "WireGuard (NordLynx)",
			Protocols:       []string{"wireguard", "openvpn"},
			PortForward:     "none",
			PortForwarding:  false,
			RegionVar:       "SERVER_COUNTRIES",
			DefaultRegion:   "Netherlands",
			QuickRegions:    quickCountries,
			WireGuardEnv:    []string{"WIREGUARD_PRIVATE_KEY"},
			OpenVPNEnv:      []string{"OPENVPN_USER", "OPENVPN_PASSWORD"},
			PortForwardNote: "WireGuard (NordLynx private key) or OpenVPN",
		},
		{
			ID:              "custom",
			Name:            "Custom WireGuard / OpenVPN",
			GluetunName:     "custom",
			Protocol:        "WireGuard / OpenVPN",
			Protocols:       []string{"wireguard", "openvpn"},
			PortForward:     "static",
			PortForwarding:  true,
			RegionVar:       "",
			DefaultRegion:   "",
			WireGuardEnv:    []string{"WIREGUARD_PRIVATE_KEY", "WIREGUARD_PUBLIC_KEY", "WIREGUARD_ENDPOINT_IP", "WIREGUARD_ENDPOINT_PORT", "WIREGUARD_ADDRESSES"},
			OpenVPNEnv:      []string{"OPENVPN_CUSTOM_CONFIG"},
			PortForwardNote: "Bring your own wg0.conf or OpenVPN .ovpn file",
		},
	}
}

// FindPreset looks up a built-in VPN provider preset by ID.
func FindPreset(id string) (ProviderPreset, bool) {
	needle := strings.ToLower(strings.TrimSpace(id))
	for _, p := range BuiltinPresets() {
		if p.ID == needle {
			return p, true
		}
	}
	return ProviderPreset{}, false
}

// SupportsProtocol returns true when the preset supports the requested vpn_type ("wireguard" or "openvpn").
func (p ProviderPreset) SupportsProtocol(proto string) bool {
	proto = strings.ToLower(strings.TrimSpace(proto))
	for _, s := range p.Protocols {
		if s == proto {
			return true
		}
	}
	return false
}

// NormalizeControlURL validates a Gluetun control URL (http/https only, no userinfo, host required)
// and strips any path, query, or fragment to canonical "scheme://host[:port]".
func NormalizeControlURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("control_url is required")
	}
	if !strings.Contains(raw, "://") {
		looksLikeScheme := false
		if colon := strings.IndexByte(raw, ':'); colon > 0 {
			rest := raw[colon+1:]
			if slash := strings.IndexByte(rest, '/'); slash >= 0 {
				rest = rest[:slash]
			}
			allDigits := len(rest) > 0
			for i := 0; i < len(rest); i++ {
				if rest[i] < '0' || rest[i] > '9' {
					allDigits = false
					break
				}
			}
			if !allDigits && !strings.HasPrefix(raw, "[") {
				looksLikeScheme = true
			}
		}
		if !looksLikeScheme {
			raw = "http://" + raw
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("control_url must be a valid http/https URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("control_url scheme must be http or https")
	}
	if u.User != nil {
		return "", errors.New("control_url must not contain credentials/userinfo")
	}
	if u.Host == "" {
		return "", errors.New("control_url must include a host")
	}
	return scheme + "://" + u.Host, nil
}

var (
	vpnNAT64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	vpnNAT64LocalPrefix = netip.MustParsePrefix("64:ff9b:1::/48")
	vpn6to4Prefix       = netip.MustParsePrefix("2002::/16")
	vpnAWSIMDS6         = netip.MustParseAddr("fd00:ec2::254")
	vpnAzureWireV4      = netip.MustParseAddr("168.63.129.16")
	vpnAlibabaIMDSV4    = netip.MustParseAddr("100.100.100.200")
)

func isForbiddenVPNEmbeddedV4(v4 netip.Addr) bool {
	return v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() || v4.IsMulticast() || v4.IsUnspecified() || v4 == vpnAzureWireV4 || v4 == vpnAlibabaIMDSV4
}

// checkVPNDialAddress enforces dial-time SSRF protection on Gluetun HTTP control probes:
// loopback (127.0.0.1, ::1) and RFC1918/CGNAT LAN/Docker hosts remain allowed while cloud
// metadata (169.254.0.0/16, 168.63.129.16, 100.100.100.200, fd00:ec2::254, NAT64 64:ff9b::/96
// & 64:ff9b:1::/48, 6to4 2002::/16), scoped IPv6, link-local (fe80::/10), multicast, and
// unspecified addresses are blocked at socket dial time.
func checkVPNDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return fmt.Errorf("invalid dial IP %q", host)
	}
	addr = addr.Unmap()
	if addr.Zone() != "" {
		return fmt.Errorf("vpn probe dial blocked for scoped IPv6 address %s", addr.String())
	}
	if vpnNAT64LocalPrefix.Contains(addr) {
		return fmt.Errorf("vpn probe dial blocked for local NAT64 address %s", addr.String())
	}
	if vpnNAT64Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		if isForbiddenVPNEmbeddedV4(embedded) {
			return fmt.Errorf("vpn probe dial blocked for NAT64 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if vpn6to4Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		if isForbiddenVPNEmbeddedV4(embedded) {
			return fmt.Errorf("vpn probe dial blocked for 6to4 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return fmt.Errorf("vpn probe dial blocked for forbidden address %s", addr.String())
	}
	if addr == vpnAWSIMDS6 || addr == vpnAzureWireV4 || addr == vpnAlibabaIMDSV4 {
		return fmt.Errorf("vpn probe dial blocked for metadata address %s", addr.String())
	}
	return nil
}

func newHardenedProbeClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   4 * time.Second,
		KeepAlive: 15 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return checkVPNDialAddress(address)
		},
	}
	return &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil, // never route local LAN/Docker Gluetun probes through env HTTP_PROXY
			DialContext:           dialer.DialContext,
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: 4 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func applyControlAuth(req *http.Request, auth ControlAuth) {
	switch strings.ToLower(strings.TrimSpace(auth.Mode)) {
	case "apikey":
		if auth.Secret != "" {
			req.Header.Set("X-API-Key", auth.Secret)
		}
	case "basic":
		if auth.Username != "" || auth.Secret != "" {
			req.SetBasicAuth(auth.Username, auth.Secret)
		}
	}
}

func doGluetunGET(ctx context.Context, client *http.Client, targetURL string, auth ControlAuth) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, nil, err
	}
	applyControlAuth(req, auth)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, nil, fmt.Errorf("%w (%d)", ErrRedirect, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, nil, fmt.Errorf("%w (HTTP %d): configure Gluetun API Key or Basic Auth in Settings → VPN", ErrAuthFailed, resp.StatusCode)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeBodyBytes))
	return resp.StatusCode, raw, nil
}

// ProbeGluetun queries a Gluetun v3 sidecar's control server (e.g. http://gluetun:8000) for live VPN status,
// public IP, and forwarded port, supporting Gluetun v3 API Key and Basic authentication.
func ProbeGluetun(ctx context.Context, controlURL string, auth ControlAuth, ledger *movies.Service) (GluetunStatus, error) {
	normURL, err := NormalizeControlURL(controlURL)
	if err != nil {
		return GluetunStatus{}, err
	}
	u, _ := url.Parse(normURL)
	if ledger != nil {
		_ = ledger.RecordOutboundHost(ctx, u.Host, "Gluetun VPN control probe")
	}

	client := newHardenedProbeClient()
	status := GluetunStatus{ControlURL: normURL}

	// 1. VPN daemon status check (/v1/vpn/status, fallback /v1/openvpn/status)
	var statusEndpointReachable bool
	for _, stPath := range []string{"/v1/vpn/status", "/v1/openvpn/status"} {
		code, raw, derr := doGluetunGET(ctx, client, normURL+stPath, auth)
		if derr != nil {
			if errors.Is(derr, ErrAuthFailed) || errors.Is(derr, ErrRedirect) {
				return status, derr
			}
			return status, fmt.Errorf("gluetun unreachable: %w", derr)
		}
		if code == http.StatusNotFound {
			continue
		}
		if code == http.StatusOK {
			statusEndpointReachable = true
			var stData struct {
				Status string `json:"status"`
			}
			if json.Unmarshal(raw, &stData) == nil && strings.TrimSpace(stData.Status) != "" {
				status.VPNStatus = strings.ToLower(strings.TrimSpace(stData.Status))
			}
			break
		}
	}

	// 2. Public IP check (/v1/publicip/ip)
	ipCode, ipRaw, ipErr := doGluetunGET(ctx, client, normURL+"/v1/publicip/ip", auth)
	if ipErr != nil {
		if errors.Is(ipErr, ErrAuthFailed) || errors.Is(ipErr, ErrRedirect) {
			return status, ipErr
		}
		if !statusEndpointReachable {
			return status, fmt.Errorf("gluetun unreachable: %w", ipErr)
		}
	} else if ipCode == http.StatusOK {
		var ipData struct {
			PublicIP string `json:"public_ip"`
			Country  string `json:"country"`
		}
		if json.Unmarshal(ipRaw, &ipData) == nil {
			// Only a real IP address counts: the answer is shown in the UI and, on Gluetun versions
			// without a status route, is the only evidence that the tunnel is up.
			if addr, perr := netip.ParseAddr(strings.TrimSpace(ipData.PublicIP)); perr == nil {
				status.PublicIP = addr.String()
			}
			status.Country = strings.TrimSpace(ipData.Country)
			if len(status.Country) > 64 {
				status.Country = strings.ToValidUTF8(status.Country[:64], "")
			}
		}
	} else if !statusEndpointReachable {
		return status, fmt.Errorf("%w (HTTP %d)", ErrUnexpectedHTTP, ipCode)
	}

	// Determine live tunnel state:
	// - If Gluetun reports /v1/vpn/status, trust "running" (even when PUBLICIP_ENABLED=off).
	// - Otherwise fall back to presence of a non-empty public_ip.
	if status.VPNStatus != "" {
		status.Connected = status.VPNStatus == "running"
	} else {
		status.StatusRouteMissing = true
		status.Connected = status.PublicIP != ""
	}

	// 3. Forwarded port check (/v1/portforward, fallback /v1/openvpn/portforwarded)
	for _, pfPath := range []string{"/v1/portforward", "/v1/openvpn/portforwarded"} {
		pCode, pRaw, pErr := doGluetunGET(ctx, client, normURL+pfPath, auth)
		if pErr != nil {
			if errors.Is(pErr, ErrAuthFailed) {
				status.PortForwardDetail = "Port-forward route not authorized on Gluetun (add /v1/portforward to Gluetun auth/config.toml)"
			}
			break
		}
		if pCode == http.StatusNotFound {
			continue
		}
		if pCode == http.StatusOK {
			var pData struct {
				Port  int   `json:"port"`
				Ports []int `json:"ports"`
			}
			if json.Unmarshal(pRaw, &pData) == nil {
				port := pData.Port
				if port == 0 && len(pData.Ports) > 0 {
					port = pData.Ports[0]
				}
				if port >= 1024 && port <= 65535 {
					status.ForwardedPort = port
				}
			}
			break
		}
	}

	if status.Connected {
		switch {
		case status.PublicIP != "" && status.Country != "":
			status.Detail = fmt.Sprintf("VPN tunnel active (%s, %s)", status.PublicIP, status.Country)
		case status.PublicIP != "":
			status.Detail = fmt.Sprintf("VPN tunnel active (%s)", status.PublicIP)
		default:
			status.Detail = "VPN tunnel running (public IP lookup disabled on Gluetun)"
		}
	} else if status.VPNStatus != "" && status.VPNStatus != "running" {
		status.Detail = fmt.Sprintf("Gluetun reachable, but VPN tunnel status is %q", status.VPNStatus)
	} else {
		status.Detail = "Gluetun reachable, but tunnel IP not yet assigned"
	}
	return status, nil
}
