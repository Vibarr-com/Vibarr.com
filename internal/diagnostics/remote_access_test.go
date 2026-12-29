package diagnostics

import (
	"net/netip"
	"testing"
	"time"
)

var remoteTestNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func remoteAddrs(raw ...string) []netip.Addr {
	out := make([]netip.Addr, 0, len(raw))
	for _, s := range raw {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func remoteInput(change func(*RemoteAccessInput)) RemoteAccessInput {
	in := RemoteAccessInput{
		Now: remoteTestNow, BindHost: "0.0.0.0", Port: 9705, PublicURL: "https://tv.example.com",
		Probe: &RemoteProbeResult{
			URL: "https://tv.example.com", At: remoteTestNow, DNS: RemoteDNSOK, Addrs: remoteAddrs("203.0.113.7"),
			Self: RemoteSelfOK, Status: 206, TLS: RemoteTLSOK, CertNotAfter: remoteTestNow.Add(60 * 24 * time.Hour),
			Seen:  &RemoteSeen{Forwarded: true, PeerTrusted: true, HasVisitor: true, HTTPS: true, HostKept: true, Range: true, Upgrade: true},
			Range: RemoteStepOK, Upgrade: RemoteStepOK, Upload: RemoteStepOK,
		},
	}
	if change != nil {
		change(&in)
	}
	return in
}

func remoteLine(t *testing.T, rep RemoteAccessReport, id string) RemoteAccessCheck {
	t.Helper()
	for _, c := range rep.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no %q check in the report", id)
	return RemoteAccessCheck{}
}

func TestRemoteAccessReportHasEveryCheckInOrder(t *testing.T) {
	want := []string{
		"listen", "container", "dns", "self_request", "tls", "trusted_proxy", "forwarded_headers",
		"websocket", "range", "upload_limit", "port_mapping", "cgnat", "outside_evidence",
	}
	for name, in := range map[string]RemoteAccessInput{
		"tested": remoteInput(nil), "nothing known": {Now: remoteTestNow},
	} {
		rep := EvaluateRemoteAccess(in)
		if len(rep.Checks) != len(want) {
			t.Fatalf("%s: %d checks, want %d", name, len(rep.Checks), len(want))
		}
		for i, c := range rep.Checks {
			if c.ID != want[i] || c.DetailKey == "" || c.Params == nil {
				t.Errorf("%s: check %d = %+v, want id %q with a key and params", name, i, c, want[i])
			}
			switch c.Status {
			case "ok", "warn", "fail", "skip":
			default:
				t.Errorf("%s: %s has status %q", name, c.ID, c.Status)
			}
		}
	}
}

func TestRemoteAccessChecks(t *testing.T) {
	self := func(answer string) func(*RemoteAccessInput) {
		return func(in *RemoteAccessInput) {
			in.Probe.Self, in.Probe.Seen, in.Probe.TLS = answer, nil, ""
			in.Probe.Range, in.Probe.Upgrade, in.Probe.Upload = "", "", ""
		}
	}
	seen := func(s RemoteSeen) func(*RemoteAccessInput) {
		return func(in *RemoteAccessInput) { in.Probe.Seen = &s }
	}
	outside := func(ago time.Duration) func(*RemoteAccessInput) {
		return func(in *RemoteAccessInput) { in.OutsideAt, in.OutsideKind = in.Now.Add(-ago), "page" }
	}
	both := func(fns ...func(*RemoteAccessInput)) func(*RemoteAccessInput) {
		return func(in *RemoteAccessInput) {
			for _, fn := range fns {
				fn(in)
			}
		}
	}
	cases := []struct {
		name, id, status, key string
		change                func(*RemoteAccessInput)
	}{
		{"every address", "listen", "ok", "listen_ok", nil},
		{"loopback without a way in", "listen", "fail", "listen_loopback_only", both(self(RemoteSelfRefused), func(in *RemoteAccessInput) { in.BindHost = "127.0.0.1" })},
		{"loopback behind a proxy", "listen", "ok", "listen_loopback_behind_proxy", func(in *RemoteAccessInput) { in.BindHost = "localhost" }},
		{"IPv6 loopback", "listen", "fail", "listen_loopback_only", both(self(RemoteSelfRefused), func(in *RemoteAccessInput) { in.BindHost = "::1" })},
		{"no container", "container", "ok", "container_no", nil},
		{"container that is reached", "container", "ok", "container_port_works", func(in *RemoteAccessInput) { in.InContainer = true }},
		{"container that is not reached", "container", "warn", "container_check_port", both(self(RemoteSelfRefused), func(in *RemoteAccessInput) { in.InContainer = true })},
		{"public name", "dns", "ok", "dns_ok", nil},
		{"no address entered", "dns", "skip", "dns_no_address", func(in *RemoteAccessInput) { in.PublicURL = "" }},
		{"address changed since the test", "dns", "skip", "dns_not_tested", func(in *RemoteAccessInput) { in.PublicURL = "https://other.example.com" }},
		{"unknown name", "dns", "fail", "dns_not_found", func(in *RemoteAccessInput) { in.Probe.DNS = RemoteDNSNotFound }},
		{"name server silent", "dns", "warn", "dns_lookup_failed", func(in *RemoteAccessInput) { in.Probe.DNS = RemoteDNSFailed }},
		{"home address", "dns", "warn", "dns_private_address", func(in *RemoteAccessInput) { in.Probe.Addrs = remoteAddrs("192.168.1.20") }},
		{"one home and one public address", "dns", "ok", "dns_ok", func(in *RemoteAccessInput) { in.Probe.Addrs = remoteAddrs("192.168.1.20", "203.0.113.7") }},
		{"private VPN name", "dns", "warn", "dns_private_network_vpn", func(in *RemoteAccessInput) {
			in.PublicURL, in.Probe.URL = "https://tv.tail1.ts.net", "https://tv.tail1.ts.net"
			in.Probe.Addrs = remoteAddrs("100.80.1.2")
		}},
		{"reaches itself", "self_request", "ok", "self_request_ok", nil},
		{"refused", "self_request", "fail", "self_request_refused", self(RemoteSelfRefused)},
		{"timeout", "self_request", "fail", "self_request_timeout", self(RemoteSelfTimeout)},
		{"timeout while visitors arrive", "self_request", "warn", "self_request_hairpin", both(self(RemoteSelfTimeout), outside(10*time.Minute))},
		{"timeout long after a visit", "self_request", "fail", "self_request_timeout", both(self(RemoteSelfTimeout), outside(5*time.Hour))},
		{"different site", "self_request", "fail", "self_request_other_site", self(RemoteSelfOtherSite)},
		{"proxy without backend", "self_request", "fail", "self_request_proxy_cannot_reach", self(RemoteSelfProxyDown)},
		{"sign-in in front", "self_request", "warn", "self_request_signin_first", self(RemoteSelfSignIn)},
		{"certificate fine", "tls", "ok", "tls_ok", nil},
		{"certificate runs out", "tls", "warn", "tls_expiring", func(in *RemoteAccessInput) { in.Probe.CertNotAfter = in.Now.Add(3 * 24 * time.Hour) }},
		{"certificate expired", "tls", "fail", "tls_expired", func(in *RemoteAccessInput) { in.Probe.TLS = RemoteTLSExpired }},
		{"certificate for another name", "tls", "fail", "tls_wrong_name", func(in *RemoteAccessInput) { in.Probe.TLS = RemoteTLSWrongName }},
		{"self-signed", "tls", "fail", "tls_self_signed", func(in *RemoteAccessInput) { in.Probe.TLS = RemoteTLSSelfSigned }},
		{"no encryption", "tls", "warn", "tls_plain_http", func(in *RemoteAccessInput) { in.Probe.TLS = RemoteTLSPlain }},
		{"trusted proxy", "trusted_proxy", "ok", "trusted_proxy_ok", nil},
		{"proxy not listed", "trusted_proxy", "fail", "trusted_proxy_missing", seen(RemoteSeen{Forwarded: true, PeerAddr: "172.18.0.5"})},
		{"public proxy not listed", "trusted_proxy", "warn", "trusted_proxy_missing_public", seen(RemoteSeen{Forwarded: true})},
		{"seen from real requests", "trusted_proxy", "warn", "trusted_proxy_seen", func(in *RemoteAccessInput) { in.UntrustedProxy = "172.18.0.5" }},
		{"no proxy", "trusted_proxy", "ok", "trusted_proxy_none", seen(RemoteSeen{HostKept: true})},
		{"all headers", "forwarded_headers", "ok", "forwarded_headers_ok", nil},
		{"host replaced", "forwarded_headers", "warn", "forwarded_headers_host_changed", seen(RemoteSeen{Forwarded: true, HasVisitor: true, HTTPS: true})},
		{"no scheme", "forwarded_headers", "warn", "forwarded_headers_no_scheme", seen(RemoteSeen{Forwarded: true, HasVisitor: true, HostKept: true})},
		{"no visitor", "forwarded_headers", "warn", "forwarded_headers_no_visitor", seen(RemoteSeen{Forwarded: true, HTTPS: true, HostKept: true})},
		{"nothing added", "forwarded_headers", "warn", "forwarded_headers_missing", seen(RemoteSeen{HostKept: true})},
		{"own certificate, no proxy", "forwarded_headers", "ok", "forwarded_headers_none_needed", seen(RemoteSeen{HostKept: true, DirectTLS: true})},
		{"upgrade passes", "websocket", "ok", "websocket_ok", nil},
		{"upgrade dropped", "websocket", "warn", "websocket_blocked", func(in *RemoteAccessInput) { in.Probe.Upgrade = RemoteStepBlocked }},
		{"range passes", "range", "ok", "range_ok", nil},
		{"range dropped", "range", "warn", "range_blocked", func(in *RemoteAccessInput) { in.Probe.Range = RemoteStepBlocked }},
		{"held back", "range", "warn", "range_buffered", func(in *RemoteAccessInput) { in.Probe.Range = RemoteStepBuffered }},
		{"large upload accepted", "upload_limit", "ok", "upload_limit_ok", nil},
		{"large upload refused", "upload_limit", "warn", "upload_limit_low", func(in *RemoteAccessInput) { in.Probe.Upload = RemoteStepBlocked }},
		{"behind Cloudflare", "upload_limit", "warn", "upload_limit_cloudflare", func(in *RemoteAccessInput) { in.Probe.Seen.Cloudflare = true }},
		{"port closed", "port_mapping", "warn", "port_mapping_check_router", self(RemoteSelfTimeout)},
		{"tunnel needs no port", "port_mapping", "ok", "port_mapping_not_needed", func(in *RemoteAccessInput) { in.Tunnel = true }},
		{"visitors arrive", "port_mapping", "ok", "port_mapping_ok", outside(time.Hour)},
		{"router not asked", "port_mapping", "skip", "port_mapping_unknown", nil},
		{"shared address", "cgnat", "fail", "cgnat_shared_address", func(in *RemoteAccessInput) { in.Probe.Addrs = remoteAddrs("100.72.3.4") }},
		{"shared address does not matter to a tunnel", "cgnat", "ok", "cgnat_not_a_problem", func(in *RemoteAccessInput) { in.Tunnel = true }},
		{"router address not known", "cgnat", "skip", "cgnat_unknown", nil},
		{"no visit yet", "outside_evidence", "skip", "outside_evidence_none", nil},
		{"recent visit", "outside_evidence", "ok", "outside_evidence_ok", outside(time.Hour)},
		{"old visit", "outside_evidence", "warn", "outside_evidence_old", outside(8 * 24 * time.Hour)},
	}
	for _, tc := range cases {
		t.Run(tc.id+"/"+tc.name, func(t *testing.T) {
			got := remoteLine(t, EvaluateRemoteAccess(remoteInput(tc.change)), tc.id)
			if got.Status != tc.status || got.DetailKey != tc.key {
				t.Errorf("got %s %s, want %s %s", got.Status, got.DetailKey, tc.status, tc.key)
			}
		})
	}
}

func TestRemoteAccessState(t *testing.T) {
	visit := func(in *RemoteAccessInput, ago time.Duration) { in.OutsideAt = in.Now.Add(-ago) }
	cases := []struct {
		name, want string
		change     func(*RemoteAccessInput)
	}{
		{"self-test alone is no proof", RemoteUnknown, nil},
		{"recent visit from outside", RemoteReachable, func(in *RemoteAccessInput) { visit(in, 24*time.Hour) }},
		{"old visit is no proof", RemoteUnknown, func(in *RemoteAccessInput) { visit(in, 30*24*time.Hour) }},
		{"no address and no visit", RemoteHomeOnly, func(in *RemoteAccessInput) { in.PublicURL = "" }},
		{"no address but visitors arrive", RemoteReachable, func(in *RemoteAccessInput) { in.PublicURL = ""; visit(in, time.Hour) }},
		{"home address", RemoteHomeOnly, func(in *RemoteAccessInput) { in.Probe.Addrs = remoteAddrs("192.168.1.20") }},
		{"shared provider address", RemoteUnreachable, func(in *RemoteAccessInput) {
			in.Probe.Addrs, in.Probe.Self = remoteAddrs("100.72.3.4"), RemoteSelfTimeout
		}},
		{"name does not exist", RemoteUnreachable, func(in *RemoteAccessInput) { in.Probe.DNS = RemoteDNSNotFound }},
		{"port closed", RemoteUnreachable, func(in *RemoteAccessInput) { in.Probe.Self = RemoteSelfRefused }},
		{"router cannot loop back", RemoteReachable, func(in *RemoteAccessInput) { in.Probe.Self = RemoteSelfTimeout; visit(in, time.Minute) }},
		{"no answer, visit yesterday", RemoteUnknown, func(in *RemoteAccessInput) { in.Probe.Self = RemoteSelfTimeout; visit(in, 24*time.Hour) }},
		{"proxy lost Vibarr after a visit", RemoteUnreachable, func(in *RemoteAccessInput) { in.Probe.Self = RemoteSelfProxyDown; visit(in, time.Minute) }},
		{"certificate problem after a visit", RemoteUnreachable, func(in *RemoteAccessInput) { in.Probe.Self = RemoteSelfTLS; visit(in, time.Minute) }},
		{"not tested yet", RemoteUnknown, func(in *RemoteAccessInput) { in.Probe = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateRemoteAccess(remoteInput(tc.change)).State; got != tc.want {
				t.Errorf("state = %s, want %s", got, tc.want)
			}
		})
	}
}
