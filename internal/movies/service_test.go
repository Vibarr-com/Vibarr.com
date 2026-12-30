package movies_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func TestMoviesPinnedMonitoredAndSlotManagement(t *testing.T) {
	dbm := openTestDB(t)
	mov := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	cl := cleanup.NewService(dbm)
	ctx := context.Background()

	m, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Interstellar",
		Year:  2014,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}

	// Pin title and verify ListMovies & ListSeries expose pinned/monitored.
	pat, err := cl.SetPinnedAt(ctx, m.ID, true, 1)
	if err != nil || pat == "" {
		t.Fatalf("SetPinnedAt: pat=%q err=%v", pat, err)
	}
	list, err := mov.ListMovies(ctx)
	if err != nil || len(list) != 1 || !list[0].Pinned || list[0].PinnedAt != pat {
		t.Fatalf("expected pinned movie with pinned_at=%q, got %+v err=%v", pat, list, err)
	}

	// Toggle monitored off then on.
	mt, err := mov.SetMonitored(ctx, m.ID, false)
	if err != nil || mt != "movie" {
		t.Fatalf("SetMonitored(false): mt=%q err=%v", mt, err)
	}
	got, _ := mov.GetMovie(ctx, m.ID)
	if got.Monitored {
		t.Fatal("expected movie monitored=false")
	}

	// Cannot delete last slot.
	if _, err := mov.DeleteSlot(ctx, m.ID, m.Slots[0].ID); !errors.Is(err, movies.ErrLastSlot) {
		t.Fatalf("expected ErrLastSlot, got %v", err)
	}

	// Duplicate slot label -> ErrDuplicateSlotLabel.
	if _, err := mov.AddSlot(ctx, m.ID, movies.SlotInput{Label: "1080p", Profile: "1080p-direct"}); !errors.Is(err, movies.ErrDuplicateSlotLabel) {
		t.Fatalf("expected ErrDuplicateSlotLabel, got %v", err)
	}

	// Add second slot then delete it cleanly.
	sl2, err := mov.AddSlot(ctx, m.ID, movies.SlotInput{Label: "4K DV", Profile: "2160p-dv-remux"})
	if err != nil {
		t.Fatalf("AddSlot: %v", err)
	}
	if _, err := mov.DeleteSlot(ctx, m.ID, sl2.ID); err != nil {
		t.Fatalf("DeleteSlot: %v", err)
	}
	if _, err := mov.DeleteSlot(ctx, m.ID, sl2.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows deleting already-removed slot, got %v", err)
	}

	// AddSlot rejects a TV title ID; ListSeries returns Monitored + Pinned.
	sr, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Andor", Year: 2022, InitialSeasons: 1, EpsPerSeason: 2})
	if err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	if _, err := mov.AddSlot(ctx, sr.ID, movies.SlotInput{Label: "4K"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows adding movie slot to TV title, got %v", err)
	}
	_ = cl.SetPinned(ctx, sr.ID, true, 1)
	if _, err := mov.SetMonitored(ctx, sr.ID, false); err != nil {
		t.Fatalf("SetMonitored on TV: %v", err)
	}
	sList, err := tvSvc.ListSeries(ctx)
	if err != nil || len(sList) != 1 || !sList[0].Pinned || sList[0].Monitored {
		t.Fatalf("expected TV series pinned=true monitored=false, got %+v err=%v", sList, err)
	}
}

func TestDeleteSlotRefusesActiveDownload(t *testing.T) {
	dbm := openTestDB(t)
	mov := movies.NewService(dbm)
	ctx := context.Background()

	m, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune",
		Year:  2021,
		Slots: []movies.SlotInput{
			{Label: "1080p", Profile: "1080p-direct"},
			{Label: "4K", Profile: "2160p-dv-remux"},
		},
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	slot2 := m.Slots[1].ID

	// Insert an active download referencing slot2.
	var dlID int64
	if err := dbm.Main.QueryRowContext(ctx,
		"INSERT INTO downloads (title_id, slot_id, release_title, protocol, state, created_at, updated_at) "+
			"VALUES (?, ?, 'Dune.2021.2160p', 'usenet', 'downloading', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id",
		m.ID, slot2,
	).Scan(&dlID); err != nil {
		t.Fatalf("insert active download: %v", err)
	}

	if _, err := mov.DeleteSlot(ctx, m.ID, slot2); !errors.Is(err, movies.ErrSlotBusy) {
		t.Fatalf("DeleteSlot with active download = %v, want ErrSlotBusy", err)
	}

	// Once the download finishes (terminal state), deleting the slot succeeds.
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE downloads SET state = 'imported' WHERE id = ?", dlID); err != nil {
		t.Fatalf("mark download imported: %v", err)
	}
	if _, err := mov.DeleteSlot(ctx, m.ID, slot2); err != nil {
		t.Fatalf("DeleteSlot after terminal download: %v", err)
	}
}

func TestImportMoviesBatchSanitizesSlotFields(t *testing.T) {
	dbm := openTestDB(t)
	mov := movies.NewService(dbm)
	ctx := context.Background()

	longLabel := "  4K\x00\x07 " + strings.Repeat("A", 200)
	longProfile := "  profile\x1b" + strings.Repeat("B", 120)
	longEdition := "  Director\x01Cut " + strings.Repeat("C", 120)

	ids, skipped, reasons, err := mov.ImportMoviesBatchIDs(ctx, []movies.AddMovieInput{{
		Title: "Arrival",
		Year:  2016,
		Slots: []movies.SlotInput{{
			Label:   longLabel,
			Profile: longProfile,
			Edition: longEdition,
		}},
	}})
	if err != nil || len(ids) != 1 || skipped != 0 {
		t.Fatalf("ImportMoviesBatchIDs: ids=%v skipped=%d reasons=%v err=%v", ids, skipped, reasons, err)
	}
	got, err := mov.GetMovie(ctx, ids[0])
	if err != nil || len(got.Slots) != 1 {
		t.Fatalf("GetMovie: %+v err=%v", got, err)
	}
	sl := got.Slots[0]
	if len(sl.Label) > 120 || strings.ContainsAny(sl.Label, "\x00\x07") {
		t.Fatalf("unsanitized label: len=%d %q", len(sl.Label), sl.Label)
	}
	if len(sl.Profile) > 80 || strings.Contains(sl.Profile, "\x1b") {
		t.Fatalf("unsanitized profile: len=%d %q", len(sl.Profile), sl.Profile)
	}
	if len(sl.Edition) > 80 || strings.Contains(sl.Edition, "\x01") {
		t.Fatalf("unsanitized edition: len=%d %q", len(sl.Edition), sl.Edition)
	}
}
