package desktopbrowser

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultSelfPort = "9705"

// selfScope describes the addresses that lead back to this server. A request from the browser
// arrives here as a local connection, so pages must never be able to make one.
type selfScope struct {
	host       string // Host header the owner's UI was served on
	listenPort int    // port this server listens on, when known
	cdpPort    string // the browser's own debugging port
	lookup     func(ctx context.Context, host string) ([]net.IP, error)
}

func normHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.Trim(strings.TrimSpace(h), "[]")), ".")
}

func splitHostHeader(hostport string) (host, port string) {
	hostport = strings.TrimSpace(hostport)
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return normHost(h), p
	}
	return normHost(hostport), ""
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		return "443"
	}
	return "80"
}

func literalIP(h string) (net.IP, bool) {
	if ip := net.ParseIP(h); ip != nil {
		return ip, true
	}
	return parseLooseIPv4(h)
}

func isLocalMachineIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

func (s selfScope) ports() map[string]bool {
	out := map[string]bool{}
	if _, p := splitHostHeader(s.host); p != "" {
		out[p] = true
	}
	if s.listenPort > 0 {
		out[strconv.Itoa(s.listenPort)] = true
	} else {
		out[defaultSelfPort] = true
	}
	if s.cdpPort != "" {
		out[s.cdpPort] = true
	}
	return out
}

// matches reports whether u leads back to this server or to the browser's debugging port.
func (s selfScope) matches(ctx context.Context, u *url.URL) bool {
	if u == nil {
		return false
	}
	h := normHost(u.Hostname())
	if h == "" {
		return false
	}
	port := effectivePort(u)
	ports := s.ports()
	selfHost, selfPort := splitHostHeader(s.host)
	if selfHost != "" && h == selfHost {
		if ports[port] || (selfPort == "" && (port == "80" || port == "443")) {
			return true
		}
	}
	local := h == "localhost" || strings.HasSuffix(h, ".localhost")
	ip, isIP := literalIP(h)
	if isIP {
		local = isLocalMachineIP(ip)
	}
	if local {
		return ports[port] || (s.cdpPort != "" && port == s.cdpPort)
	}
	if isIP || !ports[port] {
		return false
	}
	// A name on the listen or debugging port is refused outright: a lookup here can disagree with the browser's own.
	if ((s.listenPort > 0 && port == strconv.Itoa(s.listenPort)) || (s.cdpPort != "" && port == s.cdpPort)) && port != "80" && port != "443" {
		return true
	}
	if s.lookup == nil {
		return false
	}
	// Otherwise refuse the name when it points at this machine or cannot be checked.
	ips, err := s.lookup(ctx, h)
	if err != nil {
		return true
	}
	for _, ip := range ips {
		if isLocalMachineIP(ip) {
			return true
		}
	}
	return false
}

func lookupHostIPs(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.IP)
	}
	return out, nil
}

// cachedLookup keeps answers for a short time so a server on port 80 or 443 does not resolve every request.
func cachedLookup(lookup func(context.Context, string) ([]net.IP, error)) func(context.Context, string) ([]net.IP, error) {
	type entry struct {
		ips  []net.IP
		till time.Time
	}
	var mu sync.Mutex
	seen := map[string]entry{}
	return func(ctx context.Context, host string) ([]net.IP, error) {
		now := time.Now()
		mu.Lock()
		e, ok := seen[host]
		mu.Unlock()
		if ok && now.Before(e.till) {
			return e.ips, nil
		}
		ips, err := lookup(ctx, host)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		if len(seen) >= 256 {
			clear(seen)
		}
		seen[host] = entry{ips: ips, till: now.Add(30 * time.Second)}
		mu.Unlock()
		return ips, nil
	}
}

func (p *browserProc) requestBlocked(rawURL string) bool {
	sc := p.guard.Load()
	if sc == nil {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		// The browser accepts addresses this parser rejects: judge those by scheme and host alone.
		scheme, rest, _ := strings.Cut(rawURL, "://")
		switch strings.ToLower(scheme) {
		case "http", "https", "ws", "wss":
		default:
			return false
		}
		if i := strings.IndexAny(rest, "/?#\\"); i >= 0 {
			rest = rest[:i]
		}
		rest = rest[strings.LastIndex(rest, "@")+1:]
		if u, err = url.Parse(scheme + "://" + rest + "/"); err != nil {
			return true
		}
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return sc.matches(ctx, u)
}

var (
	pauseAllRequests   = map[string]any{"patterns": []map[string]string{{"urlPattern": "*"}}}
	attachChildTargets = map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}
)

// cdpSend writes a command without waiting for its reply; sessionID names a child target, "" the page.
func (p *browserProc) cdpSend(sessionID, method string, params any) {
	msg := map[string]any{"id": p.nextID.Add(1), "method": method}
	if params != nil {
		msg["params"] = params
	}
	if sessionID != "" {
		msg["sessionId"] = sessionID
	}
	raw, _ := json.Marshal(msg)
	_ = p.cdp.WriteText(raw)
}

// guardChildTarget puts the request check on a frame that runs in its own process before letting it start.
func (p *browserProc) guardChildTarget(sessionID string) {
	p.cdpSend(sessionID, "Fetch.enable", pauseAllRequests)
	p.cdpSend(sessionID, "Target.setAutoAttach", attachChildTargets)
	p.cdpSend(sessionID, "Runtime.runIfWaitingForDebugger", nil)
}

func (p *browserProc) answerPausedRequest(sessionID, requestID, rawURL, resourceType, frameID string) {
	if !p.requestBlocked(rawURL) {
		p.cdpSend(sessionID, "Fetch.continueRequest", map[string]any{"requestId": requestID})
		return
	}
	p.cdpSend(sessionID, "Fetch.failRequest", map[string]any{"requestId": requestID, "errorReason": "BlockedByClient"})
	// Only a blocked page load is worth a message; frames inside a page fail quietly.
	main, _ := p.mainFrame.Load().(string)
	if resourceType == "Document" && (main == "" || frameID == "" || frameID == main) {
		p.sendToClient(map[string]any{"type": "notice", "detail": errSelfTarget.Error()})
	}
}
