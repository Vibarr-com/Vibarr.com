package vpn

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/curve25519"
)

const (
	MaxWireGuardConfigBytes = 32 << 10 // 32 KiB
	MaxWireGuardLineBytes   = 4 << 10  // 4 KiB
	MaxWireGuardPeers       = 64
)

type Finding struct {
	Severity string `json:"severity"` // error | warning | info
	Code     string `json:"code"`
	Section  string `json:"section"` // "" | "Interface" | "Peer[0]"
	Line     int    `json:"line"`
	Message  string `json:"message"` // NEVER includes secret values or hook text
}

type PeerSummary struct {
	PublicKeyFP string   `json:"public_key_fp"`
	HasPSK      bool     `json:"has_preshared_key"`
	Endpoint    string   `json:"endpoint"`
	AllowedIPs  []string `json:"allowed_ips"`
	Keepalive   int      `json:"persistent_keepalive"`
	FullV4      bool     `json:"full_tunnel_v4"`
	FullV6      bool     `json:"full_tunnel_v6"`
}

type ValidationReport struct {
	Valid                bool          `json:"valid"`
	InterfacePublicKeyFP string        `json:"interface_public_key_fp"`
	Addresses            []string      `json:"addresses"`
	DNS                  []string      `json:"dns"`
	MTU                  int           `json:"mtu"`
	ListenPort           int           `json:"listen_port"`
	Peers                []PeerSummary `json:"peers"`
	Findings             []Finding     `json:"findings"`
}

func keyFingerprint(raw32 []byte) string {
	sum := sha256.Sum256(raw32)
	return hex.EncodeToString(sum[:8]) // 16 hex chars (first 8 bytes of SHA-256)
}

