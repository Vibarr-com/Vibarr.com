package iptv

import (
	"context"
	"database/sql"
	"testing"
)

func TestIPTVAutoRefreshStaysIdleWhenUnconfiguredOrDisabled(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	// Fresh install with zero playlists/EPG sources must stay completely idle.
	if svc.HasActiveSources(ctx) {
		t.Fatalf("expected HasActiveSources=false when no playlists or EPG sources exist")
	}

	// Add an enabled playlist -> now active.
	pl, err := svc.CreatePlaylist(ctx, SourceInput{
		Name:    "Test",
		Content: "#EXTM3U\n#EXTINF:-1,Ch1\nhttps://cdn.example.invalid/live.m3u8\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !svc.HasActiveSources(ctx) {
		t.Fatalf("expected HasActiveSources=true with enabled playlist %d", pl.ID)
	}

	// Turning off module_iptv in Workspace Mode & Tools puts IPTV auto-refresh back to idle.
	if err := svc.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'module_iptv', 'false', '2026-01-01T00:00:00Z')`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if svc.HasActiveSources(ctx) {
		t.Fatalf("expected HasActiveSources=false when module_iptv is disabled")
	}
}
