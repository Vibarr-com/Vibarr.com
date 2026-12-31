package torrent

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxTrackerReplyBytes = 2 << 20
	maxTrackerPeers      = 500
	minAnnounceInterval  = 60 * time.Second
	maxAnnounceInterval  = 60 * time.Minute
	udpTrackerMagic      = 0x41727101980
)

var (
	cgnatPrefix      = netip.MustParsePrefix("100.64.0.0/10")
	nat64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalPrefix = netip.MustParsePrefix("64:ff9b:1::/48")
	ietfProtoPrefix  = netip.MustParsePrefix("192.0.0.0/24")
	benchmarkPrefix  = netip.MustParsePrefix("198.18.0.0/15")
	reservedV4Prefix = netip.MustParsePrefix("240.0.0.0/4")
	sixToFourPrefix  = netip.MustParsePrefix("2002::/16")
	awsIMDS6Addr     = netip.MustParseAddr("fd00:ec2::254")
	alibabaIMDS4Addr = netip.MustParseAddr("100.100.100.200")
	azureWireV4Addr  = netip.MustParseAddr("168.63.129.16")
)

// AnnounceRequest describes one tracker announce.
type AnnounceRequest struct {
	InfoHash   InfoHash
	PeerID     [20]byte
	Port       int
	Uploaded   int64
	Downloaded int64
	Left       int64
	// Event is "", "started", "completed" or "stopped".
	Event   string
	NumWant int
	Key     uint32
}

// AnnounceResponse is a tracker's answer.
type AnnounceResponse struct {
	Interval time.Duration
	Peers    []netip.AddrPort
	Seeders  int
	Leechers int
}

// TrackerClient announces to HTTP(S) and UDP trackers.
type TrackerClient struct {
	// AllowLocal permits loopback and private tracker addresses (tests only).
	AllowLocal bool
	// UDPTimeout is the first UDP wait; each retry doubles it.
	UDPTimeout time.Duration
	UDPRetries int
	httpClient *http.Client
}

// NewTrackerClient builds a client whose every connection, redirects included, is checked
// against the address policy.
func NewTrackerClient(allowLocal bool) *TrackerClient {
	tc := &TrackerClient{AllowLocal: allowLocal, UDPTimeout: 4 * time.Second, UDPRetries: 3}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: tc.dialControl}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          8,
		IdleConnTimeout:       60 * time.Second,
	}
	tc.httpClient = &http.Client{
		Timeout:   30 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many tracker redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("tracker redirected to an unsupported scheme")
			}
			if !tc.AllowLocal && hostLooksLocal(req.URL.Hostname()) {
				return errors.New("tracker redirected to a local address")
			}
			return nil
		},
	}
	return tc
}

func (tc *TrackerClient) dialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	a, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return errors.New("tracker address is not an IP")
	}
	if !TrackerAddrAllowed(a, tc.AllowLocal) {
		return errors.New("tracker address is not allowed")
	}
	return nil
}

func hostLooksLocal(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if a, err := netip.ParseAddr(h); err == nil {
		return !TrackerAddrAllowed(a, false)
	}
	return false
}

func isAlwaysBlockedAddr(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return true
	}
	if a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() {
		return true
	}
	if a == awsIMDS6Addr || a == alibabaIMDS4Addr || a == azureWireV4Addr {
		return true
	}
	return nat64Prefix.Contains(a) || nat64LocalPrefix.Contains(a) || sixToFourPrefix.Contains(a)
}

// TrackerAddrAllowed reports whether Vibarr may contact a tracker at a. Loopback, private and
// shared-carrier ranges are refused unless allowLocal is set.
func TrackerAddrAllowed(a netip.Addr, allowLocal bool) bool {
	a = a.Unmap()
	if isAlwaysBlockedAddr(a) {
		return false
	}
	if allowLocal {
		return true
	}
	return !(a.IsLoopback() || a.IsPrivate() ||
		cgnatPrefix.Contains(a) ||
		ietfProtoPrefix.Contains(a) ||
		benchmarkPrefix.Contains(a) ||
		reservedV4Prefix.Contains(a))
}

