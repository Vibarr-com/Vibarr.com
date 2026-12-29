package diagnostics

import (
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/netguard"
)

// Overall answers of the remote access card.
const (
	RemoteReachable   = "reachable"
	RemoteHomeOnly    = "home_only"
	RemoteUnreachable = "unreachable"
	RemoteUnknown     = "unknown"
)

const (
	remoteOK   = "ok"
	remoteWarn = "warn"
	remoteFail = "fail"
	remoteSkip = "skip"
)

const (
	// remoteEvidenceFresh is how recent an outside visit must be to explain away a self-test
	// that cannot connect; remoteEvidenceMaxAge is how long a visit counts as proof at all.
	remoteEvidenceFresh  = time.Hour
	remoteEvidenceMaxAge = 7 * 24 * time.Hour

	remoteCertExpirySoon     = 14 * 24 * time.Hour
	cloudflareUploadLimitMB  = 100
	remoteUploadProbeMB      = 200
	remoteUploadProbeBytes   = remoteUploadProbeMB << 20
	remoteSelfTestReplyBytes = 16
)

var remoteCarrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// RemoteAccessCheck is one line of the card. DetailKey names the cause; the UI has the words.
type RemoteAccessCheck struct {
	ID        string         `json:"id"`
	Status    string         `json:"status"`
	DetailKey string         `json:"detail_key"`
	Params    map[string]any `json:"params"`
}

type RemoteAccessReport struct {
	State     string              `json:"state"`
	CheckedAt string              `json:"checked_at"`
	PublicURL string              `json:"public_url"`
	Checks    []RemoteAccessCheck `json:"checks"`
}

// RemoteAccessInput is everything the checks look at; none of them contacts anything.
type RemoteAccessInput struct {
	Now         time.Time
	BindHost    string
	Port        int
	InContainer bool
	PublicURL   string
	Tunnel      bool

	// Probe is the last self-test of PublicURL, nil when there was none.
	Probe *RemoteProbeResult

	// UntrustedProxy is the private address of a sender whose proxy headers are being ignored.
	UntrustedProxy string

	OutsideAt   time.Time
	OutsideKind string
	// OutsideUnsure is set when a newer visit came through Cloudflare from a device that may be at home.
	OutsideUnsure bool
}

