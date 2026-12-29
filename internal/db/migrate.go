package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/config"
)

//go:embed migrations/main/0001_baseline.sql
var mainSchema string

//go:embed migrations/activity/0001_baseline.sql
var activitySchema string

//go:embed migrations/cache/0001_baseline.sql
var cacheSchema string

//go:embed migrations/*/*.sql
var embeddedMigrationsFS embed.FS

// ErrMigrationChecksumMismatch is returned when an already-applied migration's embedded SQL
// no longer matches the SHA-256 checksum recorded in schema_migrations.
var ErrMigrationChecksumMismatch = errors.New("applied database migration checksum mismatch")

type embeddedMigration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

const createMigrationsLedgerSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	checksum TEXT NOT NULL,
	applied_at TEXT NOT NULL,
	app_version TEXT NOT NULL DEFAULT ''
);`

func loadEmbeddedMigrations(dir string) ([]embeddedMigration, error) {
	entries, err := fs.ReadDir(embeddedMigrationsFS, path.Join("migrations", dir))
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations/%s: %w", dir, err)
	}
	var out []embeddedMigration
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".sql") {
			continue
		}
		parts := strings.SplitN(ent.Name(), "_", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid migration filename %q", ent.Name())
		}
		ver, err := strconv.Atoi(parts[0])
		if err != nil || ver <= 0 {
			return nil, fmt.Errorf("invalid migration version in %q", ent.Name())
		}
		raw, err := embeddedMigrationsFS.ReadFile(path.Join("migrations", dir, ent.Name()))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		out = append(out, embeddedMigration{
			Version:  ver,
			Name:     strings.TrimSuffix(ent.Name(), ".sql"),
			SQL:      string(raw),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// runNumberedMigrations applies every unapplied embedded migration for dbKind ("main", "activity", "cache")
// inside the caller's transaction, verifying SHA-256 checksums for previously applied versions.
// On an already-current database this executes zero DDL statements.
func runNumberedMigrations(ctx context.Context, exec sqlExecer, dbKind string) (appliedCount int, err error) {
	migs, err := loadEmbeddedMigrations(dbKind)
	if err != nil {
		return 0, err
	}
	if _, err := exec.ExecContext(ctx, createMigrationsLedgerSQL); err != nil {
		return 0, fmt.Errorf("create schema_migrations: %w", err)
	}

	applied := map[int]string{}
	// QueryRow-only sqlExecer fallback is not needed when exec supports QueryContext; check cleanly.
	if q, ok := exec.(interface {
		QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	}); ok {
		rows, err := q.QueryContext(ctx, "SELECT version, checksum FROM schema_migrations")
		if err != nil {
			return 0, fmt.Errorf("read schema_migrations: %w", err)
		}
		for rows.Next() {
			var v int
			var csum string
			if err := rows.Scan(&v, &csum); err != nil {
				_ = rows.Close()
				return 0, err
			}
			applied[v] = csum
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, err
		}
		_ = rows.Close()
	}
	if len(migs) > 0 {
		maxKnown := migs[len(migs)-1].Version
		for v := range applied {
			if v > maxKnown {
				if dbKind == "main" {
					return 0, newerDatabaseError(v)
				}
				return 0, fmt.Errorf("%s database has newer migration %04d (this build supports up to %04d): %w",
					dbKind, v, maxKnown, ErrDatabaseNewer)
			}
		}
	}

	// Detect an existing pre-ledger database (has user tables, no schema_migrations rows yet) so
	// baseline upgrade runs the one-time legacy column/constraint bridge once and then records 0001.
	hasExistingTables := false
	if len(applied) == 0 {
		var tblCount int
		if err := exec.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'schema_migrations'",
		).Scan(&tblCount); err == nil && tblCount > 0 {
			hasExistingTables = true
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	pre0012Candidates := map[int64]string{}
	for _, mig := range migs {
		if prevChecksum, done := applied[mig.Version]; done {
			validAlias := dbKind == "main" && mig.Version == 12 &&
				prevChecksum == "1423ed52ec29c326d449d560396df41d412ec899ede6ff13355f908307c3c576"
			if prevChecksum != mig.Checksum && !validAlias {
				return appliedCount, fmt.Errorf("%w: %s migration %04d (%s) stored=%s current=%s",
					ErrMigrationChecksumMismatch, dbKind, mig.Version, mig.Name, prevChecksum, mig.Checksum)
			}
			continue
		}

		if dbKind == "main" && mig.Version == 12 {
			if q, ok := exec.(interface {
				QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
			}); ok {
				if drows, derr := q.QueryContext(ctx, "SELECT id, final_root_id FROM downloads WHERE final_path <> '' AND final_root_id <> ''"); derr == nil {
					for drows.Next() {
						var dlID int64
						var rid string
						if drows.Scan(&dlID, &rid) == nil && rid != "" {
							pre0012Candidates[dlID] = rid
						}
					}
					_ = drows.Close()
				}
			}
		}

		// Preserve historical download root ambiguity when upgrading multi-root databases across
		// migrations 0008/0009 without altering their embedded SQL or SHA-256 checksums: snapshot
		// pre-existing rows that lacked a persisted final_root_id, let the checksummed SQL run,
		// then clear any speculative multi-root guesses so later disk verification resolves safely.
		var multiRootAmbiguousDownloadIDs []int64
		if dbKind == "main" && (mig.Version == 8 || mig.Version == 9) {
			var rootCount int
			if err := exec.QueryRowContext(ctx, "SELECT COUNT(*) FROM library_roots").Scan(&rootCount); err != nil {
				return appliedCount, fmt.Errorf("count library_roots before migration %04d: %w", mig.Version, err)
			}
			if rootCount > 1 {
				q, ok := exec.(interface {
					QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
				})
				if !ok {
					return appliedCount, fmt.Errorf("migration %04d requires queryable executor for multi-root safety", mig.Version)
				}
				qSQL := "SELECT id FROM downloads WHERE final_path <> ''"
				if mig.Version == 9 {
					qSQL = "SELECT id FROM downloads WHERE final_path <> '' AND final_root_id = ''"
				}
				drows, derr := q.QueryContext(ctx, qSQL)
				if derr != nil {
					return appliedCount, fmt.Errorf("snapshot historical downloads before migration %04d: %w", mig.Version, derr)
				}
				for drows.Next() {
					var dlID int64
					if serr := drows.Scan(&dlID); serr != nil {
						_ = drows.Close()
						return appliedCount, fmt.Errorf("scan historical download id before migration %04d: %w", mig.Version, serr)
					}
					multiRootAmbiguousDownloadIDs = append(multiRootAmbiguousDownloadIDs, dlID)
				}
				if rerr := drows.Err(); rerr != nil {
					_ = drows.Close()
					return appliedCount, fmt.Errorf("iterate historical downloads before migration %04d: %w", mig.Version, rerr)
				}
				_ = drows.Close()
			}
		}

		if mig.Version == 1 && hasExistingTables {
			// Ensure pre-ledger tables have all columns before 0001_baseline creates indexes referencing them.
			if err := applyLegacySchemaBridge(ctx, exec, dbKind); err != nil {
				return appliedCount, err
			}
		}
		if _, err := exec.ExecContext(ctx, mig.SQL); err != nil {
			allowIdempotentCol := (hasExistingTables || (dbKind == "main" && mig.Version == 13)) &&
				strings.Contains(strings.ToLower(err.Error()), "duplicate column name")
			if !(allowIdempotentCol && execAddColumnIdempotent(ctx, exec, mig.SQL) == nil) {
				return appliedCount, fmt.Errorf("apply %s migration %04d (%s): %w", dbKind, mig.Version, mig.Name, err)
			}
		}
		for _, dlID := range multiRootAmbiguousDownloadIDs {
			if _, err := exec.ExecContext(ctx, "UPDATE downloads SET final_root_id = '' WHERE id = ?", dlID); err != nil {
				return appliedCount, fmt.Errorf("preserve ambiguous multi-root download #%d after migration %04d: %w", dlID, mig.Version, err)
			}
		}
		if dbKind == "main" && mig.Version == 13 && len(pre0012Candidates) > 0 {
			for dlID, prevRoot := range pre0012Candidates {
				if _, err := exec.ExecContext(ctx,
					"UPDATE downloads SET legacy_final_root_id = ? WHERE id = ? AND final_root_source = 'legacy_unverified' AND legacy_final_root_id = ''",
					prevRoot, dlID,
				); err != nil {
					return appliedCount, fmt.Errorf("retain legacy root candidate #%d after migration 0013: %w", dlID, err)
				}
			}
		}
		if mig.Version == 1 && hasExistingTables && dbKind == "main" {
			if err := migrateSchedulesTaskCheck(ctx, exec); err != nil {
				return appliedCount, fmt.Errorf("schedules task check migration: %w", err)
			}
			if err := migrateTranscodePresetCheck(ctx, exec); err != nil {
				return appliedCount, fmt.Errorf("transcode preset check migration: %w", err)
			}
		}
		if _, err := exec.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at, app_version) VALUES (?, ?, ?, ?, ?)",
			mig.Version, mig.Name, mig.Checksum, now, config.Version,
		); err != nil {
			return appliedCount, fmt.Errorf("record %s migration %04d: %w", dbKind, mig.Version, err)
		}
		appliedCount++
	}
	return appliedCount, nil
}

// execAddColumnIdempotent re-runs a migration's semicolon-delimited statements when rebuilding
// a missing schema_migrations ledger on an existing database, ignoring duplicate-column errors
// exclusively on ALTER TABLE ... ADD COLUMN statements.
func execAddColumnIdempotent(ctx context.Context, exec sqlExecer, sqlText string) error {
	for _, raw := range strings.Split(sqlText, ";") {
		var lines []string
		for _, ln := range strings.Split(raw, "\n") {
			t := strings.TrimSpace(ln)
			if t == "" || strings.HasPrefix(t, "--") {
				continue
			}
			lines = append(lines, ln)
		}
		stmt := strings.TrimSpace(strings.Join(lines, "\n"))
		if stmt == "" {
			continue
		}
		if _, err := exec.ExecContext(ctx, stmt); err != nil {
			up := strings.ToUpper(stmt)
			if strings.HasPrefix(up, "ALTER TABLE ") && strings.Contains(up, " ADD COLUMN ") &&
				strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
				continue
			}
			return err
		}
	}
	return nil
}
