package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestMultiRootUpgradePreservesHistoricalDownloadAmbiguity(t *testing.T) {
	ctx := context.Background()
	migs, err := loadEmbeddedMigrations("main")
	if err != nil {
		t.Fatalf("loadEmbeddedMigrations: %v", err)
	}

	buildAtVersion := func(t *testing.T, maxVer int) (mainPath, actPath string, raw *sql.DB) {
		t.Helper()
		dir := t.TempDir()
		mainPath = filepath.Join(dir, "vibarr.db")
		actPath = filepath.Join(dir, "activity.db")
		raw, err = sql.Open("sqlite", SQLiteFileURI(mainPath, false))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.ExecContext(ctx, createMigrationsLedgerSQL); err != nil {
			t.Fatal(err)
		}
		for _, m := range migs {
			if m.Version > maxVer {
				break
			}
			if _, err := raw.ExecContext(ctx, m.SQL); err != nil {
				t.Fatalf("apply %04d: %v", m.Version, err)
			}
			if _, err := raw.ExecContext(ctx,
				"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, '2026-01-01T00:00:00Z', '0.0.230')",
				m.Version, m.Name, m.Checksum,
			); err != nil {
				t.Fatal(err)
			}
		}
		return mainPath, actPath, raw
	}

	const (
		mainID = "11111111111111111111111111111111"
		nasID  = "22222222222222222222222222222222"
		ts     = "2026-01-01T00:00:00Z"
	)

	// Case 1: Upgrading from 0007 with TWO roots MUST keep both unlinked and title-assigned
	// historical downloads unresolved instead of guessing main or mutable title_locations.
	t.Run("from_0007_two_roots", func(t *testing.T) {
		mainPath, actPath, raw := buildAtVersion(t, 7)
		for _, q := range []string{
			`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES ('` + mainID + `', 'Main', '/media/main', 1, '` + ts + `', '` + ts + `')`,
			`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES ('` + nasID + `', 'NAS', '/media/nas', 0, '` + ts + `', '` + ts + `')`,
			`INSERT INTO titles (id, media_type, title, created_at, updated_at) VALUES (1, 'movie', 'No Evidence', '` + ts + `', '` + ts + `')`,
			`INSERT INTO titles (id, media_type, title, created_at, updated_at) VALUES (2, 'movie', 'Title On NAS', '` + ts + `', '` + ts + `')`,
			`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at) VALUES (2, '` + nasID + `', 'Movies/Title On NAS', 'owner', '` + ts + `', '` + ts + `')`,
			`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, created_at, updated_at) VALUES (10, 1, 'Rel.NoEvidence', 'usenet', 'imported', 'Movies/A.mkv', '` + ts + `', '` + ts + `')`,
			`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, created_at, updated_at) VALUES (11, 2, 'Rel.TitleNAS', 'usenet', 'imported', 'Movies/B.mkv', '` + ts + `', '` + ts + `')`,
		} {
			if _, err := raw.ExecContext(ctx, q); err != nil {
				t.Fatalf("seed %s: %v", q, err)
			}
		}
		_ = raw.Close()

		dbm, err := Open(mainPath, actPath)
		if err != nil {
			t.Fatalf("Open upgrade from 0007: %v", err)
		}
		defer dbm.Close()

		for _, id := range []int64{10, 11} {
			var got string
			if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = ?", id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != "" {
				t.Fatalf("from_0007 two-root download #%d final_root_id = %q, want empty (unresolved)", id, got)
			}
		}
	})

	// Case 2: Upgrading from 0008 with TWO roots and an empty final_root_id whose title is assigned
	// to NAS MUST stay unresolved (not overwritten by migration 0009's title_locations query),
	// while an already-recorded final_root_id MUST be preserved.
	t.Run("from_0008_two_roots", func(t *testing.T) {
		mainPath, actPath, raw := buildAtVersion(t, 8)
		for _, q := range []string{
			`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES ('` + mainID + `', 'Main', '/media/main', 1, '` + ts + `', '` + ts + `')`,
			`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES ('` + nasID + `', 'NAS', '/media/nas', 0, '` + ts + `', '` + ts + `')`,
			`INSERT INTO titles (id, media_type, title, created_at, updated_at) VALUES (2, 'movie', 'Title On NAS', '` + ts + `', '` + ts + `')`,
			`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at) VALUES (2, '` + nasID + `', 'Movies/Title On NAS', 'owner', '` + ts + `', '` + ts + `')`,
			`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, final_root_id, created_at, updated_at) VALUES (20, 2, 'Rel.Empty', 'usenet', 'imported', 'Movies/B.mkv', '', '` + ts + `', '` + ts + `')`,
			`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, final_root_id, created_at, updated_at) VALUES (21, 2, 'Rel.Explicit', 'usenet', 'imported', 'Movies/C.mkv', '` + nasID + `', '2026-01-05T00:00:00Z', '2026-01-05T00:00:00Z')`,
		} {
			if _, err := raw.ExecContext(ctx, q); err != nil {
				t.Fatalf("seed %s: %v", q, err)
			}
		}
		_ = raw.Close()

		dbm, err := Open(mainPath, actPath)
		if err != nil {
			t.Fatalf("Open upgrade from 0008: %v", err)
		}
		defer dbm.Close()

		var gotEmpty, gotExplicit, gotExplicitSrc string
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = 20").Scan(&gotEmpty); err != nil {
			t.Fatal(err)
		}
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id, final_root_source FROM downloads WHERE id = 21").Scan(&gotExplicit, &gotExplicitSrc); err != nil {
			t.Fatal(err)
		}
		if gotEmpty != "" {
			t.Fatalf("from_0008 empty historical download final_root_id = %q, want empty (unresolved)", gotEmpty)
		}
		if gotExplicit != nasID || gotExplicitSrc != "import" {
			t.Fatalf("from_0008 post-0008 explicit download = (%q, %q), want (%q, 'import')", gotExplicit, gotExplicitSrc, nasID)
		}
	})

	// Case 3: Upgrading from 0007 with a SINGLE root unambiguously resolves to main.
	t.Run("from_0007_single_root", func(t *testing.T) {
		mainPath, actPath, raw := buildAtVersion(t, 7)
		for _, q := range []string{
			`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES ('` + mainID + `', 'Main', '/media/main', 1, '` + ts + `', '` + ts + `')`,
			`INSERT INTO downloads (id, release_title, protocol, state, final_path, created_at, updated_at) VALUES (30, 'Rel.SingleRoot', 'usenet', 'imported', 'Movies/Single.mkv', '` + ts + `', '` + ts + `')`,
		} {
			if _, err := raw.ExecContext(ctx, q); err != nil {
				t.Fatalf("seed %s: %v", q, err)
			}
		}
		_ = raw.Close()

		dbm, err := Open(mainPath, actPath)
		if err != nil {
			t.Fatalf("Open single-root upgrade from 0007: %v", err)
		}
		defer dbm.Close()

		var got string
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = 30").Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != mainID {
			t.Fatalf("single-root upgrade final_root_id = %q, want mainID %q", got, mainID)
		}
	})
}

