package requests_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestCreateRejectsOversizedTitleAndNotes(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := requests.NewService(dbm, movies.NewService(dbm), tv.NewService(dbm))
	ctx := context.Background()

	if _, err := svc.Create(ctx, "m", requests.CreateInput{Title: strings.Repeat("a", 900<<10)}); err == nil {
		t.Fatal("oversized title was stored")
	}
	if _, err := svc.Create(ctx, "m", requests.CreateInput{Title: "Ok", Notes: strings.Repeat("n", 900<<10)}); err == nil {
		t.Fatal("oversized notes were stored")
	}
	var n int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM requests").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rows stored = %d, want 0", n)
	}

	r, err := svc.Create(ctx, "m", requests.CreateInput{Title: strings.Repeat("é", 300), Notes: strings.Repeat("ü", 2000)})
	if err != nil {
		t.Fatalf("title and notes at the limit refused: %v", err)
	}
	if r.ID == 0 {
		t.Fatal("no id")
	}
}
