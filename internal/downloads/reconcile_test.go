package downloads

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestReconcileStaleActiveDownloadsHealsImportedTargetOnly(t *testing.T) {
	ctx := context.Background()
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	now := time.Now().UTC()
	p := mustAddProvider(t, svc, "Provider")
	clientID := p.ID

	oldTS := now.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	freshTS := now.Add(-30 * time.Second).Format(time.RFC3339Nano)

	var epAvailID, epMissingID, epLiveID, epFreshID int64
	var dlStaleID, dlMissingID, dlLiveID, dlFreshID int64
	err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
			VALUES ('tv', 501, 'Test Show', 2026, 1, ?, ?)`, oldTS, oldTS)
		if err != nil {
			return err
		}
		titleID, _ := res.LastInsertId()

		insertEp := func(epNum int, status, filePath string) (int64, error) {
			r, err := tx.ExecContext(ctx, `
				INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, created_at, updated_at)
				VALUES (?, 1, ?, ?, ?, ?, ?)`, titleID, epNum, status, filePath, oldTS, oldTS)
			if err != nil {
				return 0, err
			}
			return r.LastInsertId()
		}
		if epAvailID, err = insertEp(1, "available", "Test Show/Season 01/S01E01.mkv"); err != nil {
			return err
		}
		if epMissingID, err = insertEp(2, "missing", ""); err != nil {
			return err
		}
		if epLiveID, err = insertEp(3, "available", "Test Show/Season 01/S01E03.mkv"); err != nil {
			return err
		}
		if epFreshID, err = insertEp(4, "available", "Test Show/Season 01/S01E04.mkv"); err != nil {
			return err
		}

		insertDL := func(epID int64, extID, updatedAt string) (int64, error) {
			r, err := tx.ExecContext(ctx, `
				INSERT INTO downloads (title_id, episode_id, client_id, client_name, external_id, dispatched, release_title, protocol, state, progress_pct, created_at, updated_at)
				VALUES (?, ?, ?, 'Provider', ?, 1, 'Release', 'usenet', 'grabbed', 0, ?, ?)`,
				titleID, epID, clientID, extID, updatedAt, updatedAt)
			if err != nil {
				return 0, err
			}
			return r.LastInsertId()
		}
		if dlStaleID, err = insertDL(epAvailID, "vibarr_nzb_stale", oldTS); err != nil {
			return err
		}
		if dlMissingID, err = insertDL(epMissingID, "vibarr_nzb_missing", oldTS); err != nil {
			return err
		}
		if dlLiveID, err = insertDL(epLiveID, "vibarr_nzb_live", oldTS); err != nil {
			return err
		}
		if dlFreshID, err = insertDL(epFreshID, "vibarr_nzb_fresh", freshTS); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}

	// Poll error must short-circuit reconciliation completely.
	healed, err := svc.ReconcileStaleActiveDownloads(ctx, LiveView{Errors: []string{"transient error"}})
	if err != nil || healed != 0 {
		t.Fatalf("expected 0 healed on poll error, got healed=%d err=%v", healed, err)
	}

	// Clean live view containing only dlLiveID must heal only dlStaleID.
	healed, err = svc.ReconcileStaleActiveDownloads(ctx, LiveView{
		Items: []LiveQueueItem{{ClientID: clientID, ExternalID: "vibarr_nzb_live", State: "paused"}},
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if healed != 1 {
		t.Fatalf("expected 1 healed row, got %d", healed)
	}

	checkState := func(id int64, wantState, wantPath string) {
		t.Helper()
		var st, fp string
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT state, COALESCE(final_path, '') FROM downloads WHERE id = ?", id).Scan(&st, &fp); err != nil {
			t.Fatalf("query download %d: %v", id, err)
		}
		if st != wantState || fp != wantPath {
			t.Fatalf("download %d: got state=%q final_path=%q, want state=%q final_path=%q", id, st, fp, wantState, wantPath)
		}
	}
	checkState(dlStaleID, "imported", "Test Show/Season 01/S01E01.mkv")
	checkState(dlMissingID, "grabbed", "")
	checkState(dlLiveID, "grabbed", "")
	checkState(dlFreshID, "grabbed", "")
}

func TestReconcileStaleActiveDownloadsSetsFinalRootID(t *testing.T) {
	ctx := context.Background()
	dbm := openRoutingDB(t, t.TempDir())
	svc := newRoutingService(t, dbm)
	now := time.Now().UTC()
	p := mustAddProvider(t, svc, "Provider")
	clientID := p.ID
	oldTS := now.Add(-15 * time.Minute).Format(time.RFC3339Nano)

	const (
		mainRootID     = "11111111111111111111111111111111"
		epRootID       = "22222222222222222222222222222222"
		slotRootID     = "33333333333333333333333333333333"
		titleLocRootID = "44444444444444444444444444444444"
	)

	var dlEpRoot, dlSlotRoot, dlTitleLoc, dlMainRoot int64
	err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		roots := []struct {
			id, label, path string
			isMain          int
		}{
			{mainRootID, "Main", "/media/main", 1},
			{epRootID, "TV2", "/media/tv2", 0},
			{slotRootID, "Movies2", "/media/movies2", 0},
			{titleLocRootID, "TitleLoc", "/media/titleloc", 0},
		}
		for _, r := range roots {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO library_roots (id, label, path, media_kind, is_main, created_at, updated_at)
				 VALUES (?, ?, ?, 'any', ?, ?, ?)`,
				r.id, r.label, r.path, r.isMain, oldTS, oldTS); err != nil {
				return err
			}
		}

		// 1. TV episode with explicit episodes.root_id
		r1, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
			 VALUES ('tv', 601, 'Show Ep Root', 2026, 1, ?, ?)`, oldTS, oldTS)
		if err != nil {
			return err
		}
		t1, _ := r1.LastInsertId()
		er1, err := tx.ExecContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, root_id, created_at, updated_at)
			 VALUES (?, 1, 1, 'available', 'Show Ep Root/S01E01.mkv', ?, ?, ?)`, t1, epRootID, oldTS, oldTS)
		if err != nil {
			return err
		}
		ep1, _ := er1.LastInsertId()
		dr1, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (title_id, episode_id, client_id, client_name, external_id, dispatched, release_title, protocol, state, progress_pct, created_at, updated_at)
			 VALUES (?, ?, ?, 'Provider', 'vibarr_nzb_eproot', 1, 'Rel1', 'usenet', 'grabbed', 0, ?, ?)`,
			t1, ep1, clientID, oldTS, oldTS)
		if err != nil {
			return err
		}
		dlEpRoot, _ = dr1.LastInsertId()

		// 2. Movie slot with explicit slots.root_id
		r2, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
			 VALUES ('movie', 602, 'Movie Slot Root', 2026, 1, ?, ?)`, oldTS, oldTS)
		if err != nil {
			return err
		}
		t2, _ := r2.LastInsertId()
		sr2, err := tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, status, file_path, root_id, created_at, updated_at)
			 VALUES (?, '1080p', 'available', 'Movie Slot Root (2026)/Movie.mkv', ?, ?, ?)`, t2, slotRootID, oldTS, oldTS)
		if err != nil {
			return err
		}
		slot2, _ := sr2.LastInsertId()
		dr2, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (title_id, slot_id, client_id, client_name, external_id, dispatched, release_title, protocol, state, progress_pct, created_at, updated_at)
			 VALUES (?, ?, ?, 'Provider', 'vibarr_nzb_slotroot', 1, 'Rel2', 'usenet', 'grabbed', 0, ?, ?)`,
			t2, slot2, clientID, oldTS, oldTS)
		if err != nil {
			return err
		}
		dlSlotRoot, _ = dr2.LastInsertId()

		// 3. Episode with empty root_id falling back to title_locations.root_id
		r3, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
			 VALUES ('tv', 603, 'Show TitleLoc Root', 2026, 1, ?, ?)`, oldTS, oldTS)
		if err != nil {
			return err
		}
		t3, _ := r3.LastInsertId()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at)
			 VALUES (?, ?, 'Show TitleLoc Root', 'owner', ?, ?)`, t3, titleLocRootID, oldTS, oldTS); err != nil {
			return err
		}
		er3, err := tx.ExecContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, root_id, created_at, updated_at)
			 VALUES (?, 1, 1, 'available', 'Show TitleLoc Root/S01E01.mkv', NULL, ?, ?)`, t3, oldTS, oldTS)
		if err != nil {
			return err
		}
		ep3, _ := er3.LastInsertId()
		dr3, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (title_id, episode_id, client_id, client_name, external_id, dispatched, release_title, protocol, state, progress_pct, created_at, updated_at)
			 VALUES (?, ?, ?, 'Provider', 'vibarr_nzb_tlroot', 1, 'Rel3', 'usenet', 'grabbed', 0, ?, ?)`,
			t3, ep3, clientID, oldTS, oldTS)
		if err != nil {
			return err
		}
		dlTitleLoc, _ = dr3.LastInsertId()

		// 4. Episode with empty root_id and no title_locations falling back to main library root
		r4, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
			 VALUES ('tv', 604, 'Show Main Root', 2026, 1, ?, ?)`, oldTS, oldTS)
		if err != nil {
			return err
		}
		t4, _ := r4.LastInsertId()
		er4, err := tx.ExecContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, root_id, created_at, updated_at)
			 VALUES (?, 1, 1, 'available', 'Show Main Root/S01E01.mkv', NULL, ?, ?)`, t4, oldTS, oldTS)
		if err != nil {
			return err
		}
		ep4, _ := er4.LastInsertId()
		dr4, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (title_id, episode_id, client_id, client_name, external_id, dispatched, release_title, protocol, state, progress_pct, created_at, updated_at)
			 VALUES (?, ?, ?, 'Provider', 'vibarr_nzb_mainroot', 1, 'Rel4', 'usenet', 'grabbed', 0, ?, ?)`,
			t4, ep4, clientID, oldTS, oldTS)
		if err != nil {
			return err
		}
		dlMainRoot, _ = dr4.LastInsertId()
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	healed, err := svc.ReconcileStaleActiveDownloads(ctx, LiveView{})
	if err != nil {
		t.Fatalf("ReconcileStaleActiveDownloads: %v", err)
	}
	if healed != 4 {
		t.Fatalf("expected 4 healed rows, got %d", healed)
	}

	cases := []struct {
		name     string
		dlID     int64
		wantRoot string
	}{
		{"episode_root", dlEpRoot, epRootID},
		{"slot_root", dlSlotRoot, slotRootID},
		{"title_location_fallback", dlTitleLoc, titleLocRootID},
		{"main_root_fallback", dlMainRoot, mainRootID},
	}
	for _, tc := range cases {
		var gotRoot, gotSrc string
		if err := dbm.ReadMain().QueryRowContext(ctx,
			"SELECT final_root_id, final_root_source FROM downloads WHERE id = ?", tc.dlID,
		).Scan(&gotRoot, &gotSrc); err != nil {
			t.Fatalf("%s: query: %v", tc.name, err)
		}
		if gotRoot != tc.wantRoot || gotSrc != "reconcile" {
			t.Fatalf("%s: got final_root_id=%q final_root_source=%q, want %q and %q", tc.name, gotRoot, gotSrc, tc.wantRoot, "reconcile")
		}
		dl, err := svc.GetDownload(ctx, tc.dlID)
		if err != nil {
			t.Fatalf("%s: GetDownload: %v", tc.name, err)
		}
		if dl.RootID != tc.wantRoot || dl.RootUnresolved {
			t.Fatalf("%s: GetDownload got RootID=%q RootUnresolved=%v, want %q false", tc.name, dl.RootID, dl.RootUnresolved, tc.wantRoot)
		}
	}
}