func TestStagedPrior0008SpeculativeUpgradeClearedBy0012(t *testing.T) {
	ctx := context.Background()
	migs, err := loadEmbeddedMigrations("main")
	if err != nil {
		t.Fatalf("loadEmbeddedMigrations: %v", err)
	}
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "vibarr.db")
	actPath := filepath.Join(dir, "activity.db")
	raw, err := sql.Open("sqlite", SQLiteFileURI(mainPath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, createMigrationsLedgerSQL); err != nil {
		t.Fatal(err)
	}
	// Apply 0001..0007 cleanly.
	for _, m := range migs {
		if m.Version > 7 {
			break
		}
		if _, err := raw.ExecContext(ctx, m.SQL); err != nil {
			t.Fatalf("apply %04d: %v", m.Version, err)
		}
		if _, err := raw.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, '2026-01-01T00:00:00Z', '0.0.230')",
			m.Version, m.Name, m.Checksum,
		); err != nil {
			t.Fatal(err)
		}
	}
	const (
		mainID = "11111111111111111111111111111111"
		nasID  = "22222222222222222222222222222222"
		ts     = "2026-01-01T00:00:00Z"
	)
	for _, q := range []string{
		`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES ('` + mainID + `', 'Main', '/media/main', 1, '` + ts + `', '` + ts + `')`,
		`INSERT INTO library_roots (id, label, path, is_main, created_at, updated_at) VALUES ('` + nasID + `', 'NAS', '/media/nas', 0, '` + ts + `', '` + ts + `')`,
		`INSERT INTO titles (id, media_type, title, created_at, updated_at) VALUES (1, 'movie', 'No Evidence', '` + ts + `', '` + ts + `')`,
		`INSERT INTO titles (id, media_type, title, created_at, updated_at) VALUES (2, 'movie', 'Title On NAS', '` + ts + `', '` + ts + `')`,
		`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at) VALUES (2, '` + nasID + `', 'Movies/Title On NAS', 'owner', '` + ts + `', '` + ts + `')`,
		`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, created_at, updated_at) VALUES (10, 1, 'Rel.SpecMain', 'usenet', 'imported', 'Movies/A.mkv', '` + ts + `', '` + ts + `')`,
		`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, created_at, updated_at) VALUES (11, 2, 'Rel.SpecNAS', 'usenet', 'imported', 'Movies/B.mkv', '` + ts + `', '` + ts + `')`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed %s: %v", q, err)
		}
	}
	// Simulate an earlier release (pre-safeguard) applying 0008 directly and recording it in schema_migrations!
	for _, m := range migs {
		if m.Version == 8 {
			if _, err := raw.ExecContext(ctx, m.SQL); err != nil {
				t.Fatalf("apply legacy 0008: %v", err)
			}
			if _, err := raw.ExecContext(ctx,
				"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, '2026-01-02T00:00:00Z', '0.0.238')",
				m.Version, m.Name, m.Checksum,
			); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	// Confirm old 0008 actually wrote the speculative Main and NAS assignments on disk.
	var pre10, pre11 string
	if err := raw.QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = 10").Scan(&pre10); err != nil || pre10 != mainID {
		t.Fatalf("pre-upgrade legacy 0008 #10 = %q (err=%v), want speculative mainID", pre10, err)
	}
	if err := raw.QueryRowContext(ctx, "SELECT final_root_id FROM downloads WHERE id = 11").Scan(&pre11); err != nil || pre11 != nasID {
		t.Fatalf("pre-upgrade legacy 0008 #11 = %q (err=%v), want speculative nasID", pre11, err)
	}
	_ = raw.Close()

	// Now open with current db.Open (applies 0009..0012): migration 0012 MUST clear both speculative
	// legacy guesses instead of trusting them in History!
	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open upgrade from legacy-0008 db: %v", err)
	}
	for _, id := range []int64{10, 11} {
		var rid, src string
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id, final_root_source FROM downloads WHERE id = ?", id).Scan(&rid, &src); err != nil {
			t.Fatal(err)
		}
		if rid != "" || src != "legacy_unverified" {
			t.Fatalf("post-0012 download #%d = (root=%q, source=%q), want ('', 'legacy_unverified')", id, rid, src)
		}
	}
	// Insert an authoritative importer-recorded download after 0012 and reopen: MUST stay preserved!
	if _, err := dbm.Main.ExecContext(ctx,
		`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, final_root_id, final_root_source, created_at, updated_at)
		 VALUES (12, 2, 'Rel.AuthoritativeImport', 'usenet', 'imported', 'Movies/C.mkv', ?, 'import', ?, ?)`,
		nasID, ts, ts,
	); err != nil {
		t.Fatal(err)
	}
	_ = dbm.Close()

	dbm2, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("reopen after authoritative import: %v", err)
	}
	defer dbm2.Close()
	var authRoot, authSrc string
	if err := dbm2.ReadMain().QueryRowContext(ctx, "SELECT final_root_id, final_root_source FROM downloads WHERE id = 12").Scan(&authRoot, &authSrc); err != nil {
		t.Fatal(err)
	}
	if authRoot != nasID || authSrc != "import" {
		t.Fatalf("authoritative import #12 = (root=%q, source=%q), want (%q, 'import')", authRoot, authSrc, nasID)
	}
}

