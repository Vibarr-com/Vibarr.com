package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	sqlite "modernc.org/sqlite"
)

// Manager owns vibarr.db (core state), activity.db (events/history), and cache.db (rebuildable external caches).
// Main is the single serialized writer pool (MaxOpenConns=1); MainRO is a bounded read-only pool
// (MaxOpenConns=2, query_only=1) so concurrent readers never block behind background writes in WAL mode.
type Manager struct {
	Main     *sql.DB
	MainRO   *sql.DB
	Activity *sql.DB
	Cache    *sql.DB

	mainPath     string
	activityPath string
	cachePath    string
	mainMu       sync.Mutex
	actMu        sync.Mutex
	cacheMu      sync.Mutex
	// roMu guards MainRO and roDraining. While a restore drains the read pool, ReadMain hands out Main,
	// whose single connection the restore holds, so new reads wait for the restored file.
	roMu       sync.RWMutex
	roDraining bool
	// Write telemetry (guarded by metricsMu) for operational observability.
	metricsMu          sync.Mutex
	mainWriteCount     int64
	mainWriteWaitMaxMs float64
	mainTxMaxMs        float64
	// snapshotMu serializes snapshots of the main database with each other and with RestoreMain.
	snapshotMu sync.Mutex
	vault      *SecretVault
	// rewrittenThisOpen is set when the main database file was fully rewritten during this
	// start, so a second maintenance step does not rewrite it again.
	rewrittenThisOpen bool

	// integrityRunMu lets one integrity check run at a time; integrityMu guards lastIntegrityPass,
	// the time both files last passed one (zero = never, or the last check found a problem).
	integrityRunMu    sync.Mutex
	integrityMu       sync.Mutex
	lastIntegrityPass time.Time
}

func cachePathFor(activityPath string) string {
	dir := filepath.Dir(activityPath)
	if strings.EqualFold(filepath.Base(activityPath), "cache.db") {
		return filepath.Join(dir, "ephemeral_cache.db")
	}
	return filepath.Join(dir, "cache.db")
}

func Open(mainPath, activityPath string) (*Manager, error) {
	return OpenWithBackupsDir(mainPath, activityPath, "")
}

// OpenWithBackupsDir opens the SQLite databases and writes a verified pre-upgrade snapshot into
// backupsDir before migrating an existing main database when backupsDir is non-empty.
func OpenWithBackupsDir(mainPath, activityPath, backupsDir string) (*Manager, error) {
	if err := os.MkdirAll(filepath.Dir(mainPath), 0o700); err != nil {
		return nil, err
	}

	vault, err := openSecretVault(mainPath)
	if err != nil {
		return nil, fmt.Errorf("open credential vault: %w", err)
	}

	mainDB, err := openSQLiteForUpgrade(mainPath, mainSchema, backupsDir)
	if err != nil {
		return nil, fmt.Errorf("open main db: %w", err)
	}

	actDB, err := openSQLite(activityPath, activitySchema)
	if err != nil {
		_ = mainDB.Close()
		return nil, fmt.Errorf("open activity db: %w", err)
	}

	cachePath := cachePathFor(activityPath)
	cacheDB, err := openSQLite(cachePath, cacheSchema)
	if err != nil {
		_ = actDB.Close()
		_ = mainDB.Close()
		return nil, fmt.Errorf("open cache db: %w", err)
	}

	mainRO, err := openSQLiteReadOnly(mainPath, 2)
	if err != nil {
		_ = cacheDB.Close()
		_ = actDB.Close()
		_ = mainDB.Close()
		return nil, fmt.Errorf("open main read pool: %w", err)
	}

	restrictDBFilePerms(mainPath)
	restrictDBFilePerms(activityPath)
	restrictDBFilePerms(cachePath)

	mgr := &Manager{
		Main:         mainDB,
		MainRO:       mainRO,
		Activity:     actDB,
		Cache:        cacheDB,
		mainPath:     mainPath,
		activityPath: activityPath,
		cachePath:    cachePath,
		vault:        vault,
	}
	if err := mgr.bindVaultKey(context.Background()); err != nil {
		_ = mgr.Close()
		return nil, fmt.Errorf("open credential vault: %w", err)
	}
	if err := mgr.migrateSecretsAtRest(context.Background()); err != nil {
		_ = mgr.Close()
		return nil, fmt.Errorf("migrate secrets at rest: %w", err)
	}
	mgr.migrateLegacyEPGToCache(context.Background())
	mgr.scrubFreedSpaceOnce(context.Background())
	return mgr, nil
}

const epgMovedToCacheMetaKey = "epg_moved_to_cache"

// migrateLegacyEPGToCache moves unexpired iptv_epg_programs rows from older vibarr.db files into
// cache.db, drops the legacy table from vibarr.db, and compacts vibarr.db once to reclaim space.
func (m *Manager) migrateLegacyEPGToCache(ctx context.Context) {
	if m == nil || m.Main == nil || m.Cache == nil {
		return
	}
	var done string
	if err := m.Main.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", epgMovedToCacheMetaKey).Scan(&done); err == nil {
		return
	}
	var hasLegacy int
	if err := m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'iptv_epg_programs'").Scan(&hasLegacy); err != nil {
		return
	}
	if hasLegacy == 0 {
		_ = m.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO schema_meta (key, value) VALUES (?, '1')", epgMovedToCacheMetaKey)
			return err
		})
		return
	}

	var existingCache int
	_ = m.Cache.QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_epg_programs").Scan(&existingCache)
	if existingCache == 0 {
		if err := m.copyLegacyEPGToCache(ctx); err != nil {
			// The old table stays so the next start can copy it again.
			slog.Warn("could not move the TV guide into cache.db; it will be tried again on the next start", "err", err)
			return
		}
	}

	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DROP TABLE IF EXISTS iptv_epg_programs"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO schema_meta (key, value) VALUES (?, '1')", epgMovedToCacheMetaKey)
		return err
	}); err != nil {
		return
	}

	// Reclaim the freed EPG pages immediately so vibarr.db and backups shrink on upgrade.
	m.mainMu.Lock()
	_, _ = m.Main.ExecContext(ctx, "PRAGMA auto_vacuum=INCREMENTAL")
	if _, err := m.Main.ExecContext(ctx, "VACUUM"); err == nil {
		m.rewrittenThisOpen = true
		_, _ = m.Main.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	}
	m.mainMu.Unlock()
}

