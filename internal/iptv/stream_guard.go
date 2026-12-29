package iptv

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// A channel's stream is fetched on behalf of household members, and its playlist decides which
// further addresses are fetched. A provider on the internet must not be able to use that to read
// services that only listen on this machine or the home network. A channel whose own stream is
// on the home network (a tuner, a local proxy) keeps full access to it.

type streamGuardKey struct{}

// streamGuard is the rule for every fetch made while serving one channel.
type streamGuard struct {
	streamHost string
	privateOK  bool
	loopbackOK bool
}

var errPrivateStreamTarget = errors.New("stream points at a local address the channel's provider may not reach")

var (
	cgnatPrefix      = netip.MustParsePrefix("100.64.0.0/10")
	localNAT64Prefix = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFourPrefix  = netip.MustParsePrefix("2002::/16")
)

// streamLookupNetIP resolves channel hostnames; a variable so tests can supply deterministic records.
var streamLookupNetIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, network, host)
}

func unwrapAddr(a netip.Addr) (netip.Addr, bool) {
	a = a.Unmap()
	b := a.As16()
	switch {
	case localNAT64Prefix.Contains(a):
		return a, true
	case iptvNAT64Prefix.Contains(a):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), false
	case sixToFourPrefix.Contains(a):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), false
	}
	return a, false
}

func isPrivateAddr(a netip.Addr) bool {
	u, localNAT64 := unwrapAddr(a)
	if localNAT64 {
		return true
	}
	return u.IsLoopback() || u.IsPrivate() || u.IsUnspecified() || cgnatPrefix.Contains(u)
}

func isLoopbackAddr(a netip.Addr) bool {
	u, _ := unwrapAddr(a)
	return u.IsLoopback()
}

const (
	hostPrivacyTTL     = time.Minute
	hostPrivacyMaxKeep = 512
)

type hostClass struct {
	resolved    bool
	notFound    bool
	anyPrivate  bool
	allPrivate  bool
	anyLoopback bool
	allLoopback bool
}

type hostPrivacyEntry struct {
	cls hostClass
	at  time.Time
}

var hostPrivacy = struct {
	sync.Mutex
	m map[string]hostPrivacyEntry
}{m: map[string]hostPrivacyEntry{}}

func classifyHost(ctx context.Context, host string) hostClass {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" {
		return hostClass{}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		priv := isPrivateAddr(addr)
		loop := isLoopbackAddr(addr)
		return hostClass{resolved: true, anyPrivate: priv, allPrivate: priv, anyLoopback: loop, allLoopback: loop}
	}
	now := time.Now()
	hostPrivacy.Lock()
	if e, ok := hostPrivacy.m[host]; ok && now.Sub(e.at) < hostPrivacyTTL {
		hostPrivacy.Unlock()
		return e.cls
	}
	hostPrivacy.Unlock()

	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var cls hostClass
	if addrs, err := streamLookupNetIP(lookupCtx, "ip", host); err == nil && len(addrs) > 0 {
		cls.resolved = true
		cls.allPrivate = true
		cls.allLoopback = true
		for _, a := range addrs {
			if isPrivateAddr(a) {
				cls.anyPrivate = true
			} else {
				cls.allPrivate = false
			}
			if isLoopbackAddr(a) {
				cls.anyLoopback = true
			} else {
				cls.allLoopback = false
			}
		}
		hostPrivacy.Lock()
		if len(hostPrivacy.m) >= hostPrivacyMaxKeep {
			clear(hostPrivacy.m)
		}
		hostPrivacy.m[host] = hostPrivacyEntry{cls: cls, at: now}
		hostPrivacy.Unlock()
	} else if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			cls.notFound = true
		}
	}
	return cls
}

// hostIsPrivate reports whether host is, or resolves to any, loopback or home-network address.
func hostIsPrivate(ctx context.Context, host string) bool {
	return classifyHost(ctx, host).anyPrivate
}

// hostIsPrivateOrUnresolved fails closed for channel-host filtering on public playlists:
// any host that resolves to a private address OR cannot be resolved (timeout/DNS error) is blocked.
func hostIsPrivateOrUnresolved(ctx context.Context, host string) bool {
	cls := classifyHost(ctx, host)
	return !cls.resolved || cls.anyPrivate
}

// hostResolvedPublic reports whether host is public (fails closed as true on lookup error)
// and whether the DNS/IP lookup actually succeeded so callers only persist confirmed results.
func hostResolvedPublic(ctx context.Context, host string) (isPublic, resolved bool) {
	cls := classifyHost(ctx, host)
	return !cls.allPrivate, cls.resolved
}

// hostIsAllPrivate reports whether every address host resolves to is private/loopback,
// preventing dual-record public+private DNS names from claiming home-network privileges.
func hostIsAllPrivate(ctx context.Context, host string) bool {
	return classifyHost(ctx, host).allPrivate
}

