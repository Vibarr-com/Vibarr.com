package main

import (
	"bufio"
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func startLimitedServer(t *testing.T, maxPerIP int) (addr string) {
	t.Helper()
	return startLimitedServerWith(t, maxPerIP, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
}

func startLimitedServerWith(t *testing.T, maxPerIP int, handler http.HandlerFunc) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newHTTPServer(ln.Addr().String(), handler)
	go func() { _ = srv.Serve(limitConnsPerIP(ln, maxPerIP)) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// closedWithin reports whether the peer closes the connection before the deadline.
func closedWithin(conn net.Conn, within time.Duration) bool {
	_ = conn.SetReadDeadline(time.Now().Add(within))
	_, err := io.Copy(io.Discard, conn)
	return err == nil
}

// A keep-alive connection that goes quiet is closed, and so is one that never finishes its
// request headers; before, an idle connection stayed open for as long as the client held it.
func TestIdleAndHalfOpenConnectionsAreClosed(t *testing.T) {
	prevIdle, prevHeader := httpIdleTimeout, httpReadHeaderTimeout
	httpIdleTimeout, httpReadHeaderTimeout = 200*time.Millisecond, 200*time.Millisecond
	defer func() { httpIdleTimeout, httpReadHeaderTimeout = prevIdle, prevHeader }()
	addr := startLimitedServer(t, 0)

	idle, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	_, _ = idle.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	resp, err := http.ReadResponse(bufio.NewReader(idle), nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("first request: %v %v", resp, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if !closedWithin(idle, 3*time.Second) {
		t.Error("idle keep-alive connection was still open after 3s")
	}

	half, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer half.Close()
	_, _ = half.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\nX-Slow: "))
	if !closedWithin(half, 3*time.Second) {
		t.Error("connection with unfinished headers was still open after 3s")
	}
}

// Request headers are capped well below the 1 MiB default.
func TestOversizedRequestHeadersAreRefused(t *testing.T) {
	addr := startLimitedServer(t, 0)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\nX-Big: " + strings.Repeat("a", 200<<10) + "\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("200 KiB of headers: status %d, want 431", resp.StatusCode)
	}
}

// answers sends one request on conn and reports whether it gets a 200.
func answers(conn net.Conn) bool {
	_, _ = conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

func dialServer(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// Visitors behind one forwarder share an address, so connections somebody opened and left quiet
// must not lock the others out: the one that has been quiet longest makes room.
func TestQuietConnectionsMakeRoomAtTheCap(t *testing.T) {
	addr := startLimitedServer(t, 3)
	var held []net.Conn
	for i := 0; i < 3; i++ {
		c := dialServer(t, addr)
		if !answers(c) {
			t.Fatalf("held connection %d was not answered", i)
		}
		held = append(held, c)
	}
	if !answers(dialServer(t, addr)) {
		t.Fatal("a new visitor was turned away while only quiet connections were open")
	}
	if !closedWithin(held[0], 3*time.Second) {
		t.Error("the connection that was quiet longest is still open")
	}
	for i, c := range held[1:] {
		if !answers(c) {
			t.Errorf("held connection %d was closed although one free place was enough", i+1)
		}
	}
}

// Connections that never finish a request make room too.
func TestUnfinishedRequestsMakeRoomAtTheCap(t *testing.T) {
	addr := startLimitedServer(t, 3)
	for i := 0; i < 6; i++ {
		_, _ = dialServer(t, addr).Write([]byte("GET / HTTP/1.1\r\nHost: x\r\nX-Slow: "))
	}
	if !answers(dialServer(t, addr)) {
		t.Error("a new visitor was turned away while only unfinished requests were open")
	}
}

// lockedLog collects log output that the server writes while the test reads it.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// One address cannot hold more than the per-address share of connections: while all of them are
// being served the next one is closed at once, none of them is cut off, and a slot frees up as
// soon as one goes away. The log says so once, not once per connection.
func TestConnectionsPerAddressAreCapped(t *testing.T) {
	var logged lockedLog
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(prevLog)

	started, finish := make(chan struct{}, 3), make(chan struct{})
	addr := startLimitedServerWith(t, 3, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/busy" {
			started <- struct{}{}
			select {
			case <-finish:
			case <-r.Context().Done():
			}
		}
		_, _ = w.Write([]byte("ok"))
	})
	var held []net.Conn
	for i := 0; i < 3; i++ {
		c := dialServer(t, addr)
		_, _ = c.Write([]byte("GET /busy HTTP/1.1\r\nHost: x\r\n\r\n"))
		held = append(held, c)
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatalf("request %d did not start", i)
		}
	}
	for i := 0; i < 3; i++ {
		if !closedWithin(dialServer(t, addr), 3*time.Second) {
			t.Error("a connection over the per-address cap was kept open")
		}
	}
	if n := strings.Count(logged.String(), maxConnsPerIPEnvVar); n != 1 {
		t.Errorf("the log names the setting %d times, want once:\n%s", n, logged.String())
	}

	_ = held[0].Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		_ = c.Close()
		if err == nil && resp.StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no slot was freed after a held connection closed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	close(finish)
	for i, c := range held[1:] {
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Errorf("busy connection %d was cut off: %v %v", i+1, resp, err)
		}
	}
}

// IPv6 clients are counted per /64, the smallest block a single host normally controls.
func TestConnectionCapGroupsIPv6ByNetwork(t *testing.T) {
	a := connLimitKey(netip.MustParseAddr("2001:db8:1:2::10"))
	b := connLimitKey(netip.MustParseAddr("2001:db8:1:2:ffff:ffff:ffff:ffff"))
	c := connLimitKey(netip.MustParseAddr("2001:db8:1:3::10"))
	if a != b || a == c {
		t.Errorf("IPv6 keys: %v %v %v, want the first two equal and the third different", a, b, c)
	}
	v4a := connLimitKey(netip.MustParseAddr("192.0.2.1"))
	v4b := connLimitKey(netip.MustParseAddr("192.0.2.2"))
	mapped := connLimitKey(netip.MustParseAddr("::ffff:192.0.2.1"))
	if v4a == v4b || v4a != mapped {
		t.Errorf("IPv4 keys: %v %v %v, want one key per address and the mapped form equal to the plain one", v4a, v4b, mapped)
	}
}

func TestConnectionCapCanBeSetOrSwitchedOffByEnvironment(t *testing.T) {
	for raw, want := range map[string]int{"": defaultMaxConnsPerIP, "64": 64, " 0 ": 0, "-5": defaultMaxConnsPerIP, "lots": defaultMaxConnsPerIP} {
		got := maxConnsPerIP(func(string) string { return raw })
		if got != want {
			t.Errorf("%s=%q: cap %d, want %d", maxConnsPerIPEnvVar, raw, got, want)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if limitConnsPerIP(ln, 0) != ln {
		t.Error("a cap of 0 must leave the listener unwrapped")
	}
}
