package movies_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
)

type fakeMovieMeta struct {
	hits       map[int64]*movies.MetaHit
	resolveID  int64
	resolveErr error
	lookupErr  error
	blockCh    chan struct{}
	startedCh  chan struct{}
}

func (f *fakeMovieMeta) LookupMovie(_ context.Context, id int64) (*movies.MetaHit, error) {
	if f.startedCh != nil {
		select {
		case f.startedCh <- struct{}{}:
		default:
		}
	}
	if f.blockCh != nil {
		<-f.blockCh
	}
	if f.lookupErr != nil {
		return nil, f.lookupErr
	}
	if h, ok := f.hits[id]; ok {
		return h, nil
	}
	return nil, movies.ErrNoTMDBMatch
}

func (f *fakeMovieMeta) ResolveMovie(_ context.Context, _ string, _ int) (int64, error) {
	if f.resolveErr != nil {
		return 0, f.resolveErr
	}
	if f.resolveID > 0 {
		return f.resolveID, nil
	}
	return 0, movies.ErrNoTMDBMatch
}

func TestSyncMetadataFillsBlankFieldsPreservesSlotsAndEnforcesSafety(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := movies.NewService(dbm)
	ctx := context.Background()

	m1, err := svc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune: Part Two",
		Year:  2024,
		Slots: []movies.SlotInput{{Label: "4K DV Remux", Profile: "2160p-dv-remux"}},
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	// Mark slot available with a real file_path and verify sync NEVER touches it!
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET status='available', file_path='Movies/Dune/Dune.mkv', file_size_bytes=50000 WHERE id=?", m1.Slots[0].ID)
		return err
	})

	src := &fakeMovieMeta{
		resolveID: 693134,
		hits: map[int64]*movies.MetaHit{
			693134: {
				TMDBID:    693134,
				Title:     "Dune: Part Two",
				Year:      2024,
				Overview:  "Paul Atreides unites with Chani and the Fremen.",
				PosterURL: "https://image.tmdb.org/t/p/w342/dune2.jpg",
			},
		},
	}

	rep, err := svc.SyncMetadata(ctx, src, m1.ID, 0)
	if err != nil {
		t.Fatalf("SyncMetadata: %v", err)
	}
	if rep.TMDBID != 693134 || rep.Matched != "search" || !rep.PosterUpdated || !rep.OverviewUpdated {
		t.Fatalf("unexpected SyncReport: %+v", rep)
	}

	got, _ := svc.GetMovie(ctx, m1.ID)
	if got.TMDBID != 693134 || got.PosterURL != "https://image.tmdb.org/t/p/w342/dune2.jpg" || got.Overview == "" {
		t.Fatalf("movie not hydrated: %+v", got)
	}
	if len(got.Slots) != 1 || got.Slots[0].Status != "available" || got.Slots[0].FilePath != "Movies/Dune/Dune.mkv" {
		t.Fatalf("slot altered by sync: %+v", got.Slots)
	}

	// Second movie claiming same TMDBID -> ErrTMDBConflict
	m2, _ := svc.AddMovie(ctx, movies.AddMovieInput{Title: "Other Movie", Year: 2024})
	if _, err := svc.SyncMetadata(ctx, src, m2.ID, 693134); !errors.Is(err, movies.ErrTMDBConflict) {
		t.Fatalf("expected ErrTMDBConflict, got %v", err)
	}

	// Concurrent call -> ErrSyncBusy
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	slow := &fakeMovieMeta{blockCh: block, startedCh: started, hits: src.hits}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = svc.SyncMetadata(ctx, slow, m1.ID, 0)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first sync did not start")
	}
	if _, err := svc.SyncMetadata(ctx, slow, m1.ID, 0); !errors.Is(err, movies.ErrSyncBusy) {
		t.Fatalf("expected ErrSyncBusy, got %v", err)
	}
	close(block)
	wg.Wait()
}

type fakeMovieCollectionMeta struct {
	fakeMovieMeta
	collections map[int64]*movies.CollectionMeta
	colErr      error
}

func (f *fakeMovieCollectionMeta) LookupMovieCollectionMeta(_ context.Context, id int64) (*movies.CollectionMeta, error) {
	if f.colErr != nil {
		return nil, f.colErr
	}
	return f.collections[id], nil
}

func TestSyncMetadataEnrichesCollectionAndDigitalReleaseDateOptionally(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := movies.NewService(dbm)
	ctx := context.Background()

	mv, err := svc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune: Part Two",
		Year:  2024,
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}

	src := &fakeMovieCollectionMeta{
		fakeMovieMeta: fakeMovieMeta{
			resolveID: 693134,
			hits: map[int64]*movies.MetaHit{
				693134: {
					TMDBID:    693134,
					Title:     "Dune: Part Two",
					Year:      2024,
					Overview:  "Paul Atreides unites with Chani and the Fremen.",
					PosterURL: "https://image.tmdb.org/t/p/w342/dune2.jpg",
				},
			},
		},
		collections: map[int64]*movies.CollectionMeta{
			693134: {
				CollectionID:       726871,
				CollectionName:     "Dune Collection",
				DigitalReleaseDate: "2024-04-16",
			},
		},
	}

	rep, err := svc.SyncMetadata(ctx, src, mv.ID, 0)
	if err != nil {
		t.Fatalf("SyncMetadata: %v", err)
	}
	if rep.CollectionID != 726871 || rep.CollectionName != "Dune Collection" || rep.DigitalReleaseDate != "2024-04-16" {
		t.Fatalf("unexpected collection report fields: %+v", rep)
	}

	var colID int64
	var colName, digDate string
	if err := dbm.Main.QueryRowContext(ctx,
		"SELECT collection_id, collection_name, digital_release_date FROM titles WHERE id = ?",
		mv.ID,
	).Scan(&colID, &colName, &digDate); err != nil {
		t.Fatalf("query titles: %v", err)
	}
	if colID != 726871 || colName != "Dune Collection" || digDate != "2024-04-16" {
		t.Fatalf("stored fields = (%d, %q, %q), want (726871, Dune Collection, 2024-04-16)", colID, colName, digDate)
	}
}
