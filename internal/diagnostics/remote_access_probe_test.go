package diagnostics

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/netguard"
)

// remoteFakeApp stands in for this server behind a proxy that behaves as told.
type remoteFakeApp struct {
	markers      *RemoteMarkers
	stripRange   bool
	stripUpgrade bool
	buffer       bool
	refuseUpload bool
	cloudflare   bool
}

func (a *remoteFakeApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a.refuseUpload && r.ContentLength > 1<<20 {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	if a.stripRange {
		r.Header.Del("Range")
	}
	if a.stripUpgrade {
		r.Header.Del("Upgrade")
	}
	text := strings.TrimPrefix(r.URL.Path, RemoteSelfTestPath)
	if !a.markers.Consume(text, time.Now(), RemoteSeen{Range: r.Header.Get("Range") != "", Upgrade: r.Header.Get("Upgrade") != "", HostKept: true, Cloudflare: a.cloudflare}) {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Range") != "" {
		w.WriteHeader(http.StatusPartialContent)
	}
	_, _ = w.Write(make([]byte, 8))
	if !a.buffer {
		_ = http.NewResponseController(w).Flush()
		if r.Header.Get("Range") != "" {
			time.Sleep(RemoteReplyPause)
		}
	}
	_, _ = w.Write(make([]byte, 8))
}

func runRemoteProbe(t *testing.T, h func(*RemoteMarkers) http.Handler) RemoteProbeResult {
	t.Helper()
	markers := &RemoteMarkers{}
	srv := httptest.NewServer(h(markers))
	t.Cleanup(srv.Close)
	res := newRemoteProber(markers, true).Run(context.Background(), srv.URL)
	if len(markers.pending) != 0 {
		t.Errorf("%d markers left behind", len(markers.pending))
	}
	return res
}

func TestRemoteProbeThroughAHealthyProxy(t *testing.T) {
	res := runRemoteProbe(t, func(m *RemoteMarkers) http.Handler { return &remoteFakeApp{markers: m} })
	if res.Self != RemoteSelfOK || res.Range != RemoteStepOK || res.Upgrade != RemoteStepOK || res.Upload != RemoteStepOK || res.TLS != RemoteTLSPlain {
		t.Errorf("healthy proxy: %+v", res)
	}
}

func TestRemoteProbeNamesWhatTheProxyBreaks(t *testing.T) {
	res := runRemoteProbe(t, func(m *RemoteMarkers) http.Handler {
		return &remoteFakeApp{markers: m, stripRange: true, stripUpgrade: true, refuseUpload: true}
	})
	if res.Self != RemoteSelfOK || res.Range != RemoteStepBlocked || res.Upgrade != RemoteStepBlocked || res.Upload != RemoteStepBlocked {
		t.Errorf("strict proxy: %+v", res)
	}
	res = runRemoteProbe(t, func(m *RemoteMarkers) http.Handler { return &remoteFakeApp{markers: m, buffer: true} })
	if res.Range != RemoteStepBuffered {
		t.Errorf("holding proxy: range = %q", res.Range)
	}
}

func TestRemoteProbeTellsOtherAnswersApart(t *testing.T) {
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	redirect := func(to string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusFound) }
	}
	cases := []struct {
		name string
		h    http.HandlerFunc
		want string
	}{
		{"router page", reply(200, "<html>router</html>"), RemoteSelfOtherSite},
		{"not found page", reply(404, ""), RemoteSelfOtherSite},
		{"proxy without backend", reply(502, ""), RemoteSelfProxyDown},
		{"password in front", reply(401, ""), RemoteSelfBlocked},
		{"only through the tunnel", reply(403, `{"code":"cloudflare_required"}`), RemoteSelfGate},
		{"another host", redirect("https://elsewhere.example.com/"), RemoteSelfRedirected},
		{"sign-in page", redirect("https://home.cloudflareaccess.com/login"), RemoteSelfSignIn},
		{"back to itself", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, r.URL.Path, http.StatusFound) }, RemoteSelfRedirectLoop},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if res := runRemoteProbe(t, func(*RemoteMarkers) http.Handler { return tc.h }); res.Self != tc.want {
				t.Errorf("self = %q, want %q", res.Self, tc.want)
			}
		})
	}
}

func TestRemoteProbeNamesASelfSignedCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	srv.Config.ErrorLog = nil
	res := newRemoteProber(&RemoteMarkers{}, true).Run(context.Background(), srv.URL)
	if res.Self != RemoteSelfTLS || res.TLS != RemoteTLSSelfSigned {
		t.Errorf("self=%q tls=%q", res.Self, res.TLS)
	}
}

func TestRemoteProbeNamesAClosedPortAndAMissingName(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	p := newRemoteProber(&RemoteMarkers{}, true)
	if res := p.Run(context.Background(), "http://"+addr); res.Self != RemoteSelfRefused {
		t.Errorf("closed port: self = %q", res.Self)
	}
	p.Lookup = func(_ context.Context, host string) ([]net.IPAddr, error) {
		return nil, &net.DNSError{Name: host, IsNotFound: true}
	}
	if res := p.Run(context.Background(), "https://missing.example.com"); res.DNS != RemoteDNSNotFound || res.Self != "" {
		t.Errorf("missing name: %+v", res)
	}
}