// copyLegacyEPGToCache copies the unexpired guide rows in one cache.db transaction, so a copy that
// fails or is interrupted leaves no partial guide behind.
func (m *Manager) copyLegacyEPGToCache(ctx context.Context) error {
	cutoff := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	rows, err := m.Main.QueryContext(ctx,
		"SELECT source_id, channel_tvg_id, channel_name, title, subtitle, description, category, start_utc, end_utc FROM iptv_epg_programs WHERE end_utc >= ?",
		cutoff,
	)
	if err != nil {
		// An old table that cannot be read has nothing to copy.
		return nil
	}
	defer rows.Close()
	return m.WriteCache(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx,
			"INSERT INTO iptv_epg_programs (source_id, generation, channel_tvg_id, channel_name, title, subtitle, description, category, start_utc, end_utc) VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?, ?)")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for rows.Next() {
			var srcID int64
			var tvgID, chName, title, sub, desc, cat, st, endAt string
			if rows.Scan(&srcID, &tvgID, &chName, &title, &sub, &desc, &cat, &st, &endAt) != nil {
				continue
			}
			if _, err := stmt.ExecContext(ctx, srcID, tvgID, chName, title, sub, desc, cat, st, endAt); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

// freedSpaceScrubbedKey marks a database whose freed pages have been rewritten once.
const freedSpaceScrubbedKey = "freed_space_scrubbed"

// scrubFreedSpaceOnce rewrites the main database a single time so that plain-text secrets an
// earlier version left behind in freed space (rows since sealed, replaced or deleted) are gone
// from the file. From then on secure_delete keeps freed space zeroed as it is released. A failure
// (for example no free disk space for the rewrite) leaves the marker unset and is retried on the
// next start.
func (m *Manager) scrubFreedSpaceOnce(ctx context.Context) {
	var done string
	if err := m.Main.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", freedSpaceScrubbedKey).Scan(&done); err == nil {
		return
	}
	m.mainMu.Lock()
	defer m.mainMu.Unlock()
	// The credential migration rewrites the file itself when it seals values; once is enough.
	if !m.rewrittenThisOpen {
		_, _ = m.Main.ExecContext(ctx, "PRAGMA auto_vacuum=INCREMENTAL")
		if _, err := m.Main.ExecContext(ctx, "VACUUM"); err != nil {
			return
		}
		_, _ = m.Main.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	}
	_, _ = m.Main.ExecContext(ctx, "INSERT OR REPLACE INTO schema_meta (key, value) VALUES (?, '1')", freedSpaceScrubbedKey)
}

// ScrubFreedSpace runs the one-time rewrite of the main database after the server is up, so a large
// database does not keep the first start after an upgrade silent for minutes. It is skipped, and retried
// on a later start, when the disk holding the database has less than twice the file's size free.
func (m *Manager) ScrubFreedSpace(ctx context.Context, freeBytes func(string) (uint64, error)) {
	var done string
	if err := m.Main.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", freedSpaceScrubbedKey).Scan(&done); err == nil {
		return
	}
	if fi, err := os.Stat(m.mainPath); err == nil && freeBytes != nil {
		if free, ferr := freeBytes(filepath.Dir(m.mainPath)); ferr == nil && free < uint64(fi.Size())*2 {
			slog.Warn("not enough free disk space to compact the database; will try again on the next start",
				"database_bytes", fi.Size(), "free_bytes", free)
			return
		}
	}
	slog.Info("compacting the database once for this version; saving changes may be slow until it finishes")
	m.scrubFreedSpaceOnce(ctx)
	slog.Info("database compaction finished")
}

// restrictDBFile makes a database file owner-only before SQLite opens it. SQLite gives the -wal
// and -shm files it creates the mode of the database file, so they come out owner-only as well;
// sidecars left behind by an unclean stop are tightened too.
func restrictDBFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(name, 0o600)
	}
	return nil
}

// restrictDBFilePerms limits a SQLite database and its -wal/-shm sidecars to owner read/write
// (0600) where the OS supports it. SQLite creates the sidecars with the mode the database file
// had at that moment, so a database first created under a permissive umask leaves them readable
// by other local users until they are tightened here.
func restrictDBFilePerms(path string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Chmod(path+suffix, 0o600)
	}
}

func openSQLite(path, schema string) (*sql.DB, error) {
	return openSQLiteForUpgrade(path, schema, "")
}

// openSQLiteReadOnly opens a bounded read-only pool against an existing WAL database so concurrent
// readers never serialize behind long write transactions.
func openSQLiteReadOnly(path string, maxConns int) (*sql.DB, error) {
	if maxConns < 1 {
		maxConns = 2
	}
	dsn := SQLiteFileURI(path, true) + "&_pragma=busy_timeout(5000)&_pragma=query_only(1)" + memoryPragmaDSN()
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(maxConns)
	conn.SetMaxIdleConns(maxConns)
	return conn, nil
}

// ReadMain returns the bounded read-only connection pool for vibarr.db, falling back to Main if unavailable
// or while a restore is draining it.
func (m *Manager) ReadMain() *sql.DB {
	if m == nil {
		return nil
	}
	m.roMu.RLock()
	ro, draining := m.MainRO, m.roDraining
	m.roMu.RUnlock()
	if ro != nil && !draining {
		return ro
	}
	return m.Main
}

const readPoolDrainTimeout = 10 * time.Second

// ErrReadPoolBusy indicates in-flight read-only connections did not drain before a restore swap.
var ErrReadPoolBusy = errors.New("read pool did not drain in time")

