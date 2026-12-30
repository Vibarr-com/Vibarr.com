package movies_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/db/dbtest"
	"github.com/vibarr/vibarr/internal/movies"
)

func seededMovieLibrary(tb testing.TB, count int) (*movies.Service, *dbtest.StatementCounter) {
	tb.Helper()
	dir := tb.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	dbm, err := db.Open(mainPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		tb.Fatalf("db.Open: %v", err)
	}
	tb.Cleanup(func() { _ = dbm.Close() })
	ctx := context.Background()
	tx, err := dbm.Main.BeginTx(ctx, nil)
	if err != nil {
		tb.Fatal(err)
	}
	for i := 1; i <= count; i++ {
		// Every third title is a series, so movie ids are not contiguous.
		if i%3 == 0 {
			if _, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', ?, 2020, 'now', 'now')", fmt.Sprintf("Series %d", i)); err != nil {
				tb.Fatal(err)
			}
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, tmdb_id, title, year, overview, created_at, updated_at) VALUES ('movie', ?, ?, 2021, ?, 'now', 'now')",
			1000+i, fmt.Sprintf("Movie %04d", i), fmt.Sprintf("Synopsis of movie %d.", i))
		if err != nil {
			tb.Fatal(err)
		}
		id, _ := res.LastInsertId()
		for _, label := range []string{"Default", "4K"} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO slots (title_id, label, created_at, updated_at) VALUES (?, ?, 'now', 'now')", id, label); err != nil {
				tb.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	counter := dbtest.CountMainStatements(tb, dbm, mainPath)
	return movies.NewService(dbm), counter
}

func TestMoviePageRunsTwoStatementsWhateverItsSize(t *testing.T) {
	svc, counter := seededMovieLibrary(t, 120)
	ctx := context.Background()
	for _, limit := range []int{0, 1, 25, 100} {
		counter.Reset()
		list, err := svc.ListMoviesPage(ctx, movies.ListOptions{Limit: limit})
		if err != nil {
			t.Fatalf("limit %d: %v", limit, err)
		}
		want := limit
		if limit == 0 {
			want = 120
		}
		if len(list) != want {
			t.Fatalf("limit %d: got %d movies, want %d", limit, len(list), want)
		}
		for _, m := range list {
			if len(m.Slots) != 2 {
				t.Fatalf("limit %d: movie %d has %d slots, want 2", limit, m.ID, len(m.Slots))
			}
		}
		if got := counter.Count(); got != 2 {
			t.Fatalf("limit %d: %d statements, want 2: %q", limit, got, counter.Statements())
		}
	}
}