// PeerAddrAllowed reports whether a peer address may be dialed. Loopback, private LAN/ULA,
// CGNAT, link-local, unspecified, multicast and special-use addresses are refused unless allowLocal is set.
func PeerAddrAllowed(ap netip.AddrPort, allowLocal bool) bool {
	a := ap.Addr().Unmap()
	if ap.Port() == 0 || isAlwaysBlockedAddr(a) {
		return false
	}
	if allowLocal {
		return true
	}
	return !(a.IsLoopback() || a.IsPrivate() ||
		cgnatPrefix.Contains(a) ||
		ietfProtoPrefix.Contains(a) ||
		benchmarkPrefix.Contains(a) ||
		reservedV4Prefix.Contains(a))
}

// TrackerHost returns a tracker's host for messages; the path and query may hold a passkey.
func TrackerHost(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return "tracker"
}

// Announce sends req to the tracker at rawURL.
func (tc *TrackerClient) Announce(ctx context.Context, rawURL string, req AnnounceRequest) (AnnounceResponse, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return AnnounceResponse{}, errors.New("invalid tracker URL")
	}
	if !tc.AllowLocal && hostLooksLocal(u.Hostname()) {
		return AnnounceResponse{}, fmt.Errorf("%s: local tracker addresses are not allowed", TrackerHost(rawURL))
	}
	var resp AnnounceResponse
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		resp, err = tc.announceHTTP(ctx, u, req)
	case "udp":
		resp, err = tc.announceUDP(ctx, u, req)
	default:
		return AnnounceResponse{}, errors.New("unsupported tracker scheme")
	}
	if err != nil {
		return AnnounceResponse{}, fmt.Errorf("%s: %s", TrackerHost(rawURL), scrubURLs(err.Error()))
	}
	resp.Interval = clampInterval(resp.Interval)
	kept := resp.Peers[:0]
	for _, p := range resp.Peers {
		if PeerAddrAllowed(p, tc.AllowLocal) {
			kept = append(kept, p)
		}
	}
	resp.Peers = kept
	return resp, nil
}

func clampInterval(d time.Duration) time.Duration {
	if d < minAnnounceInterval {
		return minAnnounceInterval
	}
	if d > maxAnnounceInterval {
		return maxAnnounceInterval
	}
	return d
}

// scrubURLs drops anything that looks like a URL from an error so passkeys never reach a log.
func scrubURLs(s string) string {
	fields := strings.Fields(s)
	for i, f := range fields {
		if strings.Contains(f, "://") {
			fields[i] = "[tracker]"
		}
	}
	return strings.Join(fields, " ")
}

func escapeBytes(b []byte) string {
	const hexDigits = "0123456789ABCDEF"
	var sb strings.Builder
	for _, c := range b {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			sb.WriteByte(c)
			continue
		}
		sb.WriteByte('%')
		sb.WriteByte(hexDigits[c>>4])
		sb.WriteByte(hexDigits[c&15])
	}
	return sb.String()
}

func (tc *TrackerClient) announceHTTP(ctx context.Context, u *url.URL, req AnnounceRequest) (AnnounceResponse, error) {
	q := []string{
		"info_hash=" + escapeBytes(req.InfoHash[:]),
		"peer_id=" + escapeBytes(req.PeerID[:]),
		"port=" + strconv.Itoa(req.Port),
		"uploaded=" + strconv.FormatInt(req.Uploaded, 10),
		"downloaded=" + strconv.FormatInt(req.Downloaded, 10),
		"left=" + strconv.FormatInt(req.Left, 10),
		"compact=1",
		"numwant=" + strconv.Itoa(req.NumWant),
		"key=" + strconv.FormatUint(uint64(req.Key), 16),
	}
	if req.Event != "" {
		q = append(q, "event="+req.Event)
	}
	uCopy := *u
	uCopy.Fragment = ""
	full := uCopy.String()
	sep := "?"
	if uCopy.RawQuery != "" {
		sep = "&"
	}
	full += sep + strings.Join(q, "&")
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, full, nil)
	if err != nil {
		return AnnounceResponse{}, errors.New("invalid tracker URL")
	}
	hreq.Header.Set("User-Agent", "Vibarr")
	hresp, err := tc.httpClient.Do(hreq)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return AnnounceResponse{}, err
	}
	defer hresp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(hresp.Body, maxTrackerReplyBytes+1))
	if err != nil {
		return AnnounceResponse{}, err
	}
	if len(body) > maxTrackerReplyBytes {
		return AnnounceResponse{}, errors.New("tracker reply too large")
	}
	if hresp.StatusCode != http.StatusOK {
		return AnnounceResponse{}, fmt.Errorf("tracker answered HTTP %d", hresp.StatusCode)
	}
	return parseHTTPAnnounce(body)
}