// drainReadPool routes new reads to Main, waits (bounded) for in-flight read-pool queries to finish and
// drops its idle connections, so a restore never runs under a stale read snapshot. If active readers do
// not finish before readPoolDrainTimeout (or ctx cancellation), the pool is reopened and an error is returned.
func (m *Manager) drainReadPool(ctx context.Context) (func(), error) {
	m.roMu.Lock()
	m.roDraining = true
	ro := m.MainRO
	m.roMu.Unlock()
	reopen := func() {
		m.roMu.Lock()
		defer m.roMu.Unlock()
		if m.MainRO == nil && m.mainPath != "" {
			if pool, err := openSQLiteReadOnly(m.mainPath, 2); err == nil {
				m.MainRO = pool
			}
		}
		if m.MainRO != nil {
			m.MainRO.SetMaxIdleConns(2)
		}
		m.roDraining = false
	}
	if ro != nil {
		deadline := time.Now().Add(readPoolDrainTimeout)
		for ro.Stats().InUse > 0 && time.Now().Before(deadline) && ctx.Err() == nil {
			time.Sleep(5 * time.Millisecond)
		}
		if inUse := ro.Stats().InUse; inUse > 0 {
			reopen()
			if ctx.Err() != nil {
				return nil, fmt.Errorf("%w: canceled with %d active reader(s): %v", ErrReadPoolBusy, inUse, ctx.Err())
			}
			return nil, fmt.Errorf("%w: %d active reader(s) after %s", ErrReadPoolBusy, inUse, readPoolDrainTimeout)
		}
		ro.SetMaxIdleConns(0)
	}
	return reopen, nil
}

