package api

import (
	"context"
	"encoding/json"
	"hash/maphash"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/netguard"
)

const (
	remoteVisitSettingsKey = "remote_access_last_visit"

	remoteVisitEvery      = time.Minute
	remoteResultReuse     = 10 * time.Second
	remoteProxySeenMaxAge = 24 * time.Hour
	remoteHomeKnownFor    = 24 * time.Hour // an internet provider may give the home a new address
)

// remoteVisit is the last request that came from outside the home network. It never holds or
// saves the visitor's address.
type remoteVisit struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`

	from uint64
	v6   bool
}

type remoteAccessState struct {
	markers *diagnostics.RemoteMarkers
	prober  *diagnostics.RemoteProber
	now     func() time.Time
	seed    maphash.Seed

	running sync.Mutex

	mu        sync.Mutex
	testing   string // host name of the address under test
	last      *diagnostics.RemoteProbeResult
	lastDone  time.Time
	visit     remoteVisit
	saved     remoteVisit
	unsure    remoteVisit                // came through Cloudflare, perhaps from this home
	home      map[netip.Prefix]time.Time // this home's networks, as the self-test showed them
	proxyAddr netip.Addr
	proxyAt   time.Time
}

func newRemoteAccessState() *remoteAccessState {
	markers := &diagnostics.RemoteMarkers{}
	return &remoteAccessState{
		markers: markers,
		prober:  diagnostics.NewRemoteProber(markers),
		now:     time.Now,
		seed:    maphash.MakeSeed(),
		home:    map[netip.Prefix]time.Time{},
	}
}

func (s *Server) registerRemoteAccessRoutes() {
	st := newRemoteAccessState()
	// "test" was saved by versions that took their own connection test for a visitor.
	if saved := (remoteVisit{}); readSetting(context.Background(), s.db.Main, remoteVisitSettingsKey, &saved) && saved.Kind != "test" {
		st.visit, st.saved = saved, saved
	}
	s.remoteAccess = st
	s.handleOwner("GET /api/v1/system/remote-access", s.handleGetRemoteAccess)
	s.handleOwner("POST /api/v1/system/remote-access", s.handleRunRemoteAccess)
	s.handlePublic("GET "+diagnostics.RemoteSelfTestPath+"{marker}", s.handleRemoteSelfTest)
	s.handlePublic("POST "+diagnostics.RemoteSelfTestPath+"{marker}", s.handleRemoteSelfTest)
}

func (s *Server) handleGetRemoteAccess(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.remoteAccessReport(r.Context()))
}

func (s *Server) handleRunRemoteAccess(w http.ResponseWriter, r *http.Request) {
	st := s.remoteAccess
	st.running.Lock()
	defer st.running.Unlock()

	// A test that has started is finished and kept even when the page is closed, so asking over
	// and over cannot start one test after another.
	ctx := context.WithoutCancel(r.Context())
	target := s.remotePublicURL(ctx)
	st.mu.Lock()
	reuse := st.last != nil && st.last.URL == target && st.now().Sub(st.lastDone) < remoteResultReuse
	st.mu.Unlock()
	if target != "" && !reuse {
		if u, err := url.Parse(target); err == nil {
			st.mu.Lock()
			st.testing = u.Hostname()
			st.mu.Unlock()
			_ = s.movies.RecordOutboundHost(ctx, u.Hostname(), "Remote access test")
		}
		st.finish(st.prober.Run(ctx, target))
	}
	s.saveRemoteVisit(ctx)
	writeJSON(w, http.StatusOK, s.remoteAccessReport(ctx))
}

// finish keeps the result and drops a visit that came from the server's own public address: a
// device at home whose router or Cloudflare sent the request back in. A visit nobody could place
// until now counts once the test has shown that this home has another address.
func (st *remoteAccessState) finish(res diagnostics.RemoteProbeResult) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.last, st.lastDone = &res, st.now()
	own := make([]netip.Prefix, 0, len(res.Addrs)+len(st.home))
	for _, a := range res.Addrs {
		own = append(own, homeNetworkOf(a))
	}
	for p := range st.home {
		own = append(own, p)
	}
	for _, p := range own {
		hash := maphash.Comparable(st.seed, p)
		if st.visit.from != 0 && st.visit.from == hash {
			st.visit = st.saved
		}
		if st.unsure.from != 0 && st.unsure.from == hash {
			st.unsure = remoteVisit{}
		}
	}
	if st.unsure.from != 0 && st.homeKnownLocked(st.unsure.v6) {
		if st.unsure.At.After(st.visit.At) {
			st.visit = st.unsure
		}
		st.unsure = remoteVisit{}
	}
}

func (st *remoteAccessState) homeKnownLocked(v6 bool) bool {
	now := st.now()
	for p, at := range st.home {
		if p.Addr().Is6() == v6 && now.Sub(at) < remoteHomeKnownFor {
			return true
		}
	}
	return false
}

// learnHome notes the address the self-test came from: this home's own, seen from outside.
func (s *Server) learnHome(r *http.Request) {
	from := s.hosting.clientIP(r)
	if !from.IsValid() || netguard.CheckPublicIP(from) != nil {
		return
	}
	if visitor, viaCloudflare := cloudflareVisitor(r); viaCloudflare {
		if visitor != from {
			return
		}
	} else if hasForwardingHeaders(r) && !s.hosting.isTrustedPeer(r) {
		return
	}
	st := s.remoteAccess
	st.mu.Lock()
	st.home[homeNetworkOf(from)] = st.now()
	st.mu.Unlock()
}

// cloudflareVisitor reports whether r says it came through Cloudflare, and for whom. Any sender
// can claim that, so it is only ever a reason not to count a visit.
func cloudflareVisitor(r *http.Request) (netip.Addr, bool) {
	visitor := strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))
	addr, _ := parseRemoteAddr(visitor)
	return addr, visitor != "" || r.Header.Get("CF-Ray") != ""
}

func (s *Server) saveRemoteVisit(ctx context.Context) {
	st := s.remoteAccess
	st.mu.Lock()
	visit, changed := st.visit, !st.visit.At.Equal(st.saved.At)
	st.mu.Unlock()
	if !changed || s.saveHostingSetting(ctx, remoteVisitSettingsKey, visit) != nil {
		return
	}
	st.mu.Lock()
	st.saved = visit
	st.mu.Unlock()
}

func (s *Server) remoteAccessReport(ctx context.Context) diagnostics.RemoteAccessReport {
	st := s.remoteAccess
	in := diagnostics.RemoteAccessInput{
		Now:         st.now(),
		BindHost:    s.cfg.Host,
		Port:        s.cfg.Port,
		InContainer: runningInContainer(),
		PublicURL:   s.remotePublicURL(ctx),
		Tunnel:      s.usesSecureTunnel(),
	}
	st.mu.Lock()
	in.OutsideAt, in.OutsideKind = st.visit.At, st.visit.Kind
	in.OutsideUnsure = st.unsure.At.After(st.visit.At)
	proxy, proxyAt := st.proxyAddr, st.proxyAt
	if st.last != nil {
		last := *st.last
		in.Probe = &last
	}
	st.mu.Unlock()

	if proxy.IsValid() && in.Now.Sub(proxyAt) < remoteProxySeenMaxAge && !s.hosting.isTrustedAddr(proxy) {
		in.UntrustedProxy = proxy.String()
	}
	// The owner may have trusted the proxy since the test ran.
	if in.Probe != nil && in.Probe.Seen != nil && in.Probe.Seen.PeerAddr != "" {
		if a, err := netip.ParseAddr(in.Probe.Seen.PeerAddr); err == nil && s.hosting.isTrustedAddr(a) {
			seen := *in.Probe.Seen
			seen.PeerTrusted = true
			in.Probe.Seen = &seen
		}
	}
	return diagnostics.EvaluateRemoteAccess(in)
}

func (s *Server) usesSecureTunnel() bool {
	if s.cloudflare == nil {
		return false
	}
	cfg := s.cloudflare.config()
	return cfg.PublicHost != "" && (cfg.Setup == cfSetupTunnelDocker || cfg.Setup == cfSetupTunnelHost)
}

// remotePublicURL is the address the owner already gave: the tunnel's, then a trusted origin with
// a public-looking name, then the one shared with other libraries, then any other trusted origin.
func (s *Server) remotePublicURL(ctx context.Context) string {
	base := s.hosting.getConfig().BaseURL
	if s.cloudflare != nil {
		if host := s.cloudflare.config().PublicHost; host != "" {
			return "https://" + host + base
		}
	}
	origins := s.hosting.allTrustedOrigins()
	for _, scheme := range []string{"https", "http"} {
		for _, o := range origins {
			if u, err := url.Parse(o); err == nil && u.Scheme == scheme && !isLocalDirectHostHeader(u.Host) {
				return o + base
			}
		}
	}
	var raw, shared string
	if s.db.ReadMain().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'exchange' AND key = 'public_url'").Scan(&raw) == nil {
		_ = json.Unmarshal([]byte(raw), &shared)
	}
	if u, err := url.Parse(strings.TrimSpace(shared)); err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http") {
		return u.Scheme + "://" + strings.ToLower(u.Host) + base
	}
	for _, o := range origins {
		if u, err := url.Parse(o); err == nil && !isLoopbackHostHeader(u.Host) {
			return o + base
		}
	}
	return ""
}

// handleRemoteSelfTest answers a running self-test's one-time marker with sixteen zero bytes and
// anything else like a path that does not exist.
func (s *Server) handleRemoteSelfTest(w http.ResponseWriter, r *http.Request) {
	st := s.remoteAccess
	if !st.markers.Consume(r.PathValue("marker"), st.now(), s.describeSelfTest(r)) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	s.learnHome(r)
	reply := make([]byte, 16)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	if r.Method != http.MethodGet || r.Header.Get("Range") == "" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(reply)
		return
	}
	w.Header().Set("Content-Range", "bytes 0-15/32")
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(reply[:8])
	_ = http.NewResponseController(w).Flush()
	select {
	case <-time.After(diagnostics.RemoteReplyPause):
	case <-r.Context().Done():
		return
	}
	_, _ = w.Write(reply[8:])
}

func (s *Server) describeSelfTest(r *http.Request) diagnostics.RemoteSeen {
	seen := diagnostics.RemoteSeen{
		Forwarded:   hasForwardingHeaders(r),
		PeerTrusted: s.hosting.isTrustedPeer(r),
		HTTPS:       forwardedProtoIsHTTPS(r),
		DirectTLS:   r.TLS != nil,
		Cloudflare:  r.Header.Get("CF-Ray") != "",
		Range:       r.Header.Get("Range") != "",
		Upgrade:     strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade"),
	}
	for _, name := range []string{"X-Forwarded-For", "X-Real-IP", "CF-Connecting-IP", "Forwarded"} {
		seen.HasVisitor = seen.HasVisitor || strings.TrimSpace(r.Header.Get(name)) != ""
	}
	if untrusted, addr := s.hosting.untrustedProxy(r); untrusted {
		seen.PeerAddr = addr
	} else {
		seen.PeerTrusted = true
	}
	s.remoteAccess.mu.Lock()
	seen.HostKept = strings.EqualFold(hostNameOnly(r.Host), s.remoteAccess.testing)
	s.remoteAccess.mu.Unlock()
	return seen
}

func hostNameOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.Trim(hostport, "[]")
}

// networkHash stands in for an address in memory. IPv6 homes get a whole network, so only the
// part all their devices share counts.
func (st *remoteAccessState) networkHash(a netip.Addr) uint64 {
	return maphash.Comparable(st.seed, homeNetworkOf(a))
}

func homeNetworkOf(a netip.Addr) netip.Prefix {
	a = a.Unmap()
	bits := 32
	if a.Is6() {
		bits = 56
	}
	p, _ := a.Prefix(bits)
	return p
}

// cameFromOutside reports whether addr is a visitor on the internet and not this home. homeKnown
// is false when this home's own address of the same kind (IPv4 or IPv6) is not known.
func (st *remoteAccessState) cameFromOutside(addr netip.Addr) (outside, homeKnown bool) {
	if !addr.IsValid() || netguard.CheckPublicIP(addr) != nil {
		return false, false
	}
	v6 := addr.Unmap().Is6()
	st.mu.Lock()
	last := st.last
	_, atHome := st.home[homeNetworkOf(addr)]
	homeKnown = st.homeKnownLocked(v6)
	st.mu.Unlock()
	if atHome {
		return false, true
	}
	if last != nil {
		for _, own := range last.Addrs {
			if homeNetworkOf(own) == homeNetworkOf(addr) {
				return false, true
			}
		}
	}
	nets, err := localInterfaceAddrs()
	if err != nil {
		return false, false
	}
	for _, n := range nets {
		ipn, ok := n.(*net.IPNet)
		if !ok {
			continue
		}
		own, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		if homeNetworkOf(own) == homeNetworkOf(addr) {
			return false, true
		}
		if own.Unmap().Is6() == v6 && netguard.CheckPublicIP(own) == nil {
			homeKnown = true
		}
	}
	return true, homeKnown
}

func remoteVisitKind(r *http.Request) string {
	switch {
	case isPlayerStream(r):
		return "stream"
	case strings.HasPrefix(r.URL.Path, "/api/"):
		return "api"
	}
	return "page"
}

// watchRemoteVisit notes a proxy whose headers are ignored and, at most once a minute, watches
// whether a request from outside gets a good answer.
func (s *Server) watchRemoteVisit(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	st := s.remoteAccess
	if st == nil || s.hosting == nil {
		return w
	}
	now := st.now()
	if untrusted, addr := s.hosting.untrustedProxy(r); untrusted && addr != "" {
		if a, err := netip.ParseAddr(addr); err == nil {
			st.mu.Lock()
			st.proxyAddr, st.proxyAt = a, now
			st.mu.Unlock()
		}
	}
	st.mu.Lock()
	due := now.Sub(st.visit.At) >= remoteVisitEvery
	st.mu.Unlock()
	if !due || strings.HasPrefix(r.URL.Path, diagnostics.RemoteSelfTestPath) {
		return w
	}
	from := s.hosting.clientIP(r)
	outside, homeKnown := st.cameFromOutside(from)
	if !outside {
		return w
	}
	visit := remoteVisit{At: now, Kind: remoteVisitKind(r), from: st.networkHash(from), v6: from.Unmap().Is6()}
	slot := &st.visit
	if visitor, viaCloudflare := cloudflareVisitor(r); viaCloudflare {
		if visitor != from {
			homeKnown, visit.from = false, 0
		}
		if !homeKnown {
			slot = &st.unsure
			st.mu.Lock()
			seen := st.unsure.from == visit.from && now.Sub(st.unsure.At) < remoteVisitEvery
			st.mu.Unlock()
			if seen {
				return w
			}
		}
	}
	return &remoteVisitWriter{ResponseWriter: w, answered: func(status int) {
		if status >= http.StatusBadRequest {
			return
		}
		st.mu.Lock()
		*slot = visit
		st.mu.Unlock()
	}}
}

type remoteVisitWriter struct {
	http.ResponseWriter
	answered func(status int)
	done     bool
}

func (w *remoteVisitWriter) note(status int) {
	if !w.done && status >= http.StatusOK {
		w.done = true
		w.answered(status)
	}
}

func (w *remoteVisitWriter) WriteHeader(status int) {
	w.note(status)
	w.ResponseWriter.WriteHeader(status)
}

func (w *remoteVisitWriter) Write(p []byte) (int, error) {
	w.note(http.StatusOK)
	return w.ResponseWriter.Write(p)
}

func (w *remoteVisitWriter) Flush() {
	w.note(http.StatusOK)
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *remoteVisitWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