func decodeWGKey(val string) ([]byte, bool) {
	if len(val) != 44 {
		return nil, false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(val)
	if err != nil || len(raw) != 32 {
		return nil, false
	}
	allZero := true
	for _, b := range raw {
		if b != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		clear(raw)
		return nil, false
	}
	return raw, true
}

func isValidDNSLabelHost(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		host = strings.TrimSuffix(host, ".")
		if host == "" {
			return false
		}
	}
	labels := strings.Split(host, ".")
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 {
			return false
		}
		if lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return false
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

// ParseAndValidateWireGuard performs a pure in-memory security & structural validation of a
// WireGuard .conf file. It performs no I/O, executes no hooks, and NEVER echoes raw PrivateKey,
// PresharedKey, or shell hook values in the returned ValidationReport.
func ParseAndValidateWireGuard(raw string) ValidationReport {
	rep := ValidationReport{
		Addresses: []string{},
		DNS:       []string{},
		Peers:     []PeerSummary{},
		Findings:  []Finding{},
	}
	addFinding := func(sev, code, section string, line int, msg string) {
		rep.Findings = append(rep.Findings, Finding{
			Severity: sev,
			Code:     code,
			Section:  section,
			Line:     line,
			Message:  msg,
		})
	}
	finalize := func() ValidationReport {
		rep.Valid = true
		for _, f := range rep.Findings {
			if f.Severity == "error" {
				rep.Valid = false
				break
			}
		}
		return rep
	}

	if len(raw) > MaxWireGuardConfigBytes {
		addFinding("error", "too_large", "", 0, "WireGuard configuration exceeds 32 KiB safety limit")
		return finalize()
	}
	if strings.IndexByte(raw, 0) >= 0 {
		addFinding("error", "nul_byte", "", 0, "WireGuard configuration contains forbidden NUL bytes")
		return finalize()
	}
	if !utf8.ValidString(raw) {
		addFinding("error", "bad_encoding", "", 0, "WireGuard configuration is not valid UTF-8")
		return finalize()
	}
	if strings.TrimSpace(raw) == "" {
		addFinding("error", "empty_config", "", 0, "WireGuard configuration is empty")
		return finalize()
	}

	type peerState struct {
		summary    PeerSummary
		seenKeys   map[string]bool
		pubKeyRaw  []byte
		hasV4Low   bool
		hasV4High  bool
		hasV6Low   bool
		hasV6High  bool
		startLine  int
		hasPubKey  bool
		hasAllowed bool
	}

	var (
		section      string // "" | "Interface" | "Peer"
		ifaceSeen    bool
		ifaceKeys    = map[string]bool{}
		ifacePubRaw  []byte
		hasIfacePriv bool
		dnsIPCount   int
		peers        []*peerState
		curPeer      *peerState
		seenPeerPubs = map[string]bool{}
	)

	lines := strings.Split(raw, "\n")
	for idx, rawLine := range lines {
		lineNo := idx + 1
		if len(rawLine) > MaxWireGuardLineBytes {
			addFinding("error", "line_too_long", section, lineNo, "Line exceeds 4 KiB safety limit")
			return finalize()
		}
		line := strings.TrimSuffix(rawLine, "\r")
		if hash := strings.IndexByte(line, '#'); hash >= 0 {
			line = line[:hash]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// Section header
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			secName := strings.TrimSpace(line[1 : len(line)-1])
			switch strings.ToLower(secName) {
			case "interface":
				if ifaceSeen {
					addFinding("error", "duplicate_section", "Interface", lineNo, "Duplicate [Interface] section")
				}
				ifaceSeen = true
				section = "Interface"
				curPeer = nil
			case "peer":
				if len(peers) >= MaxWireGuardPeers {
					addFinding("error", "too_many_peers", "", lineNo, "Configuration exceeds 64 peer limit")
					return finalize()
				}
				ps := &peerState{
					summary:   PeerSummary{AllowedIPs: []string{}},
					seenKeys:  map[string]bool{},
					startLine: lineNo,
				}
				peers = append(peers, ps)
				curPeer = ps
				section = "Peer"
			default:
				addFinding("error", "unknown_section", "", lineNo, "Unknown section header (only [Interface] and [Peer] are allowed)")
				section = "Unknown"
				curPeer = nil
			}
			continue
		}

		curSecLabel := section
		if section == "Peer" && curPeer != nil {
			curSecLabel = "Peer[" + strconv.Itoa(len(peers)-1) + "]"
		}

		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			addFinding("error", "syntax_error", curSecLabel, lineNo, "Expected key = value directive")
			continue
		}
		keyRaw := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		key := strings.ToLower(keyRaw)

		if section == "" {
			addFinding("error", "outside_section", "", lineNo, "Directive appears before any [Interface] or [Peer] section")
			continue
		}
		if section == "Unknown" {
			continue
		}

		// Dangerous shell hooks anywhere -> always ERROR, never echo value
		switch key {
		case "preup", "postup", "predown", "postdown":
			addFinding("error", "shell_hook_present", curSecLabel, lineNo, "Shell hooks (PreUp/PostUp/PreDown/PostDown) are never executed by Vibarr or Gluetun; remove them")
			continue
		}

		if section == "Interface" {
			switch key {
			case "privatekey":
				if ifaceKeys[key] {
					addFinding("error", "duplicate_key", "Interface", lineNo, "Duplicate PrivateKey directive")
					continue
				}
				ifaceKeys[key] = true
				hasIfacePriv = true
				privBytes, ok := decodeWGKey(val)
				if !ok {
					addFinding("error", "bad_key", "Interface", lineNo, "PrivateKey must be a strict 32-byte base64 WireGuard key")
					continue
				}
				pubBytes, err := curve25519.X25519(privBytes, curve25519.Basepoint)
				clear(privBytes)
				if err != nil || len(pubBytes) != 32 {
					addFinding("error", "bad_key", "Interface", lineNo, "PrivateKey failed Curve25519 public key derivation")
					continue
				}
				ifacePubRaw = pubBytes
				rep.InterfacePublicKeyFP = keyFingerprint(pubBytes)

			case "address":
				for _, part := range strings.Split(val, ",") {
					tok := strings.TrimSpace(part)
					if tok == "" {
						continue
					}
					var pfx netip.Prefix
					if strings.Contains(tok, "/") {
						p, err := netip.ParsePrefix(tok)
						if err != nil {
							addFinding("error", "bad_address", "Interface", lineNo, "Invalid Address CIDR in [Interface]")
							continue
						}
						pfx = p
					} else {
						addr, err := netip.ParseAddr(tok)
						if err != nil {
							addFinding("error", "bad_address", "Interface", lineNo, "Invalid Address IP in [Interface]")
							continue
						}
						pfx = netip.PrefixFrom(addr, addr.BitLen())
					}
					rep.Addresses = append(rep.Addresses, pfx.String())
				}

			case "dns":
				for _, part := range strings.Split(val, ",") {
					tok := strings.TrimSpace(part)
					if tok == "" {
						continue
					}
					if addr, err := netip.ParseAddr(tok); err == nil {
						dnsIPCount++
						rep.DNS = append(rep.DNS, addr.String())
					} else if isValidDNSLabelHost(tok) {
						rep.DNS = append(rep.DNS, tok)
						addFinding("info", "dns_search_domain", "Interface", lineNo, "DNS entry is a search domain rather than a resolver IP")
					} else {
						addFinding("error", "bad_dns", "Interface", lineNo, "Invalid DNS entry in [Interface]")
					}
				}

			case "listenport":
				if ifaceKeys[key] {
					addFinding("error", "duplicate_key", "Interface", lineNo, "Duplicate ListenPort directive")
					continue
				}
				ifaceKeys[key] = true
				p, err := strconv.Atoi(val)
				if err != nil || p < 1 || p > 65535 {
					addFinding("error", "bad_listen_port", "Interface", lineNo, "ListenPort must be an integer between 1 and 65535")
					continue
				}
				rep.ListenPort = p

			case "mtu":
				if ifaceKeys[key] {
					addFinding("error", "duplicate_key", "Interface", lineNo, "Duplicate MTU directive")
					continue
				}
				ifaceKeys[key] = true
				m, err := strconv.Atoi(val)
				if err != nil || m < 576 || m > 9000 {
					addFinding("error", "bad_mtu", "Interface", lineNo, "MTU must be an integer between 576 and 9000")
					continue
				}
				rep.MTU = m
				if m < 1280 || m > 1500 {
					addFinding("warning", "mtu_unusual", "Interface", lineNo, "MTU outside standard 1280..1500 WireGuard range may cause fragmentation")
				}

			case "table", "saveconfig", "fwmark":
				addFinding("warning", "ignored_directive", "Interface", lineNo, "wg-quick directive ("+keyRaw+") is ignored by Gluetun/rootless WireGuard")

			default:
				addFinding("error", "unknown_directive", "Interface", lineNo, "Unknown directive in [Interface]")
			}
			continue
		}

		// [Peer] directives
		if section == "Peer" && curPeer != nil {
			switch key {
			case "publickey":
				if curPeer.seenKeys[key] {
					addFinding("error", "duplicate_key", curSecLabel, lineNo, "Duplicate PublicKey directive in [Peer]")
					continue
				}
				curPeer.seenKeys[key] = true
				curPeer.hasPubKey = true
				pubBytes, ok := decodeWGKey(val)
				if !ok {
					addFinding("error", "bad_key", curSecLabel, lineNo, "PublicKey must be a strict 32-byte base64 WireGuard key")
					continue
				}
				curPeer.pubKeyRaw = pubBytes
				fp := keyFingerprint(pubBytes)
				curPeer.summary.PublicKeyFP = fp
				if seenPeerPubs[fp] {
					addFinding("error", "duplicate_peer", curSecLabel, lineNo, "Duplicate peer PublicKey detected")
				}
				seenPeerPubs[fp] = true

			case "presharedkey":
				if curPeer.seenKeys[key] {
					addFinding("error", "duplicate_key", curSecLabel, lineNo, "Duplicate PresharedKey directive in [Peer]")
					continue
				}
				curPeer.seenKeys[key] = true
				pskBytes, ok := decodeWGKey(val)
				if !ok {
					addFinding("error", "bad_key", curSecLabel, lineNo, "PresharedKey must be a strict 32-byte base64 WireGuard key")
					continue
				}
				clear(pskBytes)
				curPeer.summary.HasPSK = true

			case "endpoint":
				if curPeer.seenKeys[key] {
					addFinding("error", "duplicate_key", curSecLabel, lineNo, "Duplicate Endpoint directive in [Peer]")
					continue
				}
				curPeer.seenKeys[key] = true
				host, portStr, err := net.SplitHostPort(val)
				if err != nil {
					addFinding("error", "bad_endpoint", curSecLabel, lineNo, "Endpoint must be host:port (wrap IPv6 addresses in brackets)")
					continue
				}
				port, perr := strconv.Atoi(portStr)
				if perr != nil || port < 1 || port > 65535 {
					addFinding("error", "bad_endpoint", curSecLabel, lineNo, "Endpoint port must be between 1 and 65535")
					continue
				}
				if ip, ierr := netip.ParseAddr(host); ierr == nil {
					if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
						addFinding("warning", "endpoint_private", curSecLabel, lineNo, "Endpoint uses a private/loopback IP address")
					}
				} else if !isValidDNSLabelHost(host) {
					addFinding("error", "bad_endpoint", curSecLabel, lineNo, "Endpoint host is neither a valid IP nor a valid DNS hostname")
					continue
				}
				curPeer.summary.Endpoint = val

			case "allowedips":
				curPeer.hasAllowed = true
				for _, part := range strings.Split(val, ",") {
					tok := strings.TrimSpace(part)
					if tok == "" {
						continue
					}
					pfx, err := netip.ParsePrefix(tok)
					if err != nil {
						addFinding("error", "bad_allowed_ips", curSecLabel, lineNo, "Invalid CIDR in AllowedIPs")
						continue
					}
					if pfx != pfx.Masked() {
						addFinding("warning", "allowedips_not_masked", curSecLabel, lineNo, "AllowedIPs CIDR has host bits set (expected network prefix)")
					}
					canon := pfx.Masked().String()
					curPeer.summary.AllowedIPs = append(curPeer.summary.AllowedIPs, pfx.String())
					switch canon {
					case "0.0.0.0/0":
						curPeer.summary.FullV4 = true
					case "0.0.0.0/1":
						curPeer.hasV4Low = true
					case "128.0.0.0/1":
						curPeer.hasV4High = true
					case "::/0":
						curPeer.summary.FullV6 = true
					case "::/1":
						curPeer.hasV6Low = true
					case "8000::/1":
						curPeer.hasV6High = true
					}
				}

			case "persistentkeepalive":
				if curPeer.seenKeys[key] {
					addFinding("error", "duplicate_key", curSecLabel, lineNo, "Duplicate PersistentKeepalive directive")
					continue
				}
				curPeer.seenKeys[key] = true
				if strings.EqualFold(val, "off") {
					curPeer.summary.Keepalive = 0
					continue
				}
				ka, err := strconv.Atoi(val)
				if err != nil || ka < 0 || ka > 65535 {
					addFinding("error", "bad_keepalive", curSecLabel, lineNo, "PersistentKeepalive must be 'off' or 0..65535")
					continue
				}
				curPeer.summary.Keepalive = ka
				if ka >= 1 && ka <= 9 {
					addFinding("warning", "keepalive_aggressive", curSecLabel, lineNo, "PersistentKeepalive below 10 seconds is unnecessarily aggressive")
				}

			default:
				addFinding("error", "unknown_directive", curSecLabel, lineNo, "Unknown directive in [Peer]")
			}
		}
	}

	// Cross-section checks
	if !ifaceSeen {
		addFinding("error", "missing_interface", "", 0, "Missing required [Interface] section")
	} else {
		if !hasIfacePriv {
			addFinding("error", "missing_private_key", "Interface", 0, "[Interface] is missing required PrivateKey")
		}
		if len(rep.Addresses) == 0 {
			addFinding("error", "bad_address", "Interface", 0, "[Interface] is missing required Address")
		}
		if dnsIPCount == 0 {
			addFinding("warning", "dns_leak_risk", "Interface", 0, "No DNS resolver IP configured in [Interface]; DNS queries may leak outside the tunnel")
		}
	}

	if len(peers) == 0 {
		addFinding("error", "missing_peer", "", 0, "At least one [Peer] section is required")
	}

	for i, ps := range peers {
		secLabel := "Peer[" + strconv.Itoa(i) + "]"
		if ps.hasV4Low && ps.hasV4High {
			ps.summary.FullV4 = true
		}
		if ps.hasV6Low && ps.hasV6High {
			ps.summary.FullV6 = true
		}
		if !ps.hasPubKey {
			addFinding("error", "missing_public_key", secLabel, ps.startLine, "[Peer] is missing required PublicKey")
		}
		if len(ifacePubRaw) == 32 && len(ps.pubKeyRaw) == 32 && keyFingerprint(ifacePubRaw) == keyFingerprint(ps.pubKeyRaw) {
			// Verify exact byte equality as well
			same := true
			for j := 0; j < 32; j++ {
				if ifacePubRaw[j] != ps.pubKeyRaw[j] {
					same = false
					break
				}
			}
			if same {
				addFinding("error", "self_peer", secLabel, ps.startLine, "[Peer] PublicKey matches the [Interface] derived public key")
			}
		}
		if ps.summary.Endpoint == "" {
			addFinding("warning", "no_endpoint", secLabel, ps.startLine, "[Peer] has no Endpoint configured")
		}
		if !ps.hasAllowed || len(ps.summary.AllowedIPs) == 0 {
			addFinding("error", "bad_allowed_ips", secLabel, ps.startLine, "[Peer] is missing AllowedIPs")
		} else if !ps.summary.FullV4 && !ps.summary.FullV6 {
			addFinding("warning", "split_tunnel_leak", secLabel, ps.startLine, "AllowedIPs does not route 0.0.0.0/0 or ::/0 — split-tunnel torrent traffic may leak outside VPN")
		} else if ps.summary.FullV4 && !ps.summary.FullV6 {
			addFinding("warning", "ipv6_leak", secLabel, ps.startLine, "IPv4 is full-tunnel (0.0.0.0/0) but IPv6 is not routed (::/0); dual-stack hosts may leak IPv6 traffic")
		} else if ps.summary.FullV6 && !ps.summary.FullV4 {
			addFinding("warning", "ipv4_leak", secLabel, ps.startLine, "IPv6 is full-tunnel (::/0) but IPv4 is not routed (0.0.0.0/0); IPv4 torrent traffic may leak outside VPN")
		}
		rep.Peers = append(rep.Peers, ps.summary)
		clear(ps.pubKeyRaw)
	}
	clear(ifacePubRaw)

	return finalize()
}