func TestRemoteProbeNeverContactsMetadataAddresses(t *testing.T) {
	res := NewRemoteProber(&RemoteMarkers{}).Run(context.Background(), "http://169.254.169.254")
	if res.Self != RemoteSelfNotAllowed {
		t.Errorf("self = %q, want it refused before any connection", res.Self)
	}
}

func TestRemoteErrorCauses(t *testing.T) {
	now := remoteTestNow
	expired := &x509.Certificate{NotBefore: now.Add(-48 * time.Hour), NotAfter: now.Add(-24 * time.Hour)}
	early := &x509.Certificate{NotBefore: now.Add(24 * time.Hour), NotAfter: now.Add(48 * time.Hour)}
	valid := &x509.Certificate{NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	wrap := func(cert *x509.Certificate, err error) error {
		return &url.Error{Op: "Get", Err: &tls.CertificateVerificationError{UnverifiedCertificates: []*x509.Certificate{cert}, Err: err}}
	}
	cases := []struct {
		name      string
		err       error
		self, tls string
	}{
		{"expired", wrap(expired, x509.CertificateInvalidError{Cert: expired, Reason: x509.Expired}), RemoteSelfTLS, RemoteTLSExpired},
		{"expired and self-signed", wrap(expired, x509.UnknownAuthorityError{Cert: expired}), RemoteSelfTLS, RemoteTLSExpired},
		{"not valid yet", wrap(early, x509.CertificateInvalidError{Cert: early, Reason: x509.Expired}), RemoteSelfTLS, RemoteTLSNotYetValid},
		{"wrong name", wrap(valid, x509.HostnameError{Certificate: valid, Host: "tv.example.com"}), RemoteSelfTLS, RemoteTLSWrongName},
		{"self-signed", wrap(valid, x509.UnknownAuthorityError{Cert: valid}), RemoteSelfTLS, RemoteTLSSelfSigned},
		{"plain answer on the https port", errors.New("http: server gave HTTP response to HTTPS client"), RemoteSelfTLS, RemoteTLSHandshake},
		{"refused", fmt.Errorf("dial: %w", syscall.ECONNREFUSED), RemoteSelfRefused, ""},
		{"timeout", fmt.Errorf("dial: %w", context.DeadlineExceeded), RemoteSelfTimeout, ""},
		{"special address", fmt.Errorf("dial: %w", netguard.ErrUnsafeURL), RemoteSelfNotAllowed, ""},
		{"anything else", errors.New("network is unreachable"), RemoteSelfUnreachable, ""},
	}
	for _, tc := range cases {
		if self, problem := classifyRemoteError(tc.err, now); self != tc.self || problem != tc.tls {
			t.Errorf("%s: got %q %q, want %q %q", tc.name, self, problem, tc.self, tc.tls)
		}
	}
}

func TestRemoteMarkerWorksOnceAndExpires(t *testing.T) {
	m := &RemoteMarkers{}
	text, mk, err := m.issue(remoteTestNow)
	if err != nil {
		t.Fatal(err)
	}
	if m.Consume("something else", remoteTestNow, RemoteSeen{}) || m.Consume("", remoteTestNow, RemoteSeen{}) {
		t.Error("a marker that was never issued was accepted")
	}
	if !m.Consume(text, remoteTestNow, RemoteSeen{Range: true}) {
		t.Fatal("the issued marker was refused")
	}
	if m.Consume(text, remoteTestNow, RemoteSeen{}) {
		t.Error("a marker worked twice")
	}
	if seen, used := m.result(mk); !used || !seen.Range {
		t.Errorf("result = %+v %v", seen, used)
	}
	late, _, _ := m.issue(remoteTestNow)
	if m.Consume(late, remoteTestNow.Add(2*time.Minute), RemoteSeen{}) {
		t.Error("an expired marker was accepted")
	}
	for range 40 {
		_, _, _ = m.issue(remoteTestNow)
	}
	if len(m.pending) > remoteMarkerMax {
		t.Errorf("%d markers kept", len(m.pending))
	}
}

// A home has one address per family, and Cloudflare may see either of them.
func TestRemoteProbeShowsBothHomeAddressesToCloudflare(t *testing.T) {
	for _, cloudflare := range []bool{false, true} {
		markers := &RemoteMarkers{}
		srv := httptest.NewServer(&remoteFakeApp{markers: markers, cloudflare: cloudflare})
		defer srv.Close()
		p := newRemoteProber(markers, true)
		var families []string
		next := p.Client.Transport
		p.Client.Transport = remoteRoundTrip(func(r *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(r)
			if family, ok := r.Context().Value(remoteFamilyKey{}).(string); ok {
				families = append(families, fmt.Sprintf("%s=%v", family, err == nil))
			}
			return resp, err
		})
		res := p.Run(context.Background(), srv.URL)
		want := ""
		if cloudflare {
			want = "tcp4=true tcp6=false" // the test server only has an IPv4 address
		}
		if got := strings.Join(families, " "); res.Self != RemoteSelfOK || got != want {
			t.Errorf("cloudflare=%v: self=%s, families %q, want %q", cloudflare, res.Self, got, want)
		}
		if len(markers.pending) != 0 {
			t.Errorf("%d markers left behind", len(markers.pending))
		}
	}
}

type remoteRoundTrip func(*http.Request) (*http.Response, error)

func (f remoteRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
