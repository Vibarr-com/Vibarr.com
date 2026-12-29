package email

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRequestNotificationStormIsCappedPerRecipient(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	svc := NewService(dbm, nil)

	srv := startMockSMTP(t, false, false)
	var delivered atomic.Int64
	svc.SetDialContextForTest(func(ctx context.Context, network, addr string) (net.Conn, error) {
		delivered.Add(1)
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", srv.ln.Addr().String())
	})
	if _, err := svc.SaveConfig(ctx, ConfigPatch{
		Enabled:               boolPtr(true),
		Host:                  strPtr("127.0.0.1"),
		Port:                  intPtr(2525),
		TLSMode:               strPtr(TLSModePlain),
		FromAddress:           strPtr("vibarr@example.test"),
		NotifyOwnerNewRequest: boolPtr(true),
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	clock := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return clock }

	send := func(to string, n int) error {
		_, err := svc.SendRequestStatus(ctx, RequestEmail{
			To: to, Username: "member", InstanceName: "Vibarr",
			Title: fmt.Sprintf("Movie %d", n), Year: 2026, MediaType: "movie", Status: "created",
		})
		return err
	}

	limited := 0
	for i := 0; i < 300; i++ {
		if err := send("owner@example.test", i); err != nil {
			if !errors.Is(err, ErrNotificationRateLimited) {
				t.Fatalf("unexpected send error on message %d: %v", i, err)
			}
			limited++
		}
	}
	if got := delivered.Load(); got != maxNotificationsPerRecipient {
		t.Fatalf("a burst of 300 notifications delivered %d emails to one mailbox, want at most %d", got, maxNotificationsPerRecipient)
	}
	if limited != 300-maxNotificationsPerRecipient {
		t.Fatalf("expected %d rate-limited sends, got %d", 300-maxNotificationsPerRecipient, limited)
	}

	// Another mailbox is not affected by the first one's burst.
	if err := send("member@example.test", 1); err != nil {
		t.Fatalf("second recipient should not be limited: %v", err)
	}

	// Owner-initiated mail is never held back by the notification cap.
	if res, err := svc.SendTest(ctx, "owner@example.test", "Vibarr"); err != nil || !res.OK {
		t.Fatalf("test email must still be delivered: err=%v res=%+v", err, res)
	}

	// The cap is a rolling window: delivery resumes once it has passed.
	clock = clock.Add(notificationWindow + time.Minute)
	if err := send("owner@example.test", 301); err != nil {
		t.Fatalf("notifications should resume after the window: %v", err)
	}
	if msg := SanitizeError(ErrNotificationRateLimited); msg != ErrNotificationRateLimited.Error() {
		t.Fatalf("rate-limit reason must reach the log unchanged, got %q", msg)
	}
}
