package requests

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCreateNormalizesAndDeduplicatesUnicodeRequestTitles(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := NewService(dbm, nil, nil)

	created, err := svc.Create(ctx, "alice", CreateInput{
		UserID:    1,
		MediaType: "movie",
		Title:     "Cafe\u0301 Society",
		Year:      2016,
	})
	if err != nil {
		t.Fatalf("Create NFD request: %v", err)
	}
	if created.Title != "Caf\u00e9 Society" {
		t.Fatalf("stored request title = %q, want canonical NFC %q", created.Title, "Caf\u00e9 Society")
	}

	_, err = svc.Create(ctx, "bob", CreateInput{
		UserID:    2,
		MediaType: "movie",
		Title:     "CAF\u00c9 SOCIETY",
		Year:      2016,
	})
	if !errors.Is(err, ErrDuplicateRequest) {
		t.Fatalf("expected ErrDuplicateRequest for NFC case-variant, got %v", err)
	}
}
