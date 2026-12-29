package vpn

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	defaultCheckInterval = time.Minute
	// activeCheckInterval is how often the tunnel is checked while the built-in engine has
	// torrents running.
	activeCheckInterval = 15 * time.Second
	// egressRecheckEvery is how long a confirmed own public address stays trusted while
	// Gluetun keeps reporting the same address.
	egressRecheckEvery = 5 * time.Minute
)

// EgressFunc returns the public address Vibarr's own connections leave from.
type EgressFunc func(ctx context.Context) (string, error)

// egressLookupURLs answer with the caller's public address as plain text.
var egressLookupURLs = []string{"https://ipinfo.io/ip", "https://api.ipify.org"}

// lookupOwnPublicIP asks a public address service which address Vibarr's traffic comes from.
// It dials directly, like the torrent engine, never through a configured HTTP proxy.
func lookupOwnPublicIP(ctx context.Context) (string, error) {
	client := &http.Client{
		Timeout: 6 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil,
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: 6 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	var lastErr error
	for _, u := range egressLookupURLs {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = errors.New("address lookup answered " + resp.Status)
			continue
		}
		if addr, err := netip.ParseAddr(strings.TrimSpace(string(raw))); err == nil {
			return addr.Unmap().String(), nil
		}
		lastErr = errors.New("address lookup gave no address")
	}
	if lastErr == nil {
		lastErr = errors.New("no address lookup service configured")
	}
	return "", lastErr
}

// hasTunnelInterface reports whether this network namespace's default IPv4 route to the
// internet actually leaves via a running VPN tunnel device, which is true when Vibarr shares
// Gluetun's network and false when an unrelated host wg0/tun0 exists alongside a normal LAN route.
func hasTunnelInterface() bool {
	defaultV4, okV4 := defaultPublicIPv4Source()
	if !okV4 {
		return false
	}
	defaultV6, okV6 := defaultPublicIPv6Source()
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	list := collectTunnelIfaces(ifaces)
	return defaultRoutesUseTunnel(defaultV4, defaultV6, okV6, list)
}

// LocalAddrMatchesDefaultRoute reports whether an accepted socket's local address matches the
// machine's current default route to the internet (e.g., tun0/wg0 in a VPN sidecar, or the
// active interface behind a router-level VPN). It rejects incoming connections arriving on a
// non-default interface such as a container bridge alongside a VPN tunnel.
func LocalAddrMatchesDefaultRoute(local netip.Addr) bool {
	if !local.IsValid() {
		return false
	}
	local = local.Unmap()
	if local.IsLoopback() {
		return false
	}
	if local.Is4() {
		def, ok := defaultPublicIPv4Source()
		return ok && def == local
	}
	if local.Is6() {
		def, ok := defaultPublicIPv6Source()
		return ok && def == local
	}
	return false
}

func defaultPublicIPv4Source() (netip.Addr, bool) {
	return defaultPublicSource("udp4", "1.1.1.1:53")
}

func defaultPublicIPv6Source() (netip.Addr, bool) {
	addr, ok := defaultPublicSource("udp6", "[2606:4700:4700::1111]:53")
	if !ok || !addr.Is6() || addr.IsLinkLocalUnicast() || addr.IsLoopback() {
		return netip.Addr{}, false
	}
	return addr, true
}

// ipv6LeavesOutsideTunnel reports whether a public IPv6 address can be reached without a tunnel
// device. It opens a real connection, so IPv6 that a VPN firewall drops does not count.
func ipv6LeavesOutsideTunnel(ctx context.Context) bool {
	if _, ok := defaultPublicIPv6Source(); !ok {
		return false
	}
	dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dctx, "tcp6", "[2606:4700:4700::1111]:443")
	if err != nil {
		return false
	}
	defer conn.Close()
	ta, ok := conn.LocalAddr().(*net.TCPAddr)
	if !ok {
		return true
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return true
	}
	src, _ := netip.AddrFromSlice(ta.IP)
	return !hasDefaultTunnelRoute(src, collectTunnelIfaces(ifaces))
}

