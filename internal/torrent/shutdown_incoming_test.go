package torrent

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"
)

// A connection that never sends its handshake must not hold up shutdown.
func TestShutdownDoesNotWaitForSilentIncomingConnection(t *testing.T) {
	e := newTestEngine(t, nil)
	if !e.vpnAllowed(context.Background()) {
		t.Fatal("the VPN gate is closed")
	}
	e.ensureListener()
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(e.ListenPort())))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	waitFor(t, 2*time.Second, "the silent connection to be accepted", func() bool { return len(e.shakes) == 1 })

	start := time.Now()
	if err := e.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("shutdown waited %s for a connection that sent nothing", took.Round(time.Millisecond))
	}
	if n := len(e.shakes); n != 0 {
		t.Fatalf("%d incoming handshake(s) still running after shutdown", n)
	}
}