func parseHTTPAnnounce(body []byte) (AnnounceResponse, error) {
	v, err := Decode(body)
	if err != nil {
		return AnnounceResponse{}, errors.New("tracker reply is not valid bencode")
	}
	d, ok := v.(map[string]any)
	if !ok {
		return AnnounceResponse{}, errors.New("tracker reply is not a dictionary")
	}
	if fr, ok := d["failure reason"].(string); ok {
		if runes := []rune(fr); len(runes) > 200 {
			fr = string(runes[:200])
		}
		return AnnounceResponse{}, fmt.Errorf("tracker refused: %s", sanitizeText(fr))
	}
	var out AnnounceResponse
	if iv, ok := d["interval"].(int64); ok && iv > 0 {
		out.Interval = time.Duration(min(iv, 86400)) * time.Second
	}
	if c, ok := d["complete"].(int64); ok && c >= 0 {
		out.Seeders = int(min(c, 1<<30))
	}
	if c, ok := d["incomplete"].(int64); ok && c >= 0 {
		out.Leechers = int(min(c, 1<<30))
	}
	switch p := d["peers"].(type) {
	case string:
		out.Peers = append(out.Peers, parseCompactPeers([]byte(p), 6)...)
	case []any:
		for _, e := range p {
			pd, ok := e.(map[string]any)
			if !ok {
				continue
			}
			ip, _ := pd["ip"].(string)
			port, _ := pd["port"].(int64)
			a, err := netip.ParseAddr(ip)
			if err != nil || port <= 0 || port > 65535 {
				continue
			}
			out.Peers = append(out.Peers, netip.AddrPortFrom(a.Unmap(), uint16(port)))
			if len(out.Peers) >= maxTrackerPeers {
				break
			}
		}
	}
	if p6, ok := d["peers6"].(string); ok {
		out.Peers = append(out.Peers, parseCompactPeers([]byte(p6), 18)...)
	}
	if len(out.Peers) > maxTrackerPeers {
		out.Peers = out.Peers[:maxTrackerPeers]
	}
	return out, nil
}

func sanitizeText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// parseCompactPeers reads 6-byte IPv4 or 18-byte IPv6 compact peer entries.
func parseCompactPeers(b []byte, size int) []netip.AddrPort {
	var out []netip.AddrPort
	for i := 0; i+size <= len(b) && len(out) < maxTrackerPeers; i += size {
		var a netip.Addr
		if size == 6 {
			a = netip.AddrFrom4([4]byte(b[i : i+4]))
		} else {
			a = netip.AddrFrom16([16]byte(b[i : i+16])).Unmap()
		}
		port := binary.BigEndian.Uint16(b[i+size-2:])
		if port != 0 {
			out = append(out, netip.AddrPortFrom(a, port))
		}
	}
	return out
}

func randomUint32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