func (in RemoteAccessInput) host() string {
	u, err := url.Parse(in.PublicURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (in RemoteAccessInput) publicPort() string {
	u, err := url.Parse(in.PublicURL)
	if err != nil {
		return ""
	}
	return remoteURLPort(u)
}

func remoteURLPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "http" {
		return "80"
	}
	return "443"
}

func (in RemoteAccessInput) seenWithin(d time.Duration) bool {
	return !in.OutsideAt.IsZero() && in.Now.Sub(in.OutsideAt) <= d
}

func (in RemoteAccessInput) loopbackOnly() bool {
	host := strings.Trim(strings.TrimSpace(in.BindHost), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

func remoteCheck(id, status, key string, kv ...any) RemoteAccessCheck {
	params := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		params[kv[i].(string)] = kv[i+1]
	}
	return RemoteAccessCheck{ID: id, Status: status, DetailKey: key, Params: params}
}

// EvaluateRemoteAccess turns what is known into the card's state and its thirteen checks.
func EvaluateRemoteAccess(in RemoteAccessInput) RemoteAccessReport {
	if in.PublicURL == "" || (in.Probe != nil && in.Probe.URL != in.PublicURL) {
		in.Probe = nil
	}
	rep := RemoteAccessReport{PublicURL: in.PublicURL, State: remoteState(in)}
	if in.Probe != nil {
		rep.CheckedAt = in.Probe.At.UTC().Format(time.RFC3339)
	}
	rep.Checks = []RemoteAccessCheck{
		checkRemoteListen(in),
		checkRemoteContainer(in),
		checkRemoteDNS(in),
		checkRemoteSelfRequest(in),
		checkRemoteTLS(in),
		checkRemoteTrustedProxy(in),
		checkRemoteForwardedHeaders(in),
		checkRemoteWebSocket(in),
		checkRemoteRange(in),
		checkRemoteUploadLimit(in),
		checkRemotePortMapping(in),
		checkRemoteCGNAT(in),
		checkRemoteOutsideEvidence(in),
	}
	return rep
}

// remoteState is green only on proof: a request that came from outside. A certificate or proxy
// failure found now outweighs an older visit; a plain connection failure does not outweigh a
// visit from the last hour, because many routers cannot send a request back to themselves.
func remoteState(in RemoteAccessInput) string {
	fresh, recent := in.seenWithin(remoteEvidenceFresh), in.seenWithin(remoteEvidenceMaxAge)
	if in.loopbackOnly() && in.PublicURL == "" && !recent {
		return RemoteHomeOnly
	}
	if in.PublicURL == "" {
		if recent {
			return RemoteReachable
		}
		return RemoteHomeOnly
	}
	if in.Probe == nil {
		if recent {
			return RemoteReachable
		}
		return RemoteUnknown
	}
	switch in.Probe.DNS {
	case RemoteDNSNotFound:
		if fresh {
			return RemoteReachable
		}
		return RemoteUnreachable
	case RemoteDNSFailed:
		if recent {
			return RemoteReachable
		}
		return RemoteUnknown
	}
	if kind := remoteAddressKind(in.host(), in.Probe.Addrs); kind != remoteAddrPublic && !recent {
		if kind == remoteAddrCarrierNAT {
			return RemoteUnreachable
		}
		return RemoteHomeOnly
	}
	switch in.Probe.Self {
	case RemoteSelfRefused, RemoteSelfTimeout, RemoteSelfUnreachable:
		switch {
		case fresh:
			return RemoteReachable
		case recent:
			return RemoteUnknown
		}
		return RemoteUnreachable
	case RemoteSelfTLS, RemoteSelfOtherSite, RemoteSelfProxyDown, RemoteSelfRedirected, RemoteSelfRedirectLoop:
		return RemoteUnreachable
	case RemoteSelfNotAllowed:
		if recent {
			return RemoteReachable
		}
		return RemoteHomeOnly
	}
	if recent {
		return RemoteReachable
	}
	return RemoteUnknown
}

const (
	remoteAddrPublic     = "public"
	remoteAddrPrivate    = "private"
	remoteAddrVPN        = "vpn"
	remoteAddrCarrierNAT = "carrier_nat"
)

// remoteAddressKind says what sort of address a name leads to. One public address is enough
// for visitors to have a way in.
func remoteAddressKind(host string, addrs []netip.Addr) string {
	kind := remoteAddrPublic
	for _, a := range addrs {
		a = a.Unmap()
		switch {
		case remoteCarrierNAT.Contains(a):
			kind = remoteAddrCarrierNAT
			if strings.HasSuffix(strings.TrimSuffix(strings.ToLower(host), "."), ".ts.net") {
				kind = remoteAddrVPN
			}
		case a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified() || netguard.IsPrivateNetworkAddr(a):
			if kind == remoteAddrPublic {
				kind = remoteAddrPrivate
			}
		default:
			return remoteAddrPublic
		}
	}
	return kind
}

func checkRemoteListen(in RemoteAccessInput) RemoteAccessCheck {
	addr := in.BindHost
	if addr == "" {
		addr = "0.0.0.0"
	}
	if !in.loopbackOnly() {
		return remoteCheck("listen", remoteOK, "listen_ok", "address", addr, "port", in.Port)
	}
	arrives := in.Probe != nil && in.Probe.Self == RemoteSelfOK
	if arrives || in.Tunnel || in.seenWithin(remoteEvidenceMaxAge) {
		return remoteCheck("listen", remoteOK, "listen_loopback_behind_proxy", "address", addr, "port", in.Port)
	}
	return remoteCheck("listen", remoteFail, "listen_loopback_only", "address", addr, "port", in.Port)
}

func checkRemoteContainer(in RemoteAccessInput) RemoteAccessCheck {
	if !in.InContainer {
		return remoteCheck("container", remoteOK, "container_no")
	}
	if in.seenWithin(remoteEvidenceMaxAge) || (in.Probe != nil && in.Probe.Self == RemoteSelfOK) {
		return remoteCheck("container", remoteOK, "container_port_works", "port", in.Port)
	}
	return remoteCheck("container", remoteWarn, "container_check_port", "port", in.Port)
}

func checkRemoteDNS(in RemoteAccessInput) RemoteAccessCheck {
	const id = "dns"
	if in.PublicURL == "" {
		return remoteCheck(id, remoteSkip, "dns_no_address")
	}
	host := in.host()
	if in.Probe == nil {
		return remoteCheck(id, remoteSkip, "dns_not_tested", "host", host)
	}
	switch in.Probe.DNS {
	case RemoteDNSNotFound:
		return remoteCheck(id, remoteFail, "dns_not_found", "host", host)
	case RemoteDNSFailed:
		return remoteCheck(id, remoteWarn, "dns_lookup_failed", "host", host)
	}
	switch remoteAddressKind(host, in.Probe.Addrs) {
	case remoteAddrVPN:
		return remoteCheck(id, remoteWarn, "dns_private_network_vpn", "host", host)
	case remoteAddrPrivate:
		return remoteCheck(id, remoteWarn, "dns_private_address", "host", host)
	}
	return remoteCheck(id, remoteOK, "dns_ok", "host", host)
}

func checkRemoteSelfRequest(in RemoteAccessInput) RemoteAccessCheck {
	const id = "self_request"
	if in.PublicURL == "" {
		return remoteCheck(id, remoteSkip, "self_request_no_address")
	}
	if in.Probe == nil {
		return remoteCheck(id, remoteSkip, "self_request_not_tested")
	}
	p := in.Probe
	switch p.Self {
	case RemoteSelfOK:
		return remoteCheck(id, remoteOK, "self_request_ok")
	case RemoteSelfReplyLost:
		return remoteCheck(id, remoteWarn, "self_request_reply_lost")
	case RemoteSelfRefused, RemoteSelfTimeout, RemoteSelfUnreachable:
		if in.seenWithin(remoteEvidenceFresh) {
			return remoteCheck(id, remoteWarn, "self_request_hairpin")
		}
		return remoteCheck(id, remoteFail, "self_request_"+p.Self, "port", in.publicPort())
	case RemoteSelfNotAllowed:
		return remoteCheck(id, remoteFail, "self_request_not_allowed")
	case RemoteSelfTLS:
		return remoteCheck(id, remoteFail, "self_request_tls_failed")
	case RemoteSelfOtherSite:
		return remoteCheck(id, remoteFail, "self_request_other_site", "status", p.Status)
	case RemoteSelfProxyDown:
		return remoteCheck(id, remoteFail, "self_request_proxy_cannot_reach", "status", p.Status)
	case RemoteSelfBlocked:
		return remoteCheck(id, remoteWarn, "self_request_blocked", "status", p.Status)
	case RemoteSelfGate:
		return remoteCheck(id, remoteWarn, "self_request_tunnel_gate")
	case RemoteSelfSignIn:
		return remoteCheck(id, remoteWarn, "self_request_signin_first")
	case RemoteSelfRedirected:
		return remoteCheck(id, remoteFail, "self_request_redirected_away")
	case RemoteSelfRedirectLoop:
		return remoteCheck(id, remoteFail, "self_request_redirect_loop")
	}
	return remoteCheck(id, remoteSkip, "self_request_not_tested")
}

func checkRemoteTLS(in RemoteAccessInput) RemoteAccessCheck {
	const id = "tls"
	if in.Probe == nil {
		return remoteCheck(id, remoteSkip, "tls_not_tested")
	}
	switch p := in.Probe; p.TLS {
	case RemoteTLSOK:
		left := p.CertNotAfter.Sub(in.Now)
		days := max(int(left/(24*time.Hour)), 0)
		if left < remoteCertExpirySoon {
			return remoteCheck(id, remoteWarn, "tls_expiring", "days", days)
		}
		return remoteCheck(id, remoteOK, "tls_ok", "days", days)
	case RemoteTLSPlain:
		return remoteCheck(id, remoteWarn, "tls_plain_http")
	case RemoteTLSWrongName:
		return remoteCheck(id, remoteFail, "tls_wrong_name", "host", in.host())
	case RemoteTLSExpired, RemoteTLSNotYetValid, RemoteTLSSelfSigned, RemoteTLSHandshake:
		return remoteCheck(id, remoteFail, "tls_"+p.TLS)
	}
	return remoteCheck(id, remoteSkip, "tls_not_tested")
}

func (in RemoteAccessInput) seen() *RemoteSeen {
	if in.Probe == nil {
		return nil
	}
	return in.Probe.Seen
}

func checkRemoteTrustedProxy(in RemoteAccessInput) RemoteAccessCheck {
	const id = "trusted_proxy"
	seen := in.seen()
	if seen != nil && seen.Forwarded && !seen.PeerTrusted {
		if seen.PeerAddr == "" {
			return remoteCheck(id, remoteWarn, "trusted_proxy_missing_public")
		}
		return remoteCheck(id, remoteFail, "trusted_proxy_missing", "address", seen.PeerAddr)
	}
	if in.UntrustedProxy != "" {
		return remoteCheck(id, remoteWarn, "trusted_proxy_seen", "address", in.UntrustedProxy)
	}
	switch {
	case seen == nil:
		return remoteCheck(id, remoteSkip, "trusted_proxy_not_tested")
	case seen.Forwarded:
		return remoteCheck(id, remoteOK, "trusted_proxy_ok")
	}
	return remoteCheck(id, remoteOK, "trusted_proxy_none")
}

func checkRemoteForwardedHeaders(in RemoteAccessInput) RemoteAccessCheck {
	const id = "forwarded_headers"
	seen := in.seen()
	if seen == nil {
		return remoteCheck(id, remoteSkip, "forwarded_headers_not_tested")
	}
	https := strings.HasPrefix(in.PublicURL, "https://")
	switch {
	case !seen.HostKept:
		return remoteCheck(id, remoteWarn, "forwarded_headers_host_changed")
	case !seen.Forwarded && https && !seen.DirectTLS:
		return remoteCheck(id, remoteWarn, "forwarded_headers_missing")
	case !seen.Forwarded:
		return remoteCheck(id, remoteOK, "forwarded_headers_none_needed")
	case !seen.HasVisitor:
		return remoteCheck(id, remoteWarn, "forwarded_headers_no_visitor")
	case https && !seen.HTTPS && !seen.DirectTLS:
		return remoteCheck(id, remoteWarn, "forwarded_headers_no_scheme")
	}
	return remoteCheck(id, remoteOK, "forwarded_headers_ok")
}

func checkRemoteWebSocket(in RemoteAccessInput) RemoteAccessCheck {
	const id = "websocket"
	if in.Probe != nil {
		switch in.Probe.Upgrade {
		case RemoteStepOK:
			return remoteCheck(id, remoteOK, "websocket_ok")
		case RemoteStepBlocked:
			return remoteCheck(id, remoteWarn, "websocket_blocked")
		}
	}
	return remoteCheck(id, remoteSkip, "websocket_not_tested")
}

func checkRemoteRange(in RemoteAccessInput) RemoteAccessCheck {
	const id = "range"
	if in.Probe != nil {
		switch in.Probe.Range {
		case RemoteStepOK:
			return remoteCheck(id, remoteOK, "range_ok")
		case RemoteStepBlocked:
			return remoteCheck(id, remoteWarn, "range_blocked")
		case RemoteStepBuffered:
			return remoteCheck(id, remoteWarn, "range_buffered")
		}
	}
	return remoteCheck(id, remoteSkip, "range_not_tested")
}

func checkRemoteUploadLimit(in RemoteAccessInput) RemoteAccessCheck {
	const id = "upload_limit"
	if in.Tunnel || (in.seen() != nil && in.seen().Cloudflare) {
		return remoteCheck(id, remoteWarn, "upload_limit_cloudflare", "limit_mb", cloudflareUploadLimitMB)
	}
	if in.Probe != nil {
		switch in.Probe.Upload {
		case RemoteStepOK:
			return remoteCheck(id, remoteOK, "upload_limit_ok", "tested_mb", remoteUploadProbeMB)
		case RemoteStepBlocked:
			return remoteCheck(id, remoteWarn, "upload_limit_low", "tested_mb", remoteUploadProbeMB)
		}
	}
	return remoteCheck(id, remoteSkip, "upload_limit_not_tested")
}

// checkRemotePortMapping never asks the router: it says what to look at when a visit from
// outside has not been seen and the public address does not answer.
func checkRemotePortMapping(in RemoteAccessInput) RemoteAccessCheck {
	const id = "port_mapping"
	switch {
	case in.Tunnel:
		return remoteCheck(id, remoteOK, "port_mapping_not_needed")
	case in.seenWithin(remoteEvidenceMaxAge):
		return remoteCheck(id, remoteOK, "port_mapping_ok")
	}
	if in.Probe != nil {
		switch in.Probe.Self {
		case RemoteSelfRefused, RemoteSelfTimeout, RemoteSelfUnreachable:
			return remoteCheck(id, remoteWarn, "port_mapping_check_router", "port", in.publicPort(), "app_port", in.Port)
		}
	}
	return remoteCheck(id, remoteSkip, "port_mapping_unknown", "app_port", in.Port)
}

func checkRemoteCGNAT(in RemoteAccessInput) RemoteAccessCheck {
	const id = "cgnat"
	if in.Tunnel || in.seenWithin(remoteEvidenceMaxAge) {
		return remoteCheck(id, remoteOK, "cgnat_not_a_problem")
	}
	if in.Probe != nil && remoteAddressKind(in.host(), in.Probe.Addrs) == remoteAddrCarrierNAT {
		return remoteCheck(id, remoteFail, "cgnat_shared_address")
	}
	return remoteCheck(id, remoteSkip, "cgnat_unknown")
}

func checkRemoteOutsideEvidence(in RemoteAccessInput) RemoteAccessCheck {
	const id = "outside_evidence"
	if in.OutsideUnsure && !in.seenWithin(remoteEvidenceMaxAge) {
		return remoteCheck(id, remoteSkip, "outside_evidence_unsure")
	}
	if in.OutsideAt.IsZero() {
		return remoteCheck(id, remoteSkip, "outside_evidence_none")
	}
	at := in.OutsideAt.UTC().Format(time.RFC3339)
	if !in.seenWithin(remoteEvidenceMaxAge) {
		return remoteCheck(id, remoteWarn, "outside_evidence_old", "at", at, "kind", in.OutsideKind)
	}
	return remoteCheck(id, remoteOK, "outside_evidence_ok", "at", at, "kind", in.OutsideKind)
}
