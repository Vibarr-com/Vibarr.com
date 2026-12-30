package requests

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRequestNegativeTMDBAndIssueBounds(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, nil, nil)
	ctx := context.Background()

	// 1. Negative tmdb_id must be rejected so it cannot bypass duplicate/blacklist ID checks.
	if _, err := svc.Create(ctx, "member1", CreateInput{
		MediaType: "movie",
		TMDBID:    -1,
		Title:     "Blocked Movie",
	}); err == nil {
		t.Fatalf("expected negative tmdb_id to be rejected")
	}

	// 2. Oversized rel_path in CreateIssue must be rejected.
	if _, err := svc.CreateIssue(ctx, 7, "member1", CreateIssueInput{
		TitleName: "Movie",
		RelPath:   strings.Repeat("a", 1025),
	}); err == nil {
		t.Fatalf("expected oversized rel_path to be rejected")
	}

	// 3. Per-user open media issue cap (MaxOpenIssuesPerAccount) prevents issue flooding.
	for i := 0; i < MaxOpenIssuesPerAccount; i++ {
		if _, err := svc.CreateIssue(ctx, 7, "member1", CreateIssueInput{
			TitleName: "Movie",
			Category:  "playback",
		}); err != nil {
			t.Fatalf("CreateIssue %d failed unexpectedly: %v", i, err)
		}
	}
	if _, err := svc.CreateIssue(ctx, 7, "member1", CreateIssueInput{
		TitleName: "Movie",
		Category:  "playback",
	}); !errors.Is(err, ErrOpenIssueCapHit) {
		t.Fatalf("issue beyond cap = %v, want ErrOpenIssueCapHit", err)
	}
}
