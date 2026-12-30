package ondemand

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestStreamSourceURIEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	ctx := context.Background()
	var titleID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at)
			 VALUES ('movie', 12345, 'Vault Test', 2026, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`,
		).Scan(&titleID)
	}); err != nil {
		t.Fatal(err)
	}

	st := NewStore(dbm)
	secretURI := "https://api.nzb.example/getnzb/999?apikey=SUPER_SECRET_KEY_123"
	saved, err := st.UpsertSource(ctx, StreamSource{
		MediaType:    "movie",
		TitleID:      titleID,
		Protocol:     "usenet",
		ReleaseTitle: "Vault.Test.2026.1080p",
		SourceURI:    secretURI,
	})
	if err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}

	var storedRaw string
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT source_uri FROM stream_sources WHERE id = ?", saved.ID).Scan(&storedRaw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedRaw, "SUPER_SECRET_KEY_123") {
		t.Fatalf("stream_sources.source_uri stored in plaintext in SQLite: %q", storedRaw)
	}

	got, err := st.GetSource(ctx, saved.ID)
	if err != nil {
		t.Fatalf("GetSource: %v", err)
	}
	if got.SourceURI != secretURI {
		t.Fatalf("GetSource decrypted URI = %q, want %q", got.SourceURI, secretURI)
	}
	list, err := st.ListForLibrary(ctx, "movie", titleID, 0)
	if err != nil || len(list) != 1 || list[0].SourceURI != secretURI {
		t.Fatalf("ListForLibrary = %+v err=%v", list, err)
	}
}