func TestStaged0008Then0009PreservesIntermediateAuthoritativeImport(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.db")
	actPath := filepath.Join(dir, "activity.db")

	raw, err := sql.Open("sqlite", SQLiteFileURI(mainPath, false))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	migs, err := loadEmbeddedMigrations("main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, createMigrationsLedgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range migs {
		if m.Version > 7 {
			break
		}
		if _, err := raw.ExecContext(ctx, m.SQL); err != nil {
			t.Fatalf("apply %04d: %v", m.Version, err)
		}
		if _, err := raw.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, '2026-01-01T00:00:00Z', '0.0.237')",
			m.Version, m.Name, m.Checksum,
		); err != nil {
			t.Fatal(err)
		}
	}

	mainID := "11111111111111111111111111111111"
	nasID := "22222222222222222222222222222222"
	for _, stmt := range []string{
		`INSERT INTO library_roots (id, label, path, media_kind, is_main, created_at, updated_at) VALUES ('` + mainID + `', 'Main', '/m', 'any', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO library_roots (id, label, path, media_kind, is_main, created_at, updated_at) VALUES ('` + nasID + `', 'NAS', '/n', 'movie', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO titles (id, tmdb_id, media_type, title, year, monitored, created_at, updated_at) VALUES (1, 1001, 'movie', 'Pre0008', 2024, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO titles (id, tmdb_id, media_type, title, year, monitored, created_at, updated_at) VALUES (2, 1002, 'movie', 'MidImport', 2025, 1, '2026-01-02T12:00:00Z', '2026-01-02T12:00:00Z')`,
		`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, created_at, updated_at) VALUES (10, 1, 'Rel.Pre0008', 'usenet', 'imported', 'Movies/Pre.mkv', '2026-01-01T10:00:00Z', '2026-01-01T10:00:00Z')`,
	} {
		if _, err := raw.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed %s: %v", stmt, err)
		}
	}

	// Stage 1: Apply 0008 at 2026-01-02T00:00:00Z (v0.0.238).
	for _, m := range migs {
		if m.Version == 8 {
			if _, err := raw.ExecContext(ctx, m.SQL); err != nil {
				t.Fatalf("apply 0008: %v", err)
			}
			if _, err := raw.ExecContext(ctx,
				"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, '2026-01-02T00:00:00Z', '0.0.238')",
				m.Version, m.Name, m.Checksum,
			); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Stage 2: Explicit secondary-root importer write AND a blank-root row (whose title has a main title_location
	// so 0009 infers it to main) between 0008 and 0009 (v0.0.239).
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO titles (id, media_type, tmdb_id, title, year, created_at, updated_at)
		 VALUES (3, 'movie', 1003, 'Blank Inferred Movie', 2024, '2026-01-03T01:00:00Z', '2026-01-03T01:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at)
		 VALUES (3, ?, 'Movies/BlankInferred', 'default', '2026-01-03T01:00:00Z', '2026-01-03T01:00:00Z')`,
		mainID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO downloads (id, title_id, release_title, protocol, state, final_path, final_root_id, created_at, updated_at)
		 VALUES (11, 2, 'Rel.MidExplicitNAS', 'usenet', 'imported', 'Movies/Mid.mkv', ?, '2026-01-03T00:00:00Z', '2026-01-03T00:00:00Z'),
		        (12, 3, 'Rel.MidBlankInferred', 'usenet', 'imported', 'Movies/MidBlank.mkv', '', '2026-01-03T01:00:00Z', '2026-01-03T01:00:00Z')`,
		nasID,
	); err != nil {
		t.Fatal(err)
	}

	// Stage 3: Apply 0009 in a separate later release (at 2026-01-04T00:00:00Z, v0.0.240).
	for _, m := range migs {
		if m.Version == 9 {
			if _, err := raw.ExecContext(ctx, m.SQL); err != nil {
				t.Fatalf("apply 0009: %v", err)
			}
			if _, err := raw.ExecContext(ctx,
				"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, '2026-01-04T00:00:00Z', '0.0.240')",
				m.Version, m.Name, m.Checksum,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = raw.Close()

	// Stage 4: Upgrade to current schema (applies 0010..0012).
	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open staged upgrade: %v", err)
	}
	defer dbm.Close()

	// #10 (pre-0008 speculative) MUST be cleared from verified final_root_id while retaining candidate in legacy_final_root_id.
	var r10, s10, leg10 string
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id, final_root_source, legacy_final_root_id FROM downloads WHERE id = 10").Scan(&r10, &s10, &leg10); err != nil {
		t.Fatal(err)
	}
	if r10 != "" || s10 != "legacy_unverified" || leg10 != mainID {
		t.Fatalf("pre-0008 download #10 = (root=%q, src=%q, legacy=%q), want ('', 'legacy_unverified', %q)", r10, s10, leg10, mainID)
	}

	// #11 (between separately applied 0008 and 0009; indistinguishable in SQL from a 0009 title_locations backfill
	// to NAS) MUST stay conservatively cleared to 'legacy_unverified' while preserving its NAS candidate!
	var r11, s11, leg11 string
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id, final_root_source, legacy_final_root_id FROM downloads WHERE id = 11").Scan(&r11, &s11, &leg11); err != nil {
		t.Fatal(err)
	}
	if r11 != "" || s11 != "legacy_unverified" || leg11 != nasID {
		t.Fatalf("post-0008 pre-0009 NAS row #11 = (root=%q, src=%q, legacy=%q), want ('', 'legacy_unverified', %q)", r11, s11, leg11, nasID)
	}

	// #12 (post-0008 blank row speculatively backfilled to main by 0009) MUST be cleared to 'legacy_unverified'
	// while retaining its inferred main candidate in legacy_final_root_id!
	var r12, s12, leg12 string
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT final_root_id, final_root_source, legacy_final_root_id FROM downloads WHERE id = 12").Scan(&r12, &s12, &leg12); err != nil {
		t.Fatal(err)
	}
	if r12 != "" || s12 != "legacy_unverified" || leg12 != mainID {
		t.Fatalf("post-0008 0009-inferred row #12 = (root=%q, src=%q, legacy=%q), want ('', 'legacy_unverified', %q)", r12, s12, leg12, mainID)
	}
}

// TestFrozenV00243DatabaseUpgradesAndRestoresWithoutChecksumMismatch proves that an existing
// v0.0.243 database (with migration 0012 recorded under its frozen hardcoded SHA-256 checksum
// and PRAGMA user_version = 13) opens cleanly AND passes PrepareStagedRestoreSnapshot to current schema.
func TestFrozenV00243DatabaseUpgradesAndRestoresWithoutChecksumMismatch(t *testing.T) {
	const frozenV00243Migration0012SHA256 = "a4697885edea17d34d32103dcfbb96b0818c91f5af9aa1ed6d0ab5201fbb291d"
	ctx := context.Background()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "v0243_main.db")
	actPath := filepath.Join(dir, "v0243_act.db")

	raw, err := sql.Open("sqlite", SQLiteFileURI(mainPath, false))
	if err != nil {
		t.Fatal(err)
	}
	migs, err := loadEmbeddedMigrations("main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, createMigrationsLedgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range migs {
		if m.Version > 12 {
			break
		}
		if _, err := raw.ExecContext(ctx, m.SQL); err != nil {
			t.Fatalf("apply %04d: %v", m.Version, err)
		}
		recChecksum := m.Checksum
		if m.Version == 12 {
			recChecksum = frozenV00243Migration0012SHA256
			if m.Checksum != frozenV00243Migration0012SHA256 {
				t.Fatalf("embedded migration 0012 checksum drifted: got %s, want frozen v0.0.243 %s", m.Checksum, frozenV00243Migration0012SHA256)
			}
		}
		if _, err := raw.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, '2026-01-05T00:00:00Z', '0.0.243')",
			m.Version, m.Name, recChecksum,
		); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.ExecContext(ctx, "PRAGMA user_version = 13"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner243', 'hash', 'owner', '2026-01-05T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	// 1. Staged restore preparation on a copy of the frozen v0.0.243 snapshot MUST succeed!
	restoreCopy := filepath.Join(dir, "restore_copy.db")
	origBytes, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(restoreCopy, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareStagedRestoreSnapshot(ctx, restoreCopy); err != nil {
		t.Fatalf("PrepareStagedRestoreSnapshot on v0.0.243 snapshot failed: %v", err)
	}

	// 2. Direct live Open on the frozen v0.0.243 database MUST upgrade smoothly to MainSchemaVersion!
	dbm, err := Open(mainPath, actPath)
	if err != nil {
		t.Fatalf("Open frozen v0.0.243 database failed: %v", err)
	}
	defer dbm.Close()

	var uv int
	if err := dbm.ReadMain().QueryRowContext(ctx, "PRAGMA user_version").Scan(&uv); err != nil || uv != MainSchemaVersion {
		t.Fatalf("upgraded user_version = %d (err=%v), want %d", uv, err, MainSchemaVersion)
	}
	var colCount int
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_table_info('downloads') WHERE name = 'legacy_final_root_id'").Scan(&colCount); err != nil || colCount != 1 {
		t.Fatalf("expected legacy_final_root_id column after 0013 upgrade, got count=%d err=%v", colCount, err)
	}
}
