package diagnostics

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/netguard"
)

const (
	RemoteDNSOK       = "ok"
	RemoteDNSNotFound = "not_found"
	RemoteDNSFailed   = "failed"

	RemoteSelfOK           = "ok"
	RemoteSelfReplyLost    = "reply_lost"
	RemoteSelfRefused      = "refused"
	RemoteSelfTimeout      = "timeout"
	RemoteSelfUnreachable  = "unreachable"
	RemoteSelfNotAllowed   = "not_allowed"
	RemoteSelfTLS          = "tls"
	RemoteSelfOtherSite    = "other_site"
	RemoteSelfProxyDown    = "proxy_down"
	RemoteSelfBlocked      = "blocked"
	RemoteSelfGate         = "gate"
	RemoteSelfSignIn       = "signin"
	RemoteSelfRedirected   = "redirected"
	RemoteSelfRedirectLoop = "redirect_loop"

	RemoteTLSOK          = "ok"
	RemoteTLSPlain       = "plain"
	RemoteTLSExpired     = "expired"
	RemoteTLSNotYetValid = "not_yet_valid"
	RemoteTLSWrongName   = "wrong_name"
	RemoteTLSSelfSigned  = "self_signed"
	RemoteTLSHandshake   = "handshake_failed"

	RemoteStepOK       = "ok"
	RemoteStepBlocked  = "blocked"
	RemoteStepBuffered = "buffered"
)

// RemoteSelfTestPath is where this server recognises its own marker.
const RemoteSelfTestPath = "/api/v1/remote-check/"

const (
	remoteMarkerTTL    = time.Minute
	remoteMarkerMax    = 16
	remoteMaxRedirects = 3
	remoteReplyLimit   = 4 << 10

	// RemoteReplyPause sits between the two halves of the self-test reply; a proxy that passes
	// data on as it arrives keeps most of it.
	RemoteReplyPause = 600 * time.Millisecond
)

// RemoteSeen is what the self-test request looked like when it reached this server.
type RemoteSeen struct {
	Forwarded   bool
	PeerTrusted bool
	PeerAddr    string // only a loopback or private address
	HasVisitor  bool
	HTTPS       bool
	DirectTLS   bool
	HostKept    bool
	Cloudflare  bool
	Range       bool
	Upgrade     bool
}

// RemoteProbeResult is what one self-test through the public address found.
type RemoteProbeResult struct {
	URL          string
	At           time.Time
	DNS          string
	Addrs        []netip.Addr
	Self         string
	Status       int
	TLS          string
	CertNotAfter time.Time
	Seen         *RemoteSeen
	Range        string
	Upgrade      string
	Upload       string
}

// RemoteMarkers holds the one-time markers of a running self-test. Only their hashes are kept.
type RemoteMarkers struct {
	mu      sync.Mutex
	pending []*remoteMarker
}

type remoteMarker struct {
	sum     [sha256.Size]byte
	expires time.Time
	used    bool
	seen    RemoteSeen
}

func (m *RemoteMarkers) issue(now time.Time) (string, *remoteMarker, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	text := hex.EncodeToString(raw)
	mk := &remoteMarker{sum: sha256.Sum256([]byte(text)), expires: now.Add(remoteMarkerTTL)}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.pending) >= remoteMarkerMax {
		m.pending = m.pending[1:]
	}
	m.pending = append(m.pending, mk)
	return text, mk, nil
}

// Consume reports whether text is a marker this server is waiting for and, if so, notes what the
// request looked like. A marker works once.
func (m *RemoteMarkers) Consume(text string, now time.Time, seen RemoteSeen) bool {
	sum := sha256.Sum256([]byte(text))
	m.mu.Lock()
	defer m.mu.Unlock()
	match := -1
	for i, mk := range m.pending {
		if subtle.ConstantTimeCompare(mk.sum[:], sum[:]) == 1 {
			match = i
		}
	}
	if match < 0 {
		return false
	}
	mk := m.pending[match]
	m.pending = append(m.pending[:match], m.pending[match+1:]...)
	if now.After(mk.expires) {
		return false
	}
	mk.used, mk.seen = true, seen
	return true
}

func (m *RemoteMarkers) result(mk *remoteMarker) (RemoteSeen, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, p := range m.pending {
		if p == mk {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			break
		}
	}
	return mk.seen, mk.used
}

// RemoteProber asks for this server through its own public address. It contacts nothing else.
type RemoteProber struct {
	Markers *RemoteMarkers
	Now     func() time.Time
	Lookup  func(ctx context.Context, host string) ([]net.IPAddr, error)
	Client  *http.Client
}

var (
	errRemoteRedirectLoop = errors.New("too many redirects")
	errRemoteBodyWanted   = errors.New("upload accepted")
)

// remoteRedirectAway stops a redirect that leaves the configured host or drops encryption.
type remoteRedirectAway struct{ host string }

func (remoteRedirectAway) Error() string { return "redirected to a different site" }

