package email

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// A port that expects TLS from the first byte never sends the plain greeting.
func silentServerDial(t *testing.T) func(ctx context.Context, network, addr string) (net.Conn, error) {
	t.Helper()
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		client, server := net.Pipe()
		t.Cleanup(func() { _ = server.Close() })
		return client, nil
	}
}

func TestPort465WithoutImplicitTLSSaysWhichSettingIsWrong(t *testing.T) {
	svc := NewService(nil, nil)
	svc.SetDialContextForTest(silentServerDial(t))
	cfg := storedConfig{Host: "smtp.example.com", Port: 465, TLSMode: TLSModeStartTLS, FromAddress: "vibarr@example.com"}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	res, err := svc.sendWithConfig(ctx, cfg, "user@example.com", "subject", "plain", "<p>html</p>", "test")
	if err == nil {
		t.Fatal("a server that never greets cannot accept mail")
	}
	if !strings.Contains(res.Detail, "465") || !strings.Contains(res.Detail, "Implicit TLS") {
		t.Fatalf("detail should name the port and the TLS mode, got %q", res.Detail)
	}
	if strings.Contains(strings.ToLower(res.Detail), "firewall") {
		t.Fatalf("detail still blames the network: %q", res.Detail)
	}
}

func TestSilentServerOnOtherPortsKeepsTheTimeoutMessage(t *testing.T) {
	svc := NewService(nil, nil)
	svc.SetDialContextForTest(silentServerDial(t))
	cfg := storedConfig{Host: "smtp.example.com", Port: 587, TLSMode: TLSModeStartTLS, FromAddress: "vibarr@example.com"}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	res, err := svc.sendWithConfig(ctx, cfg, "user@example.com", "subject", "plain", "<p>html</p>", "test")
	if err == nil {
		t.Fatal("a server that never greets cannot accept mail")
	}
	if !strings.Contains(res.Detail, "timed out") {
		t.Fatalf("detail = %q", res.Detail)
	}
}