func (tc *TrackerClient) announceUDP(ctx context.Context, u *url.URL, req AnnounceRequest) (AnnounceResponse, error) {
	port := u.Port()
	if port == "" {
		return AnnounceResponse{}, errors.New("UDP tracker URL has no port")
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil || len(addrs) == 0 {
		return AnnounceResponse{}, errors.New("could not resolve tracker host")
	}
	var target netip.Addr
	for _, a := range addrs {
		if TrackerAddrAllowed(a, tc.AllowLocal) {
			target = a.Unmap()
			break
		}
	}
	if !target.IsValid() {
		return AnnounceResponse{}, errors.New("tracker address is not allowed")
	}
	pn, err := strconv.Atoi(port)
	if err != nil || pn <= 0 || pn > 65535 {
		return AnnounceResponse{}, errors.New("invalid UDP tracker port")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", netip.AddrPortFrom(target, uint16(pn)).String())
	if err != nil {
		return AnnounceResponse{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	connID, err := tc.udpRoundTrip(ctx, conn, func(tx uint32) []byte {
		b := make([]byte, 16)
		binary.BigEndian.PutUint64(b[0:], udpTrackerMagic)
		binary.BigEndian.PutUint32(b[8:], 0)
		binary.BigEndian.PutUint32(b[12:], tx)
		return b
	}, 0, 16)
	if err != nil {
		return AnnounceResponse{}, err
	}
	cid := binary.BigEndian.Uint64(connID[8:16])

	events := map[string]uint32{"": 0, "completed": 1, "started": 2, "stopped": 3}
	reply, err := tc.udpRoundTrip(ctx, conn, func(tx uint32) []byte {
		b := make([]byte, 98)
		binary.BigEndian.PutUint64(b[0:], cid)
		binary.BigEndian.PutUint32(b[8:], 1)
		binary.BigEndian.PutUint32(b[12:], tx)
		copy(b[16:36], req.InfoHash[:])
		copy(b[36:56], req.PeerID[:])
		binary.BigEndian.PutUint64(b[56:], uint64(max(req.Downloaded, 0)))
		binary.BigEndian.PutUint64(b[64:], uint64(max(req.Left, 0)))
		binary.BigEndian.PutUint64(b[72:], uint64(max(req.Uploaded, 0)))
		binary.BigEndian.PutUint32(b[80:], events[req.Event])
		binary.BigEndian.PutUint32(b[88:], req.Key)
		binary.BigEndian.PutUint32(b[92:], uint32(int32(req.NumWant)))
		binary.BigEndian.PutUint16(b[96:], uint16(req.Port))
		return b
	}, 1, 20)
	if err != nil {
		return AnnounceResponse{}, err
	}
	peerLen := 6
	if target.Is6() {
		peerLen = 18
	}
	out := AnnounceResponse{
		Interval: time.Duration(binary.BigEndian.Uint32(reply[8:12])) * time.Second,
		Leechers: int(binary.BigEndian.Uint32(reply[12:16]) & 0x3fffffff),
		Seeders:  int(binary.BigEndian.Uint32(reply[16:20]) & 0x3fffffff),
		Peers:    parseCompactPeers(reply[20:], peerLen),
	}
	return out, nil
}

// udpRoundTrip sends a request and waits for the matching reply, retrying with doubling waits.
func (tc *TrackerClient) udpRoundTrip(ctx context.Context, conn net.Conn, build func(tx uint32) []byte, action uint32, minLen int) ([]byte, error) {
	wait := tc.UDPTimeout
	if wait <= 0 {
		wait = 4 * time.Second
	}
	retries := max(tc.UDPRetries, 1)
	buf := make([]byte, 20+18*maxTrackerPeers)
	for attempt := 0; attempt < retries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tx := randomUint32()
		if _, err := conn.Write(build(tx)); err != nil {
			return nil, err
		}
		deadline := time.Now().Add(wait)
		_ = conn.SetReadDeadline(deadline)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() && ctx.Err() == nil {
					break
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, err
			}
			if n < 8 || binary.BigEndian.Uint32(buf[4:8]) != tx {
				continue
			}
			got := binary.BigEndian.Uint32(buf[0:4])
			if got == 3 {
				msg := string(buf[8:n])
				if len(msg) > 200 {
					msg = msg[:200]
				}
				return nil, fmt.Errorf("tracker refused: %s", sanitizeText(msg))
			}
			if got != action || n < minLen {
				return nil, errors.New("unexpected UDP tracker reply")
			}
			return append([]byte(nil), buf[:n]...), nil
		}
		wait *= 2
	}
	return nil, errors.New("UDP tracker did not answer")
}