// NewRemoteProber builds a prober on the shared outbound guard: cloud metadata and other special
// addresses are never dialled. Private addresses are, so a home-only address can be named as such.
func NewRemoteProber(markers *RemoteMarkers) *RemoteProber {
	return newRemoteProber(markers, false)
}

func newRemoteProber(markers *RemoteMarkers, allowLoopback bool) *RemoteProber {
	guarded := netguard.NewHTTPClient(netguard.ClientConfig{
		ResponseHeaderTimeout:  6 * time.Second,
		MaxResponseHeaderBytes: 16 << 10,
		AllowPrivate:           true,
		AllowLoopback:          allowLoopback,
		PoolTag:                "remote-access",
	})
	tr := guarded.Transport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	dial := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if family, ok := ctx.Value(remoteFamilyKey{}).(string); ok {
			network = family
		}
		return dial(ctx, network, addr)
	}
	tr.TLSHandshakeTimeout = 5 * time.Second
	tr.ExpectContinueTimeout = 5 * time.Second
	return &RemoteProber{
		Markers: markers,
		Now:     time.Now,
		Lookup:  net.DefaultResolver.LookupIPAddr,
		Client: &http.Client{
			Transport: tr,
			Timeout:   9 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				first := via[0].URL
				last := via[len(via)-1].URL
				if !strings.EqualFold(req.URL.Hostname(), first.Hostname()) || req.URL.User != nil ||
					(last.Scheme == "https" && req.URL.Scheme != "https") {
					return remoteRedirectAway{host: strings.ToLower(req.URL.Hostname())}
				}
				if len(via) > remoteMaxRedirects {
					return errRemoteRedirectLoop
				}
				return nil
			},
		},
	}
}

// Run tests publicURL, which has no trailing slash. It takes at most about 25 seconds.
func (p *RemoteProber) Run(ctx context.Context, publicURL string) RemoteProbeResult {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	res := RemoteProbeResult{URL: publicURL, At: p.Now()}
	u, err := url.Parse(publicURL)
	if err != nil || u.Hostname() == "" {
		res.DNS, res.Self = RemoteDNSNotFound, RemoteSelfUnreachable
		return res
	}
	res.DNS, res.Addrs = p.resolve(ctx, u.Hostname())
	if res.DNS != RemoteDNSOK {
		return res
	}

	base := p.visit(ctx, publicURL, &res)
	if res.Self != RemoteSelfOK {
		return res
	}
	res.Upgrade = p.upgrade(ctx, base)
	res.Upload = p.upload(ctx, base)
	if res.Seen.Cloudflare {
		p.showHome(ctx, base)
	}
	return res
}

func (p *RemoteProber) resolve(ctx context.Context, host string) (string, []netip.Addr) {
	if a, err := netip.ParseAddr(host); err == nil {
		return RemoteDNSOK, []netip.Addr{a.Unmap()}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := p.Lookup(ctx, host)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return RemoteDNSNotFound, nil
		}
		return RemoteDNSFailed, nil
	}
	addrs := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		if a, ok := netip.AddrFromSlice(ip.IP); ok {
			addrs = append(addrs, a.Unmap())
		}
	}
	if len(addrs) == 0 {
		return RemoteDNSNotFound, nil
	}
	return RemoteDNSOK, addrs
}

// visit makes the first request and returns the address it ended up at after redirects.
func (p *RemoteProber) visit(ctx context.Context, publicURL string, res *RemoteProbeResult) string {
	text, mk, err := p.Markers.issue(p.Now())
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, publicURL+RemoteSelfTestPath+text, nil)
	if err != nil {
		res.Self = RemoteSelfUnreachable
		return ""
	}
	req.Header.Set("Range", "bytes=0-"+fmt.Sprint(remoteSelfTestReplyBytes-1))
	resp, err := p.Client.Do(req)
	if err != nil {
		seen, arrived := p.Markers.result(mk)
		if arrived {
			res.Self, res.Seen = RemoteSelfReplyLost, &seen
			return ""
		}
		res.Self, res.TLS = classifyRemoteError(err, p.Now())
		return ""
	}
	defer resp.Body.Close()

	res.Status = resp.StatusCode
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		res.TLS, res.CertNotAfter = RemoteTLSOK, resp.TLS.PeerCertificates[0].NotAfter
	} else {
		res.TLS = RemoteTLSPlain
	}
	first := make([]byte, 1)
	_, _ = io.ReadFull(resp.Body, first)
	started := time.Now()
	rest, _ := io.ReadAll(io.LimitReader(resp.Body, remoteReplyLimit))
	spread := time.Since(started)

	seen, arrived := p.Markers.result(mk)
	if !arrived {
		res.Self = classifyRemoteReply(resp.StatusCode, append(first, rest...))
		return ""
	}
	res.Seen = &seen
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		res.Self = RemoteSelfReplyLost
		return ""
	}
	res.Self = RemoteSelfOK
	switch {
	case !seen.Range || resp.StatusCode != http.StatusPartialContent:
		res.Range = RemoteStepBlocked
	case spread < RemoteReplyPause/3:
		res.Range = RemoteStepBuffered
	default:
		res.Range = RemoteStepOK
	}
	return strings.TrimSuffix(resp.Request.URL.String(), RemoteSelfTestPath+text)
}

