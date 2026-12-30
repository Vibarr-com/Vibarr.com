package torrent

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"
)

// One host opening many silent connections must not use up every incoming handshake slot.
func TestIncomingSilentConnectionsFromOneHostAreCapped(t *testing.T) {
	e := newTestEngine(t, nil)
	if !e.vpnAllowed(context.Background()) {
		t.Fatal("the VPN gate is closed")
	}
	e.ensureListener()
	port := e.ListenPort()
	if port == 0 {
		t.Fatal("the engine is not listening")
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	var held []net.Conn
	t.Cleanup(func() {
		for _, c := range held {
			_ = c.Close()
		}
	})
	for i := 0; i < maxShakesPerHost; i++ {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	waitFor(t, 2*time.Second, "the silent connections to be accepted", func() bool {
		return len(e.shakes) == maxShakesPerHost
	})
	extra, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	held = append(held, extra)
	_ = extra.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("a further silent connection from the same host was kept open (err=%v)", err)
	}
	if n := len(e.shakes); n != maxShakesPerHost {
		t.Fatalf("%d handshake slots in use, want %d", n, maxShakesPerHost)
	}
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}