// withStreamGuard returns a context under which fetches for the channel at streamURL obey the rule.
func withStreamGuard(ctx context.Context, streamURL string) context.Context {
	return withStreamGuardForTarget(ctx, streamURL, false)
}

// withStreamGuardForTarget pins public-origin channels (those loaded from a public playlist)
// so DNS rebinding of the channel host to a LAN or loopback address can never grant private access.
func withStreamGuardForTarget(ctx context.Context, streamURL string, publicOrigin bool) context.Context {
	g := &streamGuard{}
	if u, err := url.Parse(streamURL); err == nil {
		g.streamHost = strings.ToLower(u.Hostname())
		if !publicOrigin {
			cls := classifyHost(ctx, g.streamHost)
			g.privateOK = cls.allPrivate
			g.loopbackOK = cls.allLoopback
		}
	}
	return context.WithValue(ctx, streamGuardKey{}, g)
}

func streamGuardFrom(ctx context.Context) *streamGuard {
	g, _ := ctx.Value(streamGuardKey{}).(*streamGuard)
	return g
}

// checkStreamTarget refuses a playlist entry or redirect that leads a channel to an address class
// its origin may not reach (public -> private/loopback, or non-loopback LAN -> loopback).
func checkStreamTarget(ctx context.Context, target *url.URL) error {
	g := streamGuardFrom(ctx)
	if g == nil || target == nil {
		return nil
	}
	cls := classifyHost(ctx, target.Hostname())
	if !g.privateOK && cls.anyPrivate {
		return errPrivateStreamTarget
	}
	if !g.loopbackOK && cls.anyLoopback {
		return errPrivateStreamTarget
	}
	return nil
}

// guardDial is the connection-time half of the rule.
func guardDial(ctx context.Context, address string) error {
	g := streamGuardFrom(ctx)
	if g == nil {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return nil
	}
	if !g.privateOK && isPrivateAddr(addr) {
		return errPrivateStreamTarget
	}
	if !g.loopbackOK && isLoopbackAddr(addr) {
		return errPrivateStreamTarget
	}
	return nil
}

// relayableType reports whether a response of this content type is relayed without looking at
// its body.
func relayableType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	return strings.HasPrefix(ct, "video/") || strings.HasPrefix(ct, "audio/") || ct == "text/vtt" || ct == "application/mp4"
}

// nonMediaTextType reports whether an explicit Content-Type identifies a web page, API payload,
// or structured document rather than a media stream, so it is refused even on 206 Partial Content
// responses. (text/plain is handled via binary body sniffing because some providers mislabel .ts.)
func nonMediaTextType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	switch ct {
	case "text/html", "application/xhtml+xml", "application/json", "text/json",
		"application/xml", "text/xml", "application/javascript", "text/javascript":
		return true
	}
	return strings.HasSuffix(ct, "+json") || strings.HasSuffix(ct, "+xml")
}

// looksLikeText reports whether the start of a body is readable text. Media segments, encrypted
// or not, are binary; a page, a JSON answer or a plain message is never part of a stream.
func looksLikeText(head []byte) bool {
	if len(head) == 0 {
		return false
	}
	// Subtitle segments are text and are often sent without their proper content type.
	if bytes.HasPrefix(bytes.TrimPrefix(head, []byte("\xEF\xBB\xBF")), []byte("WEBVTT")) {
		return false
	}
	// A multi-byte character may be cut off by the end of the sample.
	for i := 0; i < 3 && len(head) > 0 && !utf8.Valid(head); i++ {
		head = head[:len(head)-1]
	}
	if len(head) == 0 || !utf8.Valid(head) {
		return false
	}
	for _, b := range head {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			return false
		}
		if b == 0x7f {
			return false
		}
	}
	return true
}

// logoLeaksCredentials reports whether a channel logo address is likely to carry the provider
// login: it is hosted by the provider itself and either has a query string or repeats a long
// path part or query value of the playlist or stream address (where such providers put the
// user name and password).
func logoLeaksCredentials(logo string, related ...string) bool {
	lu, err := url.Parse(logo)
	if err != nil || lu.Hostname() == "" {
		return false
	}
	const minSecretLen = 6
	logoParts := map[string]bool{}
	for _, seg := range strings.Split(lu.Path, "/") {
		if len(seg) >= minSecretLen {
			logoParts[seg] = true
		}
	}
	for _, raw := range related {
		ru, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(ru.Hostname(), lu.Hostname()) {
			continue
		}
		if lu.RawQuery != "" {
			return true
		}
		for _, seg := range strings.Split(ru.Path, "/") {
			if logoParts[seg] {
				return true
			}
		}
		for _, vals := range ru.Query() {
			for _, v := range vals {
				if logoParts[v] {
					return true
				}
			}
		}
	}
	return false
}
