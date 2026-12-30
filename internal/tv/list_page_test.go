package tv_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/db/dbtest"
	"github.com/vibarr/vibarr/internal/tv"
)

func seededSeriesLibrary(tb testing.TB, count, seasons, episodesPerSeason int) (*tv.Service, *dbtest.StatementCounter) {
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
		// Every third title is a movie, so series ids are not contiguous.
		if i%3 == 0 {
			if _, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', ?, 2020, 'now', 'now')", fmt.Sprintf("Movie %d", i)); err != nil {
				tb.Fatal(err)
			}
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO titles (media_type, tmdb_id, title, year, overview, created_at, updated_at) VALUES ('tv', ?, ?, 2021, ?, 'now', 'now')",
			5000+i, fmt.Sprintf("Series %04d", i), fmt.Sprintf("Synopsis of series %d.", i))
		if err != nil {
			tb.Fatal(err)
		}
		id, _ := res.LastInsertId()
		for sn := 1; sn <= seasons; sn++ {
			for ep := 1; ep <= episodesPerSeason; ep++ {
				status := "missing"
				if ep == 1 {
					status = "available"
				}
				if _, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 'now', 'now')",
					id, sn, ep, fmt.Sprintf("Episode %d", ep), status); err != nil {
					tb.Fatal(err)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	counter := dbtest.CountMainStatements(tb, dbm, mainPath)
	return tv.NewService(dbm), counter
}

func TestSeriesPageRunsTwoStatementsWhateverItsSize(t *testing.T) {
	svc, counter := seededSeriesLibrary(t, 60, 2, 4)
	ctx := context.Background()
	for _, summary := range []bool{false, true} {
		for _, limit := range []int{0, 1, 20} {
			counter.Reset()
			list, err := svc.ListSeriesPage(ctx, tv.ListOptions{Limit: limit, Summary: summary})
			if err != nil {
				t.Fatalf("summary=%v limit=%d: %v", summary, limit, err)
			}
			want := limit
			if limit == 0 {
				want = 60
			}
			if len(list) != want {
				t.Fatalf("summary=%v limit=%d: got %d series, want %d", summary, limit, len(list), want)
			}
			if got := counter.Count(); got != 2 {
				t.Fatalf("summary=%v limit=%d: %d statements, want 2: %q", summary, limit, got, counter.Statements())
			}
			for _, sr := range list {
				if summary {
					if len(sr.Episodes) != 0 || len(sr.Seasons) != 2 || sr.EpisodeCount != 8 || sr.AvailableCount != 2 {
						t.Fatalf("summary row %d = episodes %d, seasons %d, count %d, available %d", sr.ID, len(sr.Episodes), len(sr.Seasons), sr.EpisodeCount, sr.AvailableCount)
					}
					continue
				}
				if len(sr.Episodes) != 8 {
					t.Fatalf("series %d has %d episodes, want 8", sr.ID, len(sr.Episodes))
				}
				for i, ep := range sr.Episodes {
					if ep.TitleID != sr.ID || ep.SeasonNumber != i/4+1 || ep.EpisodeNumber != i%4+1 {
						t.Fatalf("series %d episode %d out of order: %+v", sr.ID, i, ep)
					}
				}
			}
		}
	}
}

func TestSeriesKeysetWalkVisitsEverySeriesOnce(t *testing.T) {
	svc, _ := seededSeriesLibrary(t, 47, 1, 2)
	ctx := context.Background()
	seen := map[int64]bool{}
	var beforeID int64
	for {
		page, err := svc.ListSeriesPage(ctx, tv.ListOptions{BeforeID: beforeID, Limit: 10, Summary: true, OmitOverview: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, sr := range page {
			if seen[sr.ID] {
				t.Fatalf("series %d returned twice", sr.ID)
			}
			if sr.Overview != "" {
				t.Fatalf("series %d kept its overview in a compact listing", sr.ID)
			}
			seen[sr.ID] = true
		}
		if len(page) < 10 {
			break
		}
		beforeID = page[len(page)-1].ID
	}
	total, err := svc.CountSeries(ctx, tv.ListOptions{})
	if err != nil || len(seen) != 47 || total != 47 {
		t.Fatalf("walk saw %d series, CountSeries = %d (%v); want 47", len(seen), total, err)
	}
}

func BenchmarkListSeriesPage(b *testing.B) {
	svc, _ := seededSeriesLibrary(b, 300, 5, 10)
	ctx := context.Background()
	for _, bc := range []struct {
		name string
		opts tv.ListOptions
	}{
		{"whole_library_with_episodes", tv.ListOptions{}},
		{"whole_library_summary", tv.ListOptions{Summary: true}},
		{"page_50_with_episodes", tv.ListOptions{Limit: 50}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := svc.ListSeriesPage(ctx, bc.opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestSeriesSearchScansTheSearchIndex(t *testing.T) {
	svc, counter := seededSeriesLibrary(t, 40, 1, 2)
	ctx := context.Background()
	counter.Reset()
	if hits, err := svc.ListSeriesPage(ctx, tv.ListOptions{Search: "series 003", Limit: 5, Summary: true}); err != nil || len(hits) != 5 {
		t.Fatalf("search page = %d series, %v; want 5", len(hits), err)
	}
	if n, err := svc.CountSeries(ctx, tv.ListOptions{Search: "series 003"}); err != nil || n != 10 {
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
	if _, err := svc.ListSeriesPage(ctx, tv.ListOptions{Limit: 5, Summary: true}); err != nil {
		t.Fatal(err)
	}
	if stmts := counter.Statements(); strings.Contains(stmts[0], "INDEXED BY") {
		t.Fatalf("plain page names an index: %s", stmts[0])
	}
}
