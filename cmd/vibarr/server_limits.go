package main

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Connection-level limits. They bound how long a client can hold a connection without making
// progress and how many connections one address can hold, without capping response time: event
// streams, video and large downloads run for as long as they need.
var (
	// httpReadHeaderTimeout bounds how long a client may take to send its request headers.
	httpReadHeaderTimeout = 10 * time.Second
	// httpIdleTimeout closes a keep-alive connection that sends no further request.
	httpIdleTimeout = 120 * time.Second
)

const (
	// httpMaxHeaderBytes caps request headers (the net/http default is 1 MiB).
	httpMaxHeaderBytes = 64 << 10
	// defaultMaxConnsPerIP is far above what a household's browsers, players and apps open at
	// once, and far below what exhausts file descriptors.
	defaultMaxConnsPerIP = 512
	maxConnsPerIPEnvVar  = "VIBARR_MAX_CONNS_PER_IP"
	// connCapWarnEvery spaces out the log line about an address that is at the cap.
	connCapWarnEvery = 10 * time.Minute
)

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
		MaxHeaderBytes:    httpMaxHeaderBytes,
		ConnState: func(conn net.Conn, state http.ConnState) {
			if c, ok := conn.(*countedConn); ok {
				c.setQuiet(state == http.StateNew || state == http.StateIdle)
			}
		},
	}
}

// maxConnsPerIP returns the per-address connection cap: VIBARR_MAX_CONNS_PER_IP when set to a
// whole number (0 turns the cap off), otherwise the default.
func maxConnsPerIP(getenv func(string) string) int {
	if raw := strings.TrimSpace(getenv(maxConnsPerIPEnvVar)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	return defaultMaxConnsPerIP
}

// limitConnsPerIP wraps ln so that one remote address can hold at most max open connections.
// Behind a reverse proxy or a forwarded port every visitor has the same address, so at the cap a
// new connection takes the place of the one that has been quiet longest (no request in progress);
// only when all of them are busy is the new one closed. max <= 0 disables the cap.
func limitConnsPerIP(ln net.Listener, max int) net.Listener {
	if max <= 0 {
		return ln
	}
	return &perIPListener{Listener: ln, max: max, open: map[netip.Addr]map[*countedConn]struct{}{}}
}

// connLimitKey is the unit connections are counted by: the address itself for IPv4, the /64 for
// IPv6 (one host can use every address in its /64).
func connLimitKey(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	if addr.Is6() {
		if p, err := addr.WithZone("").Prefix(64); err == nil {
			return p.Addr()
		}
	}
	return addr
}

type perIPListener struct {
	net.Listener
	max    int
	mu     sync.Mutex
	open   map[netip.Addr]map[*countedConn]struct{}
	warned time.Time // only used by Accept
}

func (l *perIPListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ap, perr := netip.ParseAddrPort(conn.RemoteAddr().String())
		if perr != nil {
			return conn, nil
		}
		c := &countedConn{Conn: conn, listener: l, key: connLimitKey(ap.Addr())}
		full, oldest := l.atCap(c.key)
		if full {
			l.warnAtCap(c.key)
			if oldest == nil {
				_ = conn.Close()
				continue
			}
			_ = oldest.Close()
		}
		l.add(c)
		return c, nil
	}
}

// atCap reports whether key holds all the connections it may, and which of them has been quiet
// longest (nil when all are busy).
func (l *perIPListener) atCap(key netip.Addr) (full bool, oldest *countedConn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.open[key]) < l.max {
		return false, nil
	}
	for c := range l.open[key] {
		if !c.quietSince.IsZero() && (oldest == nil || c.quietSince.Before(oldest.quietSince)) {
			oldest = c
		}
	}
	return true, oldest
}

func (l *perIPListener) add(c *countedConn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open[c.key] == nil {
		l.open[c.key] = map[*countedConn]struct{}{}
	}
	l.open[c.key][c] = struct{}{}
}

func (l *perIPListener) release(c *countedConn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.open[c.key], c)
	if len(l.open[c.key]) == 0 {
		delete(l.open, c.key)
	}
}

func (l *perIPListener) warnAtCap(key netip.Addr) {
	if !l.warned.IsZero() && time.Since(l.warned) < connCapWarnEvery {
		return
	}
	l.warned = time.Now()
	slog.Warn("one address holds as many connections as it may; its quiet ones are closed first, then new ones are refused",
		"address", key.String(), "limit", l.max, "setting", maxConnsPerIPEnvVar)
}

// countedConn gives its slot back when it closes.
type countedConn struct {
	net.Conn
	listener   *perIPListener
	key        netip.Addr
	quietSince time.Time // zero while a request is being served; guarded by listener.mu
	once       sync.Once
}

func (c *countedConn) setQuiet(quiet bool) {
	c.listener.mu.Lock()
	defer c.listener.mu.Unlock()
	c.quietSince = time.Time{}
	if quiet {
		c.quietSince = time.Now()
	}
}

func (c *countedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.listener.release(c) })
	return err
}

// ReadFrom keeps the kernel file-to-socket copy net/http uses for media and backup downloads.
func (c *countedConn) ReadFrom(r io.Reader) (int64, error) {
	if rf, ok := c.Conn.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{c.Conn}, r)
}
