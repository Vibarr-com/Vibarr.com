package indexers

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRecordFailurePreservesLongerCooldownAndRejectsUnsafeFeedLinks(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil)
	ctx := context.Background()
	longUntil := time.Now().UTC().Add(45 * time.Minute).Format(indexerTimeFormat)
	var id int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`INSERT INTO indexers (name, protocol, base_url, api_key, enabled, auto_hunt, health_status, consecutive_failures, cooldown_until, created_at, updated_at)
			 VALUES ('RateLimited', 'newznab', 'https://idx.example.com', 'secret', 1, 1, 'cooldown', 0, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`,
			longUntil,
		).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}

	ix, err := svc.recordFailure(ctx, id, "transient timeout", "secret")
	if err != nil {
		t.Fatalf("recordFailure: %v", err)
	}
	if ix.HealthStatus != "cooldown" || ix.CooldownUntil == nil || *ix.CooldownUntil != longUntil {
		t.Fatalf("recordFailure wiped/shortened 45m cooldown: status=%q cooldown=%v want=%q", ix.HealthStatus, ix.CooldownUntil, longUntil)
	}

	base, _ := url.Parse("https://idx.example.com/api?apikey=SECRET")
	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "data:text/html,hi"} {
		if got := resolveFeedLink(base, bad); got != "" {
			t.Fatalf("resolveFeedLink(%q) = %q, want empty string", bad, got)
		}
	}
	if got := resolveFeedLink(base, "/getnzb/42"); got != "https://idx.example.com/getnzb/42" {
		t.Fatalf("relative feed link = %q, want resolved https link without apikey", got)
	}
}
