package email

import (
	"net/smtp"
	"testing"
)

func TestPlainAuthAllowsAllLoopbackHostsAndBlocksPlainRemote(t *testing.T) {
	for _, host := range []string{"localhost", "mail.localhost", "127.0.0.1", "127.0.0.2", "::1"} {
		a := &plainAuth{username: "u", password: "p", host: host}
		mech, resp, err := a.Start(&smtp.ServerInfo{Name: host, TLS: false})
		if err != nil {
			t.Fatalf("plainAuth.Start(%q, TLS=false) unexpected error: %v", host, err)
		}
		if mech != "PLAIN" || string(resp) != "\x00u\x00p" {
			t.Fatalf("plainAuth.Start(%q) = (%q, %q), want PLAIN/\\x00u\\x00p", host, mech, string(resp))
		}
	}

	remote := &plainAuth{username: "u", password: "p", host: "smtp.example.com"}
	if _, _, err := remote.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: false}); err == nil {
		t.Fatal("expected plainAuth on non-loopback host without TLS to fail")
	}
	if _, _, err := remote.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: true}); err != nil {
		t.Fatalf("plainAuth on non-loopback host with TLS failed: %v", err)
	}
}
