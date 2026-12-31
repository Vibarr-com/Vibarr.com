package email

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestSendAutomationNotification(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil)
	ctx := context.Background()

	// Disabled SMTP returns a clear setup error.
	err = svc.SendAutomationNotification(ctx, "alerts@example.com", "[Vibarr] Test", "hello")
	if err == nil || !errors.Is(err, ErrSetup) || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("expected disabled setup error, got %v", err)
	}

	srv := startMockSMTP(t, true, false)
	_, err = svc.SaveConfig(ctx, ConfigPatch{
		Enabled:     boolPtr(true),
		Host:        strPtr("mail.example.test"),
		Port:        intPtr(587),
		TLSMode:     strPtr(TLSModeStartTLS),
		Username:    strPtr("vibarr@example.com"),
		Password:    strPtr("secret-smtp-pass"),
		FromAddress: strPtr("vibarr@example.com"),
		FromName:    strPtr("Vibarr"),
	})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	svc.SetDialContextForTest(func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.ln.Addr().String())
	})
	svc.SetTLSConfigForTest(func(host string) *tls.Config {
		return &tls.Config{InsecureSkipVerify: true, ServerName: host}
	})

	// Rejects invalid recipients and header injection attempts.
	for _, bad := range []string{"", "not-an-email", "a@b.com\r\nBcc: evil@example.com"} {
		if err := svc.SendAutomationNotification(ctx, bad, "[Vibarr] Alert", "body"); err == nil {
			t.Fatalf("expected error for invalid recipient %q", bad)
		}
	}

	// Delivers valid automation notification cleanly.
	if err := svc.SendAutomationNotification(ctx, "Alerts@Example.com", "[Vibarr] Media Imported", "Imported Dune (2021)"); err != nil {
		t.Fatalf("SendAutomationNotification: %v", err)
	}
	srv.mu.Lock()
	rcpt := srv.rcptTo
	raw := srv.data
	srv.mu.Unlock()
	if !strings.Contains(strings.ToLower(rcpt), "alerts@example.com") {
		t.Fatalf("expected rcpt alerts@example.com, got %q", rcpt)
	}
	if !strings.Contains(raw, "Subject: [Vibarr] Media Imported") || !strings.Contains(raw, "Imported Dune (2021)") {
		t.Fatalf("unexpected MIME payload:\n%s", raw)
	}

	// Failed sends refund quota and never leak SMTP password.
	svc.SetDialContextForTest(func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("535 authentication failed for secret-smtp-pass")
	})
	for i := 0; i < maxNotificationsPerRecipient+2; i++ {
		sendErr := svc.SendAutomationNotification(ctx, "refund@example.com", "[Vibarr] Alert", "body")
		if sendErr == nil {
			t.Fatalf("attempt %d: expected error", i)
		}
		if errors.Is(sendErr, ErrNotificationRateLimited) {
			t.Fatalf("attempt %d: failed sends must refund rate limit quota", i)
		}
		if strings.Contains(sendErr.Error(), "secret-smtp-pass") {
			t.Fatalf("error leaked SMTP password: %s", sendErr.Error())
		}
	}
}
