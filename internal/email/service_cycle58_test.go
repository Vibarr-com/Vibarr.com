package email

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestSanitizeErrorClassification_cycle58(t *testing.T) {
	cases := []struct {
		err  string
		want string
	}{
		// "authority" contains "auth": must still be reported as a TLS problem, not bad credentials.
		{"tls: failed to verify certificate: x509: certificate signed by unknown authority", "TLS handshake failed"},
		{"tls: first record does not look like a TLS handshake", "TLS handshake failed"},
		{"535 5.7.8 Username and Password not accepted", "authentication failed"},
		{"534 5.7.9 Application-specific password required", "authentication failed"},
		{"530 5.7.0 Authentication Required", "requires login"},
		{"unencrypted connection", "unencrypted connection"},
		{"554 5.7.1 Relay access denied", "rejected the message"},
		{"553 5.7.1 Sender address rejected: not owned by user", "rejected the message"},
		{"dial tcp 10.0.0.5:587: i/o timeout", "timed out"},
		{"dial tcp: lookup smtp.nope.invalid: no such host", "Could not reach"},
		{"SMTP server does not advertise STARTTLS", "does not support STARTTLS"},
		{"something odd", "SMTP delivery failed"},
	}
	for _, tc := range cases {
		if got := SanitizeError(errors.New(tc.err)); !strings.Contains(got, tc.want) {
			t.Errorf("%q -> %q, want contains %q", tc.err, got, tc.want)
		}
	}
	if SanitizeError(nil) != "" {
		t.Fatal("nil error must sanitize to empty")
	}
}

func TestSMTPCredentialsNeverDroppedWhenAuthNotOffered_cycle58(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	svc := NewService(dbm, nil)

	srv := startMockSMTP(t, false, true)
	srv.mu.Lock()
	srv.noAuth = true
	srv.mu.Unlock()
	svc.SetDialContextForTest(func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", srv.ln.Addr().String())
	})
	svc.SetTLSConfigForTest(func(host string) *tls.Config {
		return &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	})
	if _, err := svc.SaveConfig(ctx, ConfigPatch{
		Enabled: boolPtr(true), Host: strPtr("mail.example.test"), Port: intPtr(465), TLSMode: strPtr(TLSModeTLS),
		Username: strPtr("mailer@example.test"), Password: strPtr("app-pass-1234"), FromAddress: strPtr("vibarr@example.test"),
	}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.SendTest(ctx, "friend@example.test", "Home Cinema")
	if err == nil || res.OK {
		t.Fatalf("configured credentials must not be silently dropped: err=%v res=%+v", err, res)
	}
	if !strings.Contains(res.Detail, "did not offer AUTH") || strings.Contains(res.Detail, "app-pass-1234") {
		t.Fatalf("detail must explain the missing AUTH without leaking the password: %q", res.Detail)
	}
	srv.mu.Lock()
	gotMail := srv.mailFrom
	srv.mu.Unlock()
	if gotMail != "" {
		t.Fatalf("no anonymous MAIL FROM may be sent, got %q", gotMail)
	}
}