func defaultPublicSource(network, target string) (netip.Addr, bool) {
	conn, err := net.DialTimeout(network, target, time.Second)
	if err != nil {
		return netip.Addr{}, false
	}
	defer conn.Close()
	ua, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || ua == nil {
		return netip.Addr{}, false
	}
	addr, ok := netip.AddrFromSlice(ua.IP)
	if !ok {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

type tunnelIface struct {
	name  string
	up    bool
	addrs []netip.Addr
}

func collectTunnelIfaces(ifaces []net.Interface) []tunnelIface {
	list := make([]tunnelIface, 0, len(ifaces))
	for _, ifc := range ifaces {
		ti := tunnelIface{name: ifc.Name, up: ifc.Flags&net.FlagUp != 0}
		if addrs, err := ifc.Addrs(); err == nil {
			for _, a := range addrs {
				var ip net.IP
				switch v := a.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if parsed, ok := netip.AddrFromSlice(ip); ok {
					ti.addrs = append(ti.addrs, parsed.Unmap())
				}
			}
		}
		list = append(list, ti)
	}
	return list
}

// defaultRoutesUseTunnel returns true when IPv4 exits through a tunnel interface and either
// no global IPv6 default route exists or IPv6 also exits through a tunnel interface.
func defaultRoutesUseTunnel(defaultV4, defaultV6 netip.Addr, hasV6 bool, ifaces []tunnelIface) bool {
	if !hasDefaultTunnelRoute(defaultV4, ifaces) {
		return false
	}
	if hasV6 && defaultV6.IsValid() && !hasDefaultTunnelRoute(defaultV6, ifaces) {
		return false
	}
	return true
}

func hasDefaultTunnelRoute(defaultIP netip.Addr, ifaces []tunnelIface) bool {
	if !defaultIP.IsValid() {
		return false
	}
	target := defaultIP.Unmap()
	for _, ifc := range ifaces {
		name := strings.ToLower(ifc.name)
		if !ifc.up || strings.HasPrefix(name, "tunl") || !(strings.HasPrefix(name, "tun") || strings.HasPrefix(name, "wg")) {
			continue
		}
		for _, a := range ifc.addrs {
			if a.Unmap() == target {
				return true
			}
		}
	}
	return false
}

func isLoopbackControlURL(controlURL string) bool {
	u, err := url.Parse(strings.TrimSpace(controlURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

func sameAddress(a, b string) bool {
	x, err1 := netip.ParseAddr(strings.TrimSpace(a))
	y, err2 := netip.ParseAddr(strings.TrimSpace(b))
	return err1 == nil && err2 == nil && x.Unmap() == y.Unmap()
}

// routeVerdict records whether Vibarr's own traffic was found to leave through the tunnel
// whose public address Gluetun reported.
type routeVerdict struct {
	ok        bool
	shared    bool // confirmed by the local tunnel device, not by an address lookup
	reason    string
	gluetunIP string
	at        time.Time
}

const (
	reasonRouteUnchecked = "Vibarr is still checking that its own traffic goes through the VPN"
	reasonRouteLookup    = "Vibarr could not confirm that its own traffic goes through the VPN (its public address could not be looked up)"
	reasonRouteNoAddress = "Vibarr could not confirm that its own traffic goes through the VPN: Gluetun did not report its public address. " +
		"Turn on Gluetun's public IP lookup, or run Vibarr inside Gluetun's network (network_mode: \"service:gluetun\")"
	reasonRouteMismatch = "Vibarr's own traffic does not go through the VPN: it leaves from a different public address than Gluetun. " +
		"Run Vibarr inside Gluetun's network (network_mode: \"service:gluetun\") so the built-in torrent engine is protected"
	reasonRouteIPv6 = "Vibarr's IPv6 traffic leaves outside the VPN. " +
		"Run Vibarr inside Gluetun's network (network_mode: \"service:gluetun\"), or turn off IPv6 where Vibarr runs"
)

// verifyRoute checks that Vibarr's own traffic uses the tunnel Gluetun reports as connected.
// Sharing Gluetun's network is recognised locally; otherwise Vibarr's public address must equal
// Gluetun's and its IPv6 traffic must not leave outside the tunnel. The result is kept for TunnelUp, which never probes.
func (g *Guard) verifyRoute(ctx context.Context, controlURL, gluetunIP string) {
	g.routeMu.Lock()
	defer g.routeMu.Unlock()
	g.mu.Lock()
	local, egress, ipv6Bypass, prev, now := g.localTunnel, g.egress, g.ipv6Bypass, g.route, g.now()
	g.mu.Unlock()

	verdict := routeVerdict{gluetunIP: gluetunIP, at: now}
	switch {
	case isLoopbackControlURL(controlURL) && local != nil && local():
		verdict.ok, verdict.shared = true, true
	case prev.ok && !prev.shared && prev.gluetunIP == gluetunIP && !prev.at.IsZero() && now.Sub(prev.at) < egressRecheckEvery:
		return
	case strings.TrimSpace(gluetunIP) == "":
		verdict.reason = reasonRouteNoAddress
	case egress == nil:
		verdict.reason = reasonRouteLookup
	default:
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		own, err := egress(lctx)
		cancel()
		switch {
		case err != nil:
			verdict.reason = reasonRouteLookup
		case !sameAddress(own, gluetunIP):
			verdict.reason = reasonRouteMismatch
		case ipv6Bypass != nil && ipv6Bypass(context.WithoutCancel(ctx)):
			verdict.reason = reasonRouteIPv6
		default:
			verdict.ok = true
		}
	}
	g.mu.Lock()
	g.route = verdict
	g.mu.Unlock()
	if prev.ok != verdict.ok || prev.reason != verdict.reason {
		if verdict.ok {
			slog.Info("vpn guard: Vibarr's own traffic goes through the VPN")
		} else {
			slog.Warn("vpn guard: built-in torrent traffic blocked", "reason", verdict.reason)
		}
	}
}