// openSQLiteForUpgrade is openSQLite for a server start: when the main database is about to be migrated
// to a higher schema version, a verified snapshot is written to preUpgradeBackupsDir first.
func openSQLiteForUpgrade(path, schema, preUpgradeBackupsDir string) (*sql.DB, error) {
	if err := restrictDBFile(path); err != nil {
		return nil, err
	}
	// Authoritative main state uses synchronous(FULL) for power-loss commit durability; disposable
	// activity and cache databases keep synchronous(NORMAL).
	syncMode := "NORMAL"
	if schema == mainSchema {
		syncMode = "FULL"
	}
	// Put per-connection PRAGMAs directly in the DSN so if database/sql ever recycles a connection,
	// foreign_keys, busy_timeout, synchronous, WAL, WAL size limit and the bounded memory caps stay active.
	dsn := SQLiteFileURI(path, false) + "?_pragma=journal_mode(WAL)&_pragma=synchronous(" + syncMode + ")&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_size_limit(67108864)&_pragma=secure_delete(1)" + memoryPragmaDSN() + "&_txlock=immediate"
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Single connection keeps serialized writes + PRAGMAs rock-solid across all OS/NAS setups
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)

	if _, err := conn.Exec("PRAGMA mmap_size = 0"); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("PRAGMA mmap_size = 0: %w", err)
	}
	if schema == mainSchema {
		if err := prepareMainUpgrade(context.Background(), conn, path, preUpgradeBackupsDir); err != nil {
			_ = conn.Close()
			return nil, err
		}
	} else if schema == activitySchema {
		if err := prepareActivityUpgrade(context.Background(), conn); err != nil {
			_ = conn.Close()
			return nil, err
		}
	} else if schema == cacheSchema {
		if err := prepareCacheUpgrade(context.Background(), conn); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	if err := applySchemaAtomically(context.Background(), conn, schema); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func schemaKind(schema string) string {
	switch schema {
	case mainSchema:
		return "main"
	case activitySchema:
		return "activity"
	case cacheSchema:
		return "cache"
	default:
		return ""
	}
}

// fkViolationKeys returns current foreign key violation counts keyed by table:fkid.
// Grouping by table and fkid handles WITHOUT ROWID tables where rowid is NULL.
func fkViolationKeys(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) (map[string]int, error) {
	rows, err := q.QueryContext(ctx, `SELECT "table", fkid, COUNT(*) FROM pragma_foreign_key_check GROUP BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var tbl string
		var fkid, cnt int
		if err := rows.Scan(&tbl, &fkid, &cnt); err != nil {
			return nil, err
		}
		out[fmt.Sprintf("%s:%d", tbl, fkid)] = cnt
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// runWithFKPaused runs body inside a transaction on a dedicated connection with PRAGMA foreign_keys
// disabled, then verifies before commit that no new foreign key violations were introduced.
func runWithFKPaused(ctx context.Context, conn *sql.DB, body func(*sql.Tx) error) error {
	c, err := conn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire schema migration conn: %w", err)
	}
	defer c.Close()
	return runWithFKPausedOnConn(ctx, c, body)
}

func runWithFKPausedOnConn(ctx context.Context, c *sql.Conn, body func(*sql.Tx) error) error {
	if _, err := c.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return fmt.Errorf("pause foreign keys: %w", err)
	}
	defer func() {
		_, _ = c.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
	}()
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	baseline, err := fkViolationKeys(ctx, tx)
	if err != nil {
		return fmt.Errorf("check baseline foreign keys: %w", err)
	}
	if err := body(tx); err != nil {
		return err
	}
	after, err := fkViolationKeys(ctx, tx)
	if err != nil {
		return fmt.Errorf("verify foreign keys: %w", err)
	}
	var added []string
	totalAdded := 0
	for k, cnt := range after {
		if delta := cnt - baseline[k]; delta > 0 {
			totalAdded += delta
			added = append(added, fmt.Sprintf("%s (+%d)", k, delta))
		}
	}
	if totalAdded > 0 {
		sort.Strings(added)
		if len(added) > 5 {
			added = append(added[:5], fmt.Sprintf("... (+%d more)", len(added)-5))
		}
		return fmt.Errorf("foreign key check failed (%d new violation(s): %s)", totalAdded, strings.Join(added, ", "))
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration: %w", err)
	}
	if _, err := c.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return fmt.Errorf("restore foreign keys: %w", err)
	}
	return nil
}

func targetSchemaVersionForKind(kind string) int {
	switch kind {
	case "main":
		return MainSchemaVersion
	case "activity":
		return ActivitySchemaVersion
	case "cache":
		return CacheSchemaVersion
	default:
		return 0
	}
}

// trySchemaFastPath verifies an already-current database without pausing foreign keys or running
// full-table foreign_key_check scans. Returns (true, nil) when the schema is already up to date.
func trySchemaFastPath(ctx context.Context, conn *sql.DB, kind string) (bool, error) {
	stored, err := readUserVersion(ctx, conn)
	if err != nil {
		return false, err
	}
	if stored != targetSchemaVersionForKind(kind) {
		return false, nil
	}
	migs, err := loadEmbeddedMigrations(kind)
	if err != nil {
		return false, err
	}
	if len(migs) == 0 {
		return false, nil
	}
	rows, err := conn.QueryContext(ctx, "SELECT version, checksum FROM schema_migrations")
	if err != nil {
		if isMissingSchemaErr(err) {
			return false, nil
		}
		return false, fmt.Errorf("read schema_migrations: %w", err)
	}
	applied := map[int]string{}
	maxApplied := 0
	for rows.Next() {
		var v int
		var csum string
		if err := rows.Scan(&v, &csum); err != nil {
			_ = rows.Close()
			return false, err
		}
		applied[v] = csum
		if v > maxApplied {
			maxApplied = v
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	_ = rows.Close()

	maxKnown := migs[len(migs)-1].Version
	if maxApplied > maxKnown {
		readable, rerr := newerLedgerReadable(ctx, conn, maxApplied, maxKnown)
		if rerr != nil {
			return false, fmt.Errorf("read %s schema_compat min_reader: %w", kind, rerr)
		}
		if !readable {
			if kind == "main" {
				return false, newerMainMigrationError(maxApplied, maxKnown)
			}
			return false, fmt.Errorf("%s database has newer migration %04d (this build supports up to %04d): %w",
				kind, maxApplied, maxKnown, ErrDatabaseNewer)
		}
	}
	for _, mig := range migs {
		prevChecksum, done := applied[mig.Version]
		if !done {
			return false, nil
		}
		validAlias := kind == "main" && mig.Version == 12 &&
			prevChecksum == "1423ed52ec29c326d449d560396df41d412ec899ede6ff13355f908307c3c576"
		if prevChecksum != mig.Checksum && !validAlias {
			return false, fmt.Errorf("%w: %s migration %04d (%s) stored=%s current=%s",
				ErrMigrationChecksumMismatch, kind, mig.Version, mig.Name, prevChecksum, mig.Checksum)
		}
	}
	var minReader int
	if err := conn.QueryRowContext(ctx, "SELECT value FROM schema_compat WHERE key = 'min_reader'").Scan(&minReader); err != nil {
		if errors.Is(err, sql.ErrNoRows) || isMissingSchemaErr(err) {
			return false, nil
		}
		return false, fmt.Errorf("read %s schema_compat min_reader: %w", kind, err)
	}
	if _, err := conn.ExecContext(ctx,
		"INSERT OR REPLACE INTO schema_compat (key, value) VALUES ('last_writer', ?)",
		maxKnown,
	); err != nil {
		return false, fmt.Errorf("update %s schema_compat last_writer: %w", kind, err)
	}
	return true, nil
}

// applySchemaAtomically runs numbered migrations and the user_version stamp inside one IMMEDIATE
// transaction so an error or power loss mid-upgrade leaves zero half-migrated state.
// foreign_keys is paused on a dedicated connection around the transaction so table-rebuild
// migrations (DROP + RENAME) succeed cleanly, and PRAGMA foreign_key_check verifies integrity
// before commit.
func applySchemaAtomically(ctx context.Context, conn *sql.DB, schema string) error {
	if kind := schemaKind(schema); kind != "" {
		if ok, err := trySchemaFastPath(ctx, conn, kind); err != nil {
			return fmt.Errorf("init schema: %w", err)
		} else if ok {
			return nil
		}
	}
	return runWithFKPaused(ctx, conn, func(tx *sql.Tx) error {
		kind := schemaKind(schema)
		if kind != "" {
			if _, err := runNumberedMigrations(ctx, tx, kind); err != nil {
				return fmt.Errorf("init schema: %w", err)
			}
		} else {
			if err := applyMainSchema(ctx, tx, schema); err != nil {
				return fmt.Errorf("init schema: %w", err)
			}
		}
		if schema == mainSchema {
			if err := stampMainSchemaVersion(ctx, tx); err != nil {
				return err
			}
		} else if schema == activitySchema {
			if err := stampActivitySchemaVersion(ctx, tx); err != nil {
				return err
			}
		} else if schema == cacheSchema {
			if err := stampCacheSchemaVersion(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	})
}

// Bounded SQLite memory for 24/7 servers: each connection's page cache is capped at 16 MiB, memory-mapped
// I/O stays off (mmap_size 0 is the tightest bound and keeps NAS / network filesystems safe), temp B-trees
// spill to disk instead of RAM, and the WAL auto-checkpoints every 1000 pages so it never grows unbounded.
const (
	SQLiteCacheSizeKiB        = -16000 // negative = KiB, so about 16 MiB per connection
	SQLiteMmapSize            = 0
	SQLiteWALAutoCheckpoint   = 1000
	SQLiteTempStore           = "FILE"
	sqliteTempStoreFileNumber = 1
)

func memoryPragmaDSN() string {
	return fmt.Sprintf("&_pragma=cache_size(%d)&_pragma=mmap_size(%d)&_pragma=wal_autocheckpoint(%d)&_pragma=temp_store(%s)",
		SQLiteCacheSizeKiB, SQLiteMmapSize, SQLiteWALAutoCheckpoint, SQLiteTempStore)
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func applyMainSchema(ctx context.Context, exec sqlExecer, schema string) error {
	if kind := schemaKind(schema); kind != "" {
		_, err := runNumberedMigrations(ctx, exec, kind)
		return err
	}
	_, err := exec.ExecContext(ctx, schema)
	return err
}

// applyLegacySchemaBridge upgrades pre-ledger databases (created before schema_migrations existed)
// once so every subsequent startup runs exclusively through immutable numbered migrations.
func applyLegacySchemaBridge(ctx context.Context, exec sqlExecer, dbKind string) error {
	if dbKind == "main" {
		migrations := []string{
			"ALTER TABLE users ADD COLUMN recovery_key_hash TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE users ADD COLUMN weekly_quota INTEGER NOT NULL DEFAULT 5",
			"ALTER TABLE users ADD COLUMN auto_approve INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE users ADD COLUMN max_rating TEXT NOT NULL DEFAULT 'PG'",
			"ALTER TABLE users ADD COLUMN disabled INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE users ADD COLUMN email TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE requests ADD COLUMN user_id INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE episodes ADD COLUMN file_size_bytes INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE episodes ADD COLUMN last_searched_at TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE slots ADD COLUMN last_searched_at TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE titles ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE titles ADD COLUMN pinned_at TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE titles ADD COLUMN pinned_by INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE webhooks ADD COLUMN last_status INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE webhooks ADD COLUMN last_error TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE webhooks ADD COLUMN last_sent_at TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE downloads ADD COLUMN episode_id INTEGER REFERENCES episodes(id) ON DELETE SET NULL",
			"ALTER TABLE downloads ADD COLUMN client_name TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE downloads ADD COLUMN dispatched INTEGER NOT NULL DEFAULT 0",
			"CREATE INDEX IF NOT EXISTS idx_downloads_slot ON downloads(slot_id, state)",
			"CREATE INDEX IF NOT EXISTS idx_downloads_episode ON downloads(episode_id, state)",
			"CREATE INDEX IF NOT EXISTS idx_episodes_air_date ON episodes(air_date)",
			"ALTER TABLE episodes ADD COLUMN meta_locked INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE episodes ADD COLUMN overview TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE titles ADD COLUMN meta_synced_at TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE titles ADD COLUMN profile TEXT NOT NULL DEFAULT 'any'",
			"ALTER TABLE iptv_channels ADD COLUMN is_favorite INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE iptv_channels ADD COLUMN missing_since TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE iptv_channels ADD COLUMN guide_shift_minutes INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE iptv_epg_sources ADD COLUMN time_offset_minutes INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE downloads ADD COLUMN size_bytes INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE downloads ADD COLUMN local_fault INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE indexers ADD COLUMN auto_hunt INTEGER NOT NULL DEFAULT 1",
			"ALTER TABLE episodes ADD COLUMN measured_quality TEXT NOT NULL DEFAULT ''",
			"CREATE INDEX IF NOT EXISTS idx_titles_media_tmdb_lookup ON titles(media_type, tmdb_id) WHERE tmdb_id IS NOT NULL",
			"CREATE INDEX IF NOT EXISTS idx_titles_media_tvdb ON titles(media_type, tvdb_id) WHERE tvdb_id IS NOT NULL",
			"CREATE INDEX IF NOT EXISTS idx_titles_media_id ON titles(media_type, id DESC)",
			"CREATE INDEX IF NOT EXISTS idx_titles_media_year ON titles(media_type, year)",
			"CREATE INDEX IF NOT EXISTS idx_slots_file_path ON slots(file_path)",
			"CREATE INDEX IF NOT EXISTS idx_episodes_file_path ON episodes(file_path)",
			"CREATE INDEX IF NOT EXISTS idx_downloads_client_ext ON downloads(client_id, lower(external_id))",
			"CREATE INDEX IF NOT EXISTS idx_downloads_state ON downloads(state)",
			"CREATE INDEX IF NOT EXISTS idx_downloads_title_state ON downloads(title_id, state)",
			"CREATE INDEX IF NOT EXISTS idx_requests_media_tmdb_status ON requests(media_type, tmdb_id, status)",
			"CREATE INDEX IF NOT EXISTS idx_requests_user_created ON requests(user_id, created_at)",
			"CREATE INDEX IF NOT EXISTS idx_downloads_release_key ON downloads(lower(trim(release_title)))",
			"CREATE INDEX IF NOT EXISTS idx_release_blocklist_title ON release_blocklist(lower(release_title))",
			"ALTER TABLE download_clients ADD COLUMN priority INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE download_clients ADD COLUMN weight INTEGER NOT NULL DEFAULT 1",
			"ALTER TABLE download_clients ADD COLUMN provider_role TEXT NOT NULL DEFAULT 'primary'",
			"ALTER TABLE download_clients ADD COLUMN route_credit INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE download_clients ADD COLUMN max_active INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE download_clients ADD COLUMN min_size_gb INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE download_clients ADD COLUMN max_size_gb INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE jobs ADD COLUMN lease_token TEXT NOT NULL DEFAULT ''",
		}
		for _, q := range migrations {
			if _, err := exec.ExecContext(ctx, q); err != nil {
				low := strings.ToLower(err.Error())
				if strings.Contains(low, "duplicate column name") || strings.Contains(low, "no such table") {
					continue
				}
				return fmt.Errorf("migrate %q: %w", q, err)
			}
		}
	} else if dbKind == "activity" {
		if _, err := exec.ExecContext(ctx, "ALTER TABLE events ADD COLUMN level TEXT NOT NULL DEFAULT 'info'"); err != nil {
			low := strings.ToLower(err.Error())
			if !strings.Contains(low, "duplicate column name") && !strings.Contains(low, "no such table") {
				return fmt.Errorf("migrate activity level column: %w", err)
			}
		}
		if _, err := exec.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_events_level_id ON events(level, id)"); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return fmt.Errorf("migrate activity level index: %w", err)
		}
		if _, err := exec.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_events_type_level_ts ON events(type, level, ts)"); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return fmt.Errorf("migrate activity type-level-ts index: %w", err)
		}
		if _, err := exec.ExecContext(ctx, "UPDATE events SET level='error' WHERE level='info' AND (type LIKE '%failed%' OR type LIKE '%.error')"); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return fmt.Errorf("backfill activity error levels: %w", err)
		}
		if _, err := exec.ExecContext(ctx, "UPDATE events SET level='warn' WHERE level='info' AND (type LIKE '%brake%' OR type LIKE '%cancelled%' OR type LIKE '%strike%' OR type LIKE '%denied%' OR type LIKE '%blocked%')"); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return fmt.Errorf("backfill activity warn levels: %w", err)
		}
	}
	return nil
}

// migrateSchedulesTaskCheck idempotently rebuilds the schedules table when an older DB's
// CHECK constraint does not yet include 'missing_hunt'. Safe with foreign_keys=ON because
// no table references schedules.
func migrateSchedulesTaskCheck(ctx context.Context, exec sqlExecer) error {
	var ddl string
	if err := exec.QueryRowContext(ctx, "SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'table' AND name = 'schedules'").Scan(&ddl); err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if ddl == "" || strings.Contains(ddl, "'missing_hunt'") {
		return nil
	}
	stmts := []string{
		"SAVEPOINT sp_schedules_task_check",
		`CREATE TABLE schedules_new (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task TEXT NOT NULL UNIQUE CHECK (task IN ('disk_sweep','swaparr_sweep','verified_backup','smart_cleanup','creator_sync','missing_hunt')),
			enabled INTEGER NOT NULL DEFAULT 1,
			preset TEXT NOT NULL CHECK (preset IN ('every_5m','every_15m','every_30m','hourly','every_6h','daily','weekly')),
			at_hour INTEGER NOT NULL DEFAULT 3 CHECK (at_hour BETWEEN 0 AND 23),
			at_minute INTEGER NOT NULL DEFAULT 30 CHECK (at_minute BETWEEN 0 AND 59),
			weekday INTEGER NOT NULL DEFAULT 0 CHECK (weekday BETWEEN 0 AND 6),
			payload_json TEXT NOT NULL DEFAULT '{}',
			last_run_at TEXT NOT NULL DEFAULT '',
			last_status TEXT NOT NULL DEFAULT 'never',
			last_error TEXT NOT NULL DEFAULT '',
			last_summary TEXT NOT NULL DEFAULT '',
			last_duration_ms INTEGER NOT NULL DEFAULT 0,
			next_run_at TEXT NOT NULL,
			running_until TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		"INSERT INTO schedules_new SELECT id, task, enabled, preset, at_hour, at_minute, weekday, payload_json, last_run_at, last_status, last_error, last_summary, last_duration_ms, next_run_at, running_until, created_at, updated_at FROM schedules",
		"DROP TABLE schedules",
		"ALTER TABLE schedules_new RENAME TO schedules",
		"CREATE INDEX IF NOT EXISTS idx_schedules_due ON schedules(enabled, next_run_at)",
		"RELEASE SAVEPOINT sp_schedules_task_check",
	}
	for _, q := range stmts {
		if _, err := exec.ExecContext(ctx, q); err != nil {
			_, _ = exec.ExecContext(ctx, "ROLLBACK TO SAVEPOINT sp_schedules_task_check")
			_, _ = exec.ExecContext(ctx, "RELEASE SAVEPOINT sp_schedules_task_check")
			return err
		}
	}
	return nil
}

// migrateTranscodePresetCheck idempotently rebuilds transcode_jobs when an older DB still restricts
// preset_id to a fixed list, which rejected the AV1 preset and every custom conversion profile.
// Preset validity is enforced when a job is created. Safe with foreign_keys=ON because no table
// references transcode_jobs.
func migrateTranscodePresetCheck(ctx context.Context, exec sqlExecer) error {
	var ddl string
	if err := exec.QueryRowContext(ctx, "SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'table' AND name = 'transcode_jobs'").Scan(&ddl); err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if !strings.Contains(ddl, "preset_id IN") {
		return nil
	}
	const cols = "id, job_id, rel_path, output_rel_path, preset_id, hw_request, encoder_used, options_json, replace_original, state, progress_pct, fps, speed, eta_s, size_before_bytes, size_after_bytes, error, requested_by, started_at, finished_at, created_at, updated_at"
	stmts := []string{
		"SAVEPOINT sp_transcode_preset_check",
		`CREATE TABLE transcode_jobs_new (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			job_id INTEGER NOT NULL DEFAULT 0,
			rel_path TEXT NOT NULL,
			output_rel_path TEXT NOT NULL DEFAULT '',
			preset_id TEXT NOT NULL,
			hw_request TEXT NOT NULL DEFAULT 'auto' CHECK (hw_request IN ('auto','software','videotoolbox','nvenc','qsv','vaapi')),
			encoder_used TEXT NOT NULL DEFAULT '',
			options_json TEXT NOT NULL DEFAULT '{}',
			replace_original INTEGER NOT NULL DEFAULT 0 CHECK (replace_original IN (0,1)),
			state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','completed','failed','cancelled')),
			progress_pct REAL NOT NULL DEFAULT 0,
			fps REAL NOT NULL DEFAULT 0,
			speed REAL NOT NULL DEFAULT 0,
			eta_s INTEGER NOT NULL DEFAULT 0,
			size_before_bytes INTEGER NOT NULL DEFAULT 0,
			size_after_bytes INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT '',
			requested_by INTEGER NOT NULL DEFAULT 0,
			started_at TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		"INSERT INTO transcode_jobs_new (" + cols + ") SELECT " + cols + " FROM transcode_jobs",
		"DROP TABLE transcode_jobs",
		"ALTER TABLE transcode_jobs_new RENAME TO transcode_jobs",
		"CREATE INDEX IF NOT EXISTS idx_transcode_jobs_state ON transcode_jobs(state, created_at)",
		"CREATE UNIQUE INDEX IF NOT EXISTS ux_transcode_active_path ON transcode_jobs(rel_path) WHERE state IN ('queued','running')",
		"RELEASE SAVEPOINT sp_transcode_preset_check",
	}
	for _, q := range stmts {
		if _, err := exec.ExecContext(ctx, q); err != nil {
			_, _ = exec.ExecContext(ctx, "ROLLBACK TO SAVEPOINT sp_transcode_preset_check")
			_, _ = exec.ExecContext(ctx, "RELEASE SAVEPOINT sp_transcode_preset_check")
			return err
		}
	}
	return nil
}

// SQLiteFileURI builds a safe SQLite URI filename (escaping %, ?, #) compatible with Unix & Windows.
func SQLiteFileURI(path string, readOnly bool) string {
	slashed := filepath.ToSlash(path)
	slashed = strings.ReplaceAll(slashed, "%", "%25")
	slashed = strings.ReplaceAll(slashed, "?", "%3F")
	slashed = strings.ReplaceAll(slashed, "#", "%23")
	if readOnly {
		return "file:" + slashed + "?mode=ro&_pragma=trusted_schema(0)"
	}
	return "file:" + slashed
}

// MainPageSize returns the active SQLite page_size of the live Main database.
func (m *Manager) MainPageSize(ctx context.Context) (int, error) {
	var ps int
	if err := m.Main.QueryRowContext(ctx, "PRAGMA page_size").Scan(&ps); err != nil {
		return 0, err
	}
	return ps, nil
}

// RestoreMain atomically replaces the live Main SQLite database in place using SQLite's
// Online Backup API on the single pool connection. No file rename or pointer swap occurs,
// keeping concurrent readers race-free and avoiding Windows file-locking conflicts.
func (m *Manager) RestoreMain(ctx context.Context, srcPath string) error {
	if v, err := backupSchemaVersion(ctx, srcPath); err != nil {
		return fmt.Errorf("read backup: %w", err)
	} else if v > MainSchemaVersion {
		return newerDatabaseError(v)
	}

	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	reopenReads, err := m.drainReadPool(ctx)
	if err != nil {
		return err
	}
	defer reopenReads()
	m.mainMu.Lock()
	defer m.mainMu.Unlock()

	conn, err := m.Main.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire main conn: %w", err)
	}
	defer conn.Close()

	// Disable foreign_keys during online page replacement, re-enabled immediately after.
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return fmt.Errorf("disable fk: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
	}()

	err = conn.Raw(func(dc any) error {
		restorer, ok := dc.(interface {
			NewRestore(string) (*sqlite.Backup, error)
		})
		if !ok {
			return fmt.Errorf("sqlite driver does not expose online restore")
		}
		b, err := restorer.NewRestore(SQLiteFileURI(srcPath, true))
		if err != nil {
			return fmt.Errorf("start restore: %w", err)
		}
		if _, err := b.Step(-1); err != nil {
			_ = b.Finish()
			return fmt.Errorf("restore step: %w", err)
		}
		if err := b.Finish(); err != nil {
			return fmt.Errorf("restore finish: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// Re-apply pragmas, flush WAL, verify integrity, apply additive migrations, and revoke all sessions.
	if _, err := conn.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		return fmt.Errorf("re-enable wal: %w", err)
	}
	_, _ = conn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	var check string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		return fmt.Errorf("post-restore integrity_check failed: %v (%s)", err, check)
	}
	if err := runWithFKPausedOnConn(ctx, conn, func(tx *sql.Tx) error {
		if err := applyMainSchema(ctx, tx, mainSchema); err != nil {
			return fmt.Errorf("post-restore schema sync: %w", err)
		}
		return stampMainSchemaVersion(ctx, tx)
	}); err != nil {
		return err
	}
	revTx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin post-restore credential revocation: %w", err)
	}
	if err := revokeRestoredCredentials(ctx, revTx); err != nil {
		_ = revTx.Rollback()
		return err
	}
	if err := revTx.Commit(); err != nil {
		return fmt.Errorf("commit post-restore credential revocation: %w", err)
	}
	return nil
}

func (m *Manager) Close() error {
	var err1, err2, err3 error
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.roMu.Lock()
	ro := m.MainRO
	m.MainRO = nil
	m.roMu.Unlock()
	if ro != nil {
		_ = ro.Close()
	}
	if m.Main != nil {
		m.mainMu.Lock()
		_, _ = m.Main.ExecContext(ctx, "PRAGMA optimize")
		var busy, logPages, ckpt int
		_ = m.Main.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &ckpt)
		err1 = m.Main.Close()
		m.mainMu.Unlock()
	}
	if m.Activity != nil {
		m.actMu.Lock()
		_, _ = m.Activity.ExecContext(ctx, "PRAGMA optimize")
		var busy, logPages, ckpt int
		_ = m.Activity.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &ckpt)
		err2 = m.Activity.Close()
		m.actMu.Unlock()
	}
	if m.Cache != nil {
		m.cacheMu.Lock()
		_, _ = m.Cache.ExecContext(ctx, "PRAGMA optimize")
		var busy, logPages, ckpt int
		_ = m.Cache.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &ckpt)
		err3 = m.Cache.Close()
		m.cacheMu.Unlock()
	}
	if err1 != nil {
		return err1
	}
	if err2 != nil {
		return err2
	}
	return err3
}

func (m *Manager) WriteMain(ctx context.Context, fn func(tx *sql.Tx) error) error {
	waitStart := time.Now()
	m.mainMu.Lock()
	waitMs := float64(time.Since(waitStart).Microseconds()) / 1000.0
	txStart := time.Now()
	defer func() {
		txMs := float64(time.Since(txStart).Microseconds()) / 1000.0
		m.mainMu.Unlock()
		m.metricsMu.Lock()
		m.mainWriteCount++
		if waitMs > m.mainWriteWaitMaxMs {
			m.mainWriteWaitMaxMs = waitMs
		}
		if txMs > m.mainTxMaxMs {
			m.mainTxMaxMs = txMs
		}
		m.metricsMu.Unlock()
	}()
	return runTx(ctx, m.Main, fn)
}

// TryWriteMain runs fn like WriteMain when no other main-database write is in progress, and
// otherwise skips it. It reports whether fn ran.
func (m *Manager) TryWriteMain(ctx context.Context, fn func(tx *sql.Tx) error) (bool, error) {
	if !m.mainMu.TryLock() {
		return false, nil
	}
	defer m.mainMu.Unlock()
	return true, runTx(ctx, m.Main, fn)
}

func (m *Manager) WriteActivity(ctx context.Context, fn func(tx *sql.Tx) error) error {
	m.actMu.Lock()
	defer m.actMu.Unlock()
	return runTx(ctx, m.Activity, fn)
}

func (m *Manager) WriteCache(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if m == nil || m.Cache == nil {
		return nil
	}
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	return runTx(ctx, m.Cache, fn)
}

// GeneralBool reads a boolean setting from the 'general' namespace, returning fallback if unset or invalid.
func (m *Manager) GeneralBool(ctx context.Context, key string, fallback bool) bool {
	if m == nil || m.Main == nil {
		return fallback
	}
	var raw string
	if err := m.ReadMain().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?", key).Scan(&raw); err == nil {
		var b bool
		if json.Unmarshal([]byte(raw), &b) == nil {
			return b
		}
	}
	return fallback
}

func runTx(ctx context.Context, conn *sql.DB, fn func(tx *sql.Tx) error) (err error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Roll back if fn panics: with a single pooled connection, an abandoned open transaction would
	// hold that connection forever and deadlock every later query once the panic is recovered upstream.
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	committed = true
	return tx.Commit()
}

// vacuumMainInto writes a consistent copy of the main database to dst. It reads through a connection of
// its own: in WAL mode a reader never blocks the writer, so requests keep being served for the many
// seconds a large database takes to copy. snapshotMu keeps a restore from replacing the database
// underneath it.
func (m *Manager) vacuumMainInto(ctx context.Context, dst string) error {
	m.snapshotMu.Lock()
	defer m.snapshotMu.Unlock()
	if m.mainPath == "" {
		m.mainMu.Lock()
		defer m.mainMu.Unlock()
		_, err := m.Main.ExecContext(ctx, "VACUUM INTO ?", dst)
		return err
	}
	src, err := sql.Open("sqlite", SQLiteFileURI(m.mainPath, false)+"?_pragma=busy_timeout(5000)"+memoryPragmaDSN())
	if err != nil {
		return err
	}
	defer src.Close()
	src.SetMaxOpenConns(1)
	_, err = src.ExecContext(ctx, "VACUUM INTO ?", dst)
	return err
}

// CreateVerifiedBackup creates an atomic, integrity-verified backup via SQLite VACUUM INTO.
func (m *Manager) CreateVerifiedBackup(ctx context.Context, backupsDir, label string) (string, int64, error) {
	return m.createVerifiedBackup(ctx, backupsDir, label, "")
}

func (m *Manager) createVerifiedBackup(ctx context.Context, backupsDir, label, tag string) (string, int64, error) {
	var clean strings.Builder
	for _, r := range label {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			clean.WriteRune(r)
		}
	}
	safeLabel := clean.String()
	if safeLabel == "" {
		safeLabel = "manual"
	}

	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		return "", 0, err
	}
	_ = os.Chmod(backupsDir, 0o700)
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	ts := time.Now().UTC().Format("20060102_150405")
	filename := fmt.Sprintf("vibarr_%s_%s_%s.db", safeLabel, ts, hex.EncodeToString(rnd[:]))
	if tag != "" {
		filename = fmt.Sprintf("vibarr_%s_%s_%s_%s.db", safeLabel, ts, tag, hex.EncodeToString(rnd[:]))
	}
	target := filepath.Join(backupsDir, filename)
	partial := target + ".partial"
	defer func() {
		// Remove leftover .partial file on any error/cancellation so backups/ never contains unverified files.
		if _, statErr := os.Stat(partial); statErr == nil {
			_ = os.Remove(partial)
		}
	}()

	if err := m.vacuumMainInto(ctx, partial); err != nil {
		_ = os.Remove(partial)
		return "", 0, fmt.Errorf("vacuum into: %w", err)
	}

	// Harden backup file permissions (contains password hashes & TOTP secrets) and fsync to durable storage.
	f, ferr := os.OpenFile(partial, os.O_RDWR, 0)
	if ferr != nil {
		_ = os.Remove(partial)
		return "", 0, fmt.Errorf("open backup for fsync: %w", ferr)
	}
	_ = f.Chmod(0o600)
	if syncErr := f.Sync(); syncErr != nil {
		_ = f.Close()
		_ = os.Remove(partial)
		return "", 0, fmt.Errorf("backup fsync failed: %w", syncErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = os.Remove(partial)
		return "", 0, fmt.Errorf("backup close after fsync failed: %w", closeErr)
	}

	// Verify integrity on the snapshot read-only with trusted_schema=0 BEFORE atomically publishing as .db.
	verifyDB, err := sql.Open("sqlite", SQLiteFileURI(partial, true))
	if err != nil {
		_ = os.Remove(partial)
		return "", 0, err
	}
	verifyDB.SetMaxOpenConns(1)
	var check string
	err = verifyDB.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check)
	_ = verifyDB.Close()
	if err != nil || check != "ok" {
		_ = os.Remove(partial)
		return "", 0, fmt.Errorf("backup integrity check failed: %v (%s)", err, check)
	}

	if err := os.Rename(partial, target); err != nil {
		_ = os.Remove(partial)
		return "", 0, fmt.Errorf("publish verified backup: %w", err)
	}
	if err := syncDirHook(backupsDir); err != nil {
		return "", 0, fmt.Errorf("sync backups directory after publish: %w", err)
	}

	info, err := os.Stat(target)
	if err != nil {
		return "", 0, err
	}
	if keep := keptBackupsByLabel[safeLabel]; keep > 0 {
		pruneLabeledBackups(backupsDir, safeLabel, keep, filename)
	}
	return filename, info.Size(), nil
}

// ResetAllData wipes all user, library, settings, and activity rows (testing/dev mode only).
func (m *Manager) ResetAllData(ctx context.Context) error {
	mainTables := []string{
		"transcode_jobs",
		"iptv_epg_sources", "iptv_channels", "iptv_playlists",
		"cleanup_run_items", "cleanup_runs", "cleanup_rules", "schedules",
		"user_playlist_items", "user_playlists", "user_uploaded_subtitles",
		"user_show_prefs", "user_watchlist", "request_votes", "import_lists", "duplicate_ignores",
		"watch_history", "watch_progress", "watch_viewer_index", "watch_peer_index", "watch_index_counts", "watch_media_index",
		"sessions", "api_keys", "identities", "passkeys", "passkey_users", "user_invites", "users",
		"settings", "jobs",
		"channel_items", "creator_channels", "sports_event_candidates", "sports_events", "kids_title_allowlist",
		"pilot_prefetch_state", "slots", "episodes", "titles",
		"indexer_daily_stats", "downloads", "download_clients", "indexers",
		"requests", "webhooks", "network_ledger",
		"media_blacklist", "external_apps", "release_blocklist", "swaparr_strikes", "kids_allowlist",
		"exchange_passes", "exchange_peers", "watch_devices", "watch_pair_codes",
		"library_trash", "cleanup_leaving_soon", "storage_snapshots",
		"request_targets", "media_issues",
		"iptv_logical_sources", "iptv_logical_channels", "iptv_export_tokens",
		"season_locations", "title_locations", "library_root_config", "library_roots",
		"stream_sources", "media_skip_markers",
	}
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, tbl := range mainTables {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+tbl); err != nil {
				return fmt.Errorf("wipe %s: %w", tbl, err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := m.WriteActivity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM events")
		return err
	}); err != nil {
		return err
	}
	return m.WriteCache(ctx, func(tx *sql.Tx) error {
		for _, tbl := range []string{"iptv_epg_programs", "tmdb_cache", "exchange_catalog_cache"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+tbl); err != nil {
				return fmt.Errorf("wipe cache %s: %w", tbl, err)
			}
		}
		return nil
	})
}
