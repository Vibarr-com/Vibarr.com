package webhooks

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

func TestNetworkFailuresReadPlainly(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"dial tcp 192.168.1.5:8080: connect: connection refused", "Nothing answered"},
		{"dial tcp: lookup gotfy.lan on 192.168.1.1:53: no such host", "could not be found"},
		{"context deadline exceeded (Client.Timeout exceeded while awaiting headers)", "did not answer in time"},
		{"net/http: timeout awaiting response headers", "did not answer in time"},
		{"tls: failed to verify certificate: x509: certificate signed by unknown authority", "certificate"},
		{"http: server gave HTTP response to HTTPS client", "http://"},
		{"read tcp 192.168.1.9:51000->192.168.1.5:8080: read: connection reset by peer", "closed the connection"},
		{"dial tcp 192.168.1.5:8080: connect: no route to host", "could not be reached"},
		{"dial tcp 192.168.1.5:8080: connect: operation timed out", "did not answer in time"},
		{"write tcp 192.168.1.9:51000->192.168.1.5:8080: write: broken pipe", "closed the connection"},
	}
	for _, c := range cases {
		got := plainNetworkError(c.raw)
		if !strings.Contains(got, c.want) {
			t.Errorf("%q -> %q, want it to mention %q", c.raw, got, c.want)
		}
		if strings.Contains(got, "192.168.") || strings.Contains(got, "dial tcp") {
			t.Errorf("%q -> %q still carries the raw network text", c.raw, got)
		}
	}
	if got := plainNetworkError("context canceled"); got != "context canceled" {
		t.Errorf("unknown text should pass through, got %q", got)
	}
}

func TestDraftTestAgainstClosedPortExplainsItself(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	svc := &Service{client: newHardenedClient()}
	res, err := svc.TestDraft(context.Background(), "generic", "http://"+addr+"/hook")
	if err == nil {
		t.Fatal("a closed port cannot deliver")
	}
	if errors.Is(err, errPermanent) {
		t.Fatalf("a refused connection must stay retryable: %v", err)
	}
	if !strings.Contains(res.Detail, "Nothing answered") || strings.Contains(res.Detail, "dial tcp") || strings.Contains(res.Detail, addr) {
		t.Fatalf("detail = %q", res.Detail)
	}
}
