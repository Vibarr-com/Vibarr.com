package creators

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCreatorsTrackedCountLockEvictionAndAvatarSanitization_Cycle139(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	ch, err := svc.Create(ctx, CreateInput{
		Title:      "Test Creator",
		ChannelURL: "https://www.youtube.com/@testcreator139",
		MaxVideos:  200,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Insert 125 channel_items directly to verify Get().TrackedCount reports all 125 (not capped at 100).
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 0; i < 125; i++ {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO channel_items (title_id, video_id, name, status, created_at, updated_at) VALUES (?, ?, ?, 'discovered', ?, ?)",
				ch.ID, fmt.Sprintf("vid_%04d", i), fmt.Sprintf("Video %d", i), now, now,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed items: %v", err)
	}

	got, err := svc.Get(ctx, ch.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(got.Items) != 100 {
		t.Fatalf("expected Items capped at 100, got %d", len(got.Items))
	}
	if got.TrackedCount != 125 {
		t.Fatalf("expected TrackedCount=125, got %d", got.TrackedCount)
	}

	// Touch per-channel lock, then Delete() and verify lock map entry is evicted.
	_ = svc.channelLock(ch.ID)
	if err := svc.Delete(ctx, ch.ID, false, ""); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	svc.lockMu.Lock()
	_, stillPresent := svc.locks[ch.ID]
	svc.lockMu.Unlock()
	if stillPresent {
		t.Fatalf("expected channel lock for id=%d to be evicted on Delete", ch.ID)
	}

	// safeAvatarURL allows clean HTTPS and rejects unsafe/plaintext URLs.
	if u := safeAvatarURL("https://yt3.googleusercontent.com/avatar.jpg"); u == "" {
		t.Fatal("expected clean https avatar URL allowed")
	}
	for _, bad := range []string{"javascript:alert(1)", "http://example.com/a.jpg", "https://user:pass@example.com/a.jpg", "https://example.com/a\n.jpg"} {
		if u := safeAvatarURL(bad); u != "" {
			t.Fatalf("expected safeAvatarURL(%q) == \"\", got %q", bad, u)
		}
	}
}