// upgrade checks that the headers a WebSocket needs survive the way in. The connection itself is
// never switched over.
func (p *RemoteProber) upgrade(ctx context.Context, base string) string {
	text, mk, err := p.Markers.issue(p.Now())
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+RemoteSelfTestPath+text, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(make([]byte, 16)))
	resp, err := p.Client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	seen, arrived := p.Markers.result(mk)
	switch {
	case arrived && seen.Upgrade:
		return RemoteStepOK
	case arrived:
		return RemoteStepBlocked
	case err == nil:
		return RemoteStepBlocked
	}
	return ""
}

type remoteFamilyKey struct{}

// showHome asks once over IPv4 and once over IPv6, so the server learns both addresses its home
// uses towards Cloudflare. A family that is not available is passed over.
func (p *RemoteProber) showHome(ctx context.Context, base string) {
	for _, family := range []string{"tcp4", "tcp6"} {
		text, mk, err := p.Markers.issue(p.Now())
		if err != nil {
			return
		}
		reqCtx, cancel := context.WithTimeout(context.WithValue(ctx, remoteFamilyKey{}, family), 4*time.Second)
		if req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+RemoteSelfTestPath+text, nil); err == nil {
			if resp, err := p.Client.Do(req); err == nil {
				resp.Body.Close()
			}
		}
		cancel()
		p.Markers.result(mk)
	}
}

// upload announces a large body and waits for the go-ahead. The body is never sent, so a proxy
// that refuses the size answers 413 and everything else shows that it would have been accepted.
func (p *RemoteProber) upload(ctx context.Context, base string) string {
	text, mk, err := p.Markers.issue(p.Now())
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+RemoteSelfTestPath+text, unsentBody{})
	if err != nil {
		return ""
	}
	req.ContentLength = remoteUploadProbeBytes
	req.Header.Set("Expect", "100-continue")
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := p.Client.Do(req)
	status := 0
	if err == nil {
		status = resp.StatusCode
		resp.Body.Close()
	}
	_, arrived := p.Markers.result(mk)
	switch {
	case status == http.StatusRequestEntityTooLarge:
		return RemoteStepBlocked
	case arrived, errors.Is(err, errRemoteBodyWanted):
		return RemoteStepOK
	}
	return ""
}

type unsentBody struct{}

func (unsentBody) Read([]byte) (int, error) { return 0, errRemoteBodyWanted }
func (unsentBody) Close() error             { return nil }

func classifyRemoteReply(status int, body []byte) string {
	switch status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 521, 522, 523, 524, 530:
		return RemoteSelfProxyDown
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		var reply struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body, &reply) == nil && reply.Code == "cloudflare_required" {
			return RemoteSelfGate
		}
		return RemoteSelfBlocked
	}
	return RemoteSelfOtherSite
}

// classifyRemoteError names why no answer came back, and the certificate problem if it was one.
func classifyRemoteError(err error, now time.Time) (self, tlsProblem string) {
	var away remoteRedirectAway
	if errors.As(err, &away) {
		if strings.HasSuffix(away.host, ".cloudflareaccess.com") {
			return RemoteSelfSignIn, ""
		}
		return RemoteSelfRedirected, ""
	}
	if errors.Is(err, errRemoteRedirectLoop) {
		return RemoteSelfRedirectLoop, ""
	}
	if errors.Is(err, netguard.ErrUnsafeURL) {
		return RemoteSelfNotAllowed, ""
	}
	if problem := classifyRemoteTLS(err, now); problem != "" {
		return RemoteSelfTLS, problem
	}
	var netErr net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return RemoteSelfRefused, ""
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return RemoteSelfTimeout, ""
	}
	return RemoteSelfUnreachable, ""
}

func classifyRemoteTLS(err error, now time.Time) string {
	var (
		nameErr      x509.HostnameError
		authorityErr x509.UnknownAuthorityError
		invalidErr   x509.CertificateInvalidError
		verifyErr    *tls.CertificateVerificationError
		recordErr    tls.RecordHeaderError
		alertErr     tls.AlertError
	)
	switch {
	case errors.As(err, &invalidErr) && invalidErr.Reason == x509.Expired:
		if invalidErr.Cert != nil && now.Before(invalidErr.Cert.NotBefore) {
			return RemoteTLSNotYetValid
		}
		return RemoteTLSExpired
	case errors.As(err, &nameErr):
		return RemoteTLSWrongName
	case errors.As(err, &verifyErr) && len(verifyErr.UnverifiedCertificates) > 0 && now.After(verifyErr.UnverifiedCertificates[0].NotAfter):
		return RemoteTLSExpired
	case errors.As(err, &authorityErr), errors.As(err, &invalidErr), errors.As(err, &verifyErr):
		return RemoteTLSSelfSigned
	case errors.As(err, &recordErr), errors.As(err, &alertErr), strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"),
		strings.Contains(err.Error(), "remote error: tls:"):
		return RemoteTLSHandshake
	}
	return ""
}
