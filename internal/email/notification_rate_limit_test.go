package email

import (
	"bufio"
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestFailedNotificationSendRefundsRateLimitQuota(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil)
	ctx := context.Background()
	_, err = svc.SaveConfig(ctx, ConfigPatch{
		Enabled:               boolPtr(true),
		Host:                  strPtr("127.0.0.1"),
		Port:                  intPtr(2525),
		TLSMode:               strPtr(TLSModePlain),
		FromAddress:           strPtr("vibarr@example.com"),
		NotifyRequestApproved: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Simulate SMTP server unreachable for more than maxNotificationsPerRecipient attempts.
	dialErr := errors.New("smtp temporarily unreachable")
	svc.SetDialContextForTest(func(context.Context, string, string) (net.Conn, error) {
		return nil, dialErr
	})

	for i := 0; i < maxNotificationsPerRecipient+5; i++ {
		_, err := svc.SendRequestStatus(ctx, RequestEmail{
			To:        "member@example.com",
			Status:    "approved",
			Title:     "Test Movie",
			MediaType: "movie",
		})
		if err == nil {
			t.Fatalf("attempt %d: expected SMTP error, got nil", i)
		}
		if errors.Is(err, ErrNotificationRateLimited) {
			t.Fatalf("attempt %d: failed sends should not exhaust rate limit quota", i)
		}
	}
}

func TestUncertainDeliveryAfterDATADoesNotRefundQuota(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil)
	ctx := context.Background()
	_, err = svc.SaveConfig(ctx, ConfigPatch{
		Enabled:               boolPtr(true),
		Host:                  strPtr("127.0.0.1"),
		Port:                  intPtr(2525),
		TLSMode:               strPtr(TLSModePlain),
		FromAddress:           strPtr("vibarr@example.com"),
		NotifyRequestApproved: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Fake SMTP server that accepts MAIL/RCPT/DATA, reads the full body through ".", then drops
	// the connection without sending the final 250 OK (delivery is uncertain).
	svc.SetDialContextForTest(func(context.Context, string, string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			r := bufio.NewReader(c2)
			_, _ = c2.Write([]byte("220 mock.local ESMTP\r\n"))
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				up := strings.ToUpper(strings.TrimSpace(line))
				switch {
				case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
					_, _ = c2.Write([]byte("250 mock.local\r\n"))
				case strings.HasPrefix(up, "MAIL FROM"), strings.HasPrefix(up, "RCPT TO"):
					_, _ = c2.Write([]byte("250 OK\r\n"))
				case up == "DATA":
					_, _ = c2.Write([]byte("354 End data with <CR><LF>.<CR><LF>\r\n"))
					for {
						dl, derr := r.ReadString('\n')
						if derr != nil || strings.TrimRight(dl, "\r\n") == "." {
							return // drop connection before final 250 OK
						}
					}
				default:
					return
				}
			}
		}()
		return c1, nil
	})

	for i := 0; i < maxNotificationsPerRecipient; i++ {
		_, err := svc.SendRequestStatus(ctx, RequestEmail{
			To:        "flaky@example.com",
			Status:    "approved",
			Title:     "Test Movie",
			MediaType: "movie",
		})
		if err == nil {
			t.Fatalf("attempt %d: expected EOF error after dropped DATA close", i)
		}
		if errors.Is(err, ErrNotificationRateLimited) {
			t.Fatalf("attempt %d: rate limited too early", i)
		}
	}

	// The next attempt must hit ErrNotificationRateLimited because prior deliveries were uncertain.
	_, err = svc.SendRequestStatus(ctx, RequestEmail{
		To:        "flaky@example.com",
		Status:    "approved",
		Title:     "Test Movie",
		MediaType: "movie",
	})
	if !errors.Is(err, ErrNotificationRateLimited) {
		t.Fatalf("expected ErrNotificationRateLimited after %d uncertain deliveries, got %v", maxNotificationsPerRecipient, err)
	}
}

func TestExplicitSMTPRejectAfterDATARefundsQuota(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil)
	ctx := context.Background()
	_, err = svc.SaveConfig(ctx, ConfigPatch{
		Enabled:               boolPtr(true),
		Host:                  strPtr("127.0.0.1"),
		Port:                  intPtr(2525),
		TLSMode:               strPtr(TLSModePlain),
		FromAddress:           strPtr("vibarr@example.com"),
		NotifyRequestApproved: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Fake SMTP server that explicitly rejects the message with 554 after DATA.
	svc.SetDialContextForTest(func(context.Context, string, string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			r := bufio.NewReader(c2)
			_, _ = c2.Write([]byte("220 mock.local ESMTP\r\n"))
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				up := strings.ToUpper(strings.TrimSpace(line))
				switch {
				case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
					_, _ = c2.Write([]byte("250 mock.local\r\n"))
				case strings.HasPrefix(up, "MAIL FROM"), strings.HasPrefix(up, "RCPT TO"):
					_, _ = c2.Write([]byte("250 OK\r\n"))
				case up == "DATA":
					_, _ = c2.Write([]byte("354 End data with <CR><LF>.<CR><LF>\r\n"))
					for {
						dl, derr := r.ReadString('\n')
						if derr != nil {
							return
						}
						if strings.TrimRight(dl, "\r\n") == "." {
							_, _ = c2.Write([]byte("554 5.7.1 Message rejected\r\n"))
							return
						}
					}
				default:
					return
				}
			}
		}()
		return c1, nil
	})

	for i := 0; i < maxNotificationsPerRecipient+5; i++ {
		_, err := svc.SendRequestStatus(ctx, RequestEmail{
			To:        "rejected@example.com",
			Status:    "approved",
			Title:     "Test Movie",
			MediaType: "movie",
		})
		if err == nil {
			t.Fatalf("attempt %d: expected 554 reject error, got nil", i)
		}
		if errors.Is(err, ErrNotificationRateLimited) {
			t.Fatalf("attempt %d: explicit 554 rejection after DATA should refund quota", i)
		}
	}
}