func TestMovieKeysetWalkVisitsEveryMovieOnceNewestFirst(t *testing.T) {
	svc, _ := seededMovieLibrary(t, 95)
	ctx := context.Background()
	seen := map[int64]bool{}
	var beforeID, previous int64
	for {
		page, err := svc.ListMoviesPage(ctx, movies.ListOptions{BeforeID: beforeID, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page {
			if seen[m.ID] {
				t.Fatalf("movie %d returned twice", m.ID)
			}
			if previous != 0 && m.ID >= previous {
				t.Fatalf("movie %d came after %d, want newest first", m.ID, previous)
			}
			seen[m.ID], previous = true, m.ID
		}
		if len(page) < 20 {
			break
		}
		beforeID = page[len(page)-1].ID
	}
	if len(seen) != 95 {
		t.Fatalf("walk saw %d movies, want 95", len(seen))
	}
}

func TestMovieListOptionsTrimAndSearch(t *testing.T) {
	svc, _ := seededMovieLibrary(t, 40)
	ctx := context.Background()

	compact, err := svc.ListMoviesPage(ctx, movies.ListOptions{Limit: 5, OmitOverview: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range compact {
		if m.Overview != "" || m.Title == "" {
			t.Fatalf("compact row = %+v, want a title and no overview", m)
		}
	}

	hits, err := svc.ListMoviesPage(ctx, movies.ListOptions{Search: "movie 003"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 10 {
		t.Fatalf("search matched %d movies, want the 10 titled Movie 003x", len(hits))
	}
	total, err := svc.CountMovies(ctx, movies.ListOptions{Search: "movie 003", Limit: 3, Offset: 2, BeforeID: 5})
	if err != nil || total != 10 {
		t.Fatalf("CountMovies = %d, %v; want 10 regardless of paging fields", total, err)
	}
	// A wildcard typed by the user is matched literally.
	if none, err := svc.ListMoviesPage(ctx, movies.ListOptions{Search: "%"}); err != nil || len(none) != 0 {
		t.Fatalf("search for a literal %% matched %d movies (%v), want 0", len(none), err)
	}
}

func TestSparseSearchPageReadsOnlyItsOwnSlots(t *testing.T) {
	svc, counter := seededMovieLibrary(t, 1200)
	ctx := context.Background()
	counter.Reset()
	// "005" matches Movie 0005, 0050-0059 and 1005: twelve titles spread over the whole library.
	hits, err := svc.ListMoviesPage(ctx, movies.ListOptions{Search: "005", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 12 {
		t.Fatalf("search matched %d movies, want 12", len(hits))
	}
	for _, m := range hits {
		if len(m.Slots) != 2 || m.Slots[0].TitleID != m.ID || m.Slots[1].TitleID != m.ID {
			t.Fatalf("movie %d slots = %+v, want its own 2", m.ID, m.Slots)
		}
	}
	stmts := counter.Statements()
	if len(stmts) != 2 {
		t.Fatalf("%d statements, want 2: %q", len(stmts), stmts)
	}
	if strings.Contains(stmts[1], "BETWEEN") {
		t.Fatalf("a 12-title page read the slots of every title between its first and last id: %s", stmts[1])
	}

	// A plain page is contiguous and keeps the range read.
	counter.Reset()
	page, err := svc.ListMoviesPage(ctx, movies.ListOptions{Limit: 100})
	if err != nil || len(page) != 100 {
		t.Fatalf("plain page = %d movies, %v", len(page), err)
	}
	for _, m := range page {
		if len(m.Slots) != 2 {
			t.Fatalf("movie %d has %d slots, want 2", m.ID, len(m.Slots))
		}
	}
	if stmts := counter.Statements(); len(stmts) != 2 || !strings.Contains(stmts[1], "BETWEEN") {
		t.Fatalf("plain page statements = %q, want the range read", stmts)
	}
}

func TestMovieSearchScansTheSearchIndex(t *testing.T) {
	svc, counter := seededMovieLibrary(t, 40)
	ctx := context.Background()
	counter.Reset()
	if hits, err := svc.ListMoviesPage(ctx, movies.ListOptions{Search: "movie 003", Limit: 5}); err != nil || len(hits) != 5 {
		t.Fatalf("search page = %d movies, %v; want 5", len(hits), err)
	}
	if n, err := svc.CountMovies(ctx, movies.ListOptions{Search: "movie 003"}); err != nil || n != 10 {
		t.Fatalf("search count = %d, %v; want 10", n, err)
	}
	stmts := counter.Statements()
	if len(stmts) != 3 {
		t.Fatalf("%d statements, want 3: %q", len(stmts), stmts)
	}
	for _, i := range []int{0, 2} {
		if !strings.Contains(stmts[i], "INDEXED BY idx_titles_media_id_title_year") {
			t.Fatalf("search statement reads whole title rows: %s", stmts[i])
		}
	}
	counter.Reset()
	if _, err := svc.ListMoviesPage(ctx, movies.ListOptions{Limit: 5}); err != nil {
		t.Fatal(err)
	}
	if stmts := counter.Statements(); strings.Contains(stmts[0], "INDEXED BY") {
		t.Fatalf("plain page names an index: %s", stmts[0])
	}
}

func BenchmarkListMoviesPage(b *testing.B) {
	svc, _ := seededMovieLibrary(b, 5000)
	ctx := context.Background()
	for _, bc := range []struct {
		name string
		opts movies.ListOptions
	}{
		{"whole_library", movies.ListOptions{}},
		{"page_500", movies.ListOptions{Limit: 500}},
		{"page_500_compact", movies.ListOptions{Limit: 500, OmitOverview: true}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := svc.ListMoviesPage(ctx, bc.opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
