package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"
)

const (
	completedJobRetention    = 14 * 24 * time.Hour
	activityEventRetention   = 30 * 24 * time.Hour
	maxActivityEvents        = 50000
	epgProgramRetention      = 48 * time.Hour
	cleanupRunRetention      = 90 * 24 * time.Hour
	sportsCandidateRetention = 30 * 24 * time.Hour
	transcodeJobRetention    = 90 * 24 * time.Hour
	inviteRetention          = 30 * 24 * time.Hour
	downloadHistoryRetention = 365 * 24 * time.Hour
	maxDownloadHistoryRows   = 100000
	blocklistRetention       = 365 * 24 * time.Hour
	maxBlocklistRows         = 50000
	watchHistoryRetention    = 365 * 24 * time.Hour
	maxWatchHistoryRows      = 50000
	resolvedIssueRetention   = 180 * 24 * time.Hour
	maxMediaIssueRows        = 10000
	queueStrikeRetention     = 30 * 24 * time.Hour
	maxQueueStrikeRows       = 5000
	networkLedgerRetention   = 365 * 24 * time.Hour
	maxNetworkLedgerRows     = 5000
	indexerStatsRetention    = 180 * 24 * time.Hour
	maxTMDBCacheRows         = 5000
	finishedRecordRetention  = 90 * 24 * time.Hour
	historyPruneBatch        = 5000     // rows removed per table per maintenance run
	walTruncateThreshold     = 16 << 20 // 16 MiB: escalate PASSIVE -> TRUNCATE so WAL file shrinks on disk
	vacuumMinWasteBytes      = 32 << 20 // 32 MiB minimum freelist waste before auto-VACUUM
	vacuumMinWasteRatio      = 0.35     // 35% of total pages must be free before auto-VACUUM

	// terminalJobStatesSQL lists every state a job can end in (see jobs.Queue Complete / Fail / Cancel).
	terminalJobStatesSQL = "('completed', 'failed', 'cancelled', 'done')"

	// orphanStreamSourceSQL matches saved stream sources whose title or episode was deleted.
	orphanStreamSourceSQL = "NOT EXISTS (SELECT 1 FROM titles t WHERE t.id = stream_sources.title_id) OR (episode_id > 0 AND NOT EXISTS (SELECT 1 FROM episodes e WHERE e.id = stream_sources.episode_id))"
	// terminalDownloadStatesSQL lists the states of a download that is finished and only kept as history.
	terminalDownloadStatesSQL = "('imported', 'failed', 'blocked', 'cancelled')"
)

// MaintenanceReport summarizes rows pruned and WAL checkpoints performed by Manager.Maintain.
type MaintenanceReport struct {
	ExpiredSessionsPruned       int  `json:"expired_sessions_pruned"`
	OldJobsPruned               int  `json:"old_jobs_pruned"`
	OldEPGProgramsPruned        int  `json:"old_epg_programs_pruned"`
	OldCleanupRunsPruned        int  `json:"old_cleanup_runs_pruned"`
	OldSportsCandPruned         int  `json:"old_sports_candidates_pruned"`
	OldTranscodesPruned         int  `json:"old_transcodes_pruned"`
	OldInvitesPruned            int  `json:"old_invites_pruned"`
	OldDownloadsPruned          int  `json:"old_downloads_pruned"`
	OldBlocklistPruned          int  `json:"old_blocklist_pruned"`
	OldWatchHistoryPruned       int  `json:"old_watch_history_pruned"`
	OldQueueStrikesPruned       int  `json:"old_queue_strikes_pruned"`
	OldNetworkLedgerPruned      int  `json:"old_network_ledger_pruned"`
	OldIndexerStatsPruned       int  `json:"old_indexer_stats_pruned"`
	OldTrashRecordsPruned       int  `json:"old_trash_records_pruned"`
	OldLeavingSoonPruned        int  `json:"old_leaving_soon_pruned"`
	OldRevokedDevicesPruned     int  `json:"old_revoked_devices_pruned"`
	OldExchangePassesPruned     int  `json:"old_exchange_passes_pruned"`
	OldRevokedExportLinksPruned int  `json:"old_revoked_export_links_pruned"`
	OldEventsPruned             int  `json:"old_events_pruned"`
	ExcessEventsPruned          int  `json:"excess_events_pruned"`
	OrphanStreamSourcesPruned   int  `json:"orphan_stream_sources_pruned"`
	OrphanPeerCatalogsPruned    int  `json:"orphan_peer_catalogs_pruned"`
	ExpiredTMDBCachePruned      int  `json:"expired_tmdb_cache_pruned"`
	ExcessTMDBCachePruned       int  `json:"excess_tmdb_cache_pruned"`
	MainCheckpointed            bool `json:"main_checkpointed"`
	ActivityCheckpointed        bool `json:"activity_checkpointed"`
	CacheCheckpointed           bool `json:"cache_checkpointed"`
	MainWALTruncated            bool `json:"main_wal_truncated"`
	ActivityWALTruncated        bool `json:"activity_wal_truncated"`
	CacheWALTruncated           bool `json:"cache_wal_truncated"`
	MainVacuumed                bool `json:"main_vacuumed"`
	ActivityVacuumed            bool `json:"activity_vacuumed"`
	CacheVacuumed               bool `json:"cache_vacuumed"`
}

// DBFileStats captures live SQLite page/freelist/WAL storage telemetry for one database.
type DBFileStats struct {
	PageSize         int64   `json:"page_size"`
	PageCount        int64   `json:"page_count"`
	FreelistCount    int64   `json:"freelist_count"`
	DBBytes          int64   `json:"db_bytes"`
	WALBytes         int64   `json:"wal_bytes"`
	ReclaimableBytes int64   `json:"reclaimable_bytes"`
	FreelistRatio    float64 `json:"freelist_ratio"`
}

// DBStatsReport summarizes storage, fragmentation, and write latency telemetry for all SQLite databases.
type DBStatsReport struct {
	Main               DBFileStats `json:"main"`
	Activity           DBFileStats `json:"activity"`
	Cache              DBFileStats `json:"cache"`
	MainWriteCount     int64       `json:"main_write_count"`
	MainWriteWaitMaxMs float64     `json:"main_write_wait_max_ms"`
	MainTxMaxMs        float64     `json:"main_tx_max_ms"`
}

// WALCheckpointDetail records the result of a synchronized TRUNCATE checkpoint + optimize/shrink.
type WALCheckpointDetail struct {
	Busy             int    `json:"busy"`
	LogPages         int    `json:"log_pages"`
	Checkpointed     int    `json:"checkpointed"`
	WALBytesBefore   int64  `json:"wal_bytes_before"`
	WALBytesAfter    int64  `json:"wal_bytes_after"`
	Vacuumed         bool   `json:"vacuumed"`
	MemoryShrunk     bool   `json:"memory_shrunk"`
	ReclaimableBytes int64  `json:"reclaimable_bytes"`
	Error            string `json:"error"`
}

// CheckpointReport aggregates WAL checkpoint, optimize, shrink_memory, and optional VACUUM results.
type CheckpointReport struct {
	OK       bool                 `json:"ok"`
	Main     *WALCheckpointDetail `json:"main,omitempty"`
	Activity *WALCheckpointDetail `json:"activity,omitempty"`
	Cache    *WALCheckpointDetail `json:"cache,omitempty"`
}

func parseFlexTime(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func fileSizeBytes(path string) int64 {
	if path == "" {
		return 0
	}
	if fi, err := os.Stat(path); err == nil && !fi.IsDir() {
		return fi.Size()
	}
	return 0
}

func readDBFileStatsLocked(ctx context.Context, conn *sql.DB, path string) DBFileStats {
	var st DBFileStats
	if conn == nil {
		return st
	}
	_ = conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&st.PageSize)
	_ = conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&st.PageCount)
	_ = conn.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&st.FreelistCount)
	st.DBBytes = fileSizeBytes(path)
	if st.DBBytes == 0 && st.PageSize > 0 && st.PageCount > 0 {
		st.DBBytes = st.PageSize * st.PageCount
	}
	st.WALBytes = fileSizeBytes(path + "-wal")
	if st.PageSize > 0 && st.FreelistCount > 0 {
		st.ReclaimableBytes = st.PageSize * st.FreelistCount
	}
	if st.PageCount > 0 && st.FreelistCount > 0 {
		st.FreelistRatio = float64(st.FreelistCount) / float64(st.PageCount)
	}
	return st
}

// DBStats reads page count, freelist waste, DB file size, and WAL size for both SQLite databases.
func (m *Manager) DBStats(ctx context.Context) DBStatsReport {
	var rep DBStatsReport
	if m == nil {
		return rep
	}
	if m.Main != nil {
		m.mainMu.Lock()
		rep.Main = readDBFileStatsLocked(ctx, m.Main, m.mainPath)
		m.mainMu.Unlock()
	}
	if m.Activity != nil {
		m.actMu.Lock()
		rep.Activity = readDBFileStatsLocked(ctx, m.Activity, m.activityPath)
		m.actMu.Unlock()
	}
	if m.Cache != nil {
		m.cacheMu.Lock()
		rep.Cache = readDBFileStatsLocked(ctx, m.Cache, m.cachePath)
		m.cacheMu.Unlock()
	}
	m.metricsMu.Lock()
	rep.MainWriteCount = m.mainWriteCount
	rep.MainWriteWaitMaxMs = m.mainWriteWaitMaxMs
	rep.MainTxMaxMs = m.mainTxMaxMs
	m.metricsMu.Unlock()
	return rep
}

func checkpointOneLocked(ctx context.Context, conn *sql.DB, path string) *WALCheckpointDetail {
	d := &WALCheckpointDetail{
		WALBytesBefore: fileSizeBytes(path + "-wal"),
	}
	// Run optimize before TRUNCATE so any sqlite_stat1 writes are flushed out of the WAL too.
	_, _ = conn.ExecContext(ctx, "PRAGMA optimize")
	var err error
	if d.Busy, d.LogPages, d.Checkpointed, err = truncateWAL(ctx, conn); err != nil {
		d.Error = err.Error()
		return d
	}
	st := readDBFileStatsLocked(ctx, conn, path)
	d.ReclaimableBytes = st.ReclaimableBytes
	if st.ReclaimableBytes >= vacuumMinWasteBytes && st.FreelistRatio >= vacuumMinWasteRatio {
		if _, err := conn.ExecContext(ctx, "VACUUM"); err == nil {
			d.Vacuumed = true
			_, _, _, _ = truncateWAL(ctx, conn)
			st = readDBFileStatsLocked(ctx, conn, path)
			d.ReclaimableBytes = st.ReclaimableBytes
		}
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA shrink_memory"); err == nil {
		d.MemoryShrunk = true
	}
	d.WALBytesAfter = fileSizeBytes(path + "-wal")
	return d
}

const (
	defaultBusyTimeoutMs    = 5000
	checkpointBusyTimeoutMs = 250
)

// truncateWAL empties the write-ahead log. The caller holds the writer lock, so the wait for open
// readers is kept short: a reader that stays open makes the checkpoint report busy instead of
// stalling every write for the full busy timeout.
func truncateWAL(ctx context.Context, conn *sql.DB) (busy, logPages, checkpointed int, err error) {
	_, _ = conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", checkpointBusyTimeoutMs))
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf("PRAGMA busy_timeout = %d", defaultBusyTimeoutMs))
	}()
	err = conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &checkpointed)
	return busy, logPages, checkpointed, err
}

// CheckpointAndOptimize runs a synchronized TRUNCATE WAL checkpoint, PRAGMA optimize,
// PRAGMA shrink_memory, and automatic VACUUM when freelist waste is significant (>=32 MiB & >=35%).
func (m *Manager) CheckpointAndOptimize(ctx context.Context) CheckpointReport {
	rep := CheckpointReport{OK: true}
	if m == nil {
		return rep
	}
	if m.Main != nil {
		m.mainMu.Lock()
		rep.Main = checkpointOneLocked(ctx, m.Main, m.mainPath)
		m.mainMu.Unlock()
		if rep.Main.Error != "" {
			rep.OK = false
		}
	}
	if m.Activity != nil {
		m.actMu.Lock()
		rep.Activity = checkpointOneLocked(ctx, m.Activity, m.activityPath)
		m.actMu.Unlock()
		if rep.Activity.Error != "" {
			rep.OK = false
		}
	}
	if m.Cache != nil {
		m.cacheMu.Lock()
		rep.Cache = checkpointOneLocked(ctx, m.Cache, m.cachePath)
		m.cacheMu.Unlock()
		if rep.Cache.Error != "" {
			rep.OK = false
		}
	}
	return rep
}

// maintainWALAndRAM checkpoints the WAL, compacts the file when most of it is free pages (the same
// thresholds as CheckpointAndOptimize, so a file that pruning has emptied shrinks on disk without anyone
// asking), and releases SQLite's page cache.
func maintainWALAndRAM(ctx context.Context, mu *sync.Mutex, conn *sql.DB, path string) (checkpointed, truncated, vacuumed bool) {
	mu.Lock()
	locked := true
	defer func() {
		if locked {
			mu.Unlock()
		}
	}()
	_, _ = conn.ExecContext(ctx, "PRAGMA optimize")
	var busy, logPages, ckpt int
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &logPages, &ckpt); err == nil {
		checkpointed = true
	}
	// PASSIVE moves frames into the main DB but never shrinks the high-water-mark -wal file on disk.
	// Escalate to TRUNCATE when the WAL file has grown past 16 MiB so disk usage stays bounded.
	if fileSizeBytes(path+"-wal") >= walTruncateThreshold {
		if busy, _, _, err := truncateWAL(ctx, conn); err == nil && busy == 0 {
			truncated = true
		}
	}
	if st := readDBFileStatsLocked(ctx, conn, path); st.ReclaimableBytes >= vacuumMinWasteBytes && st.FreelistRatio >= vacuumMinWasteRatio {
		var mode int
		_ = conn.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode)
		if mode == autoVacuumIncremental {
			mu.Unlock()
			locked = false
			vacuumed = incrementalVacuumInSteps(ctx, mu, conn)
			mu.Lock()
			locked = true
		} else {
			// The full rewrite also switches the file to incremental mode, so later compactions run in
			// small steps instead of holding the only connection for the whole rewrite.
			_, _ = conn.ExecContext(ctx, "PRAGMA auto_vacuum=INCREMENTAL")
			if _, err := conn.ExecContext(ctx, "VACUUM"); err == nil {
				vacuumed = true
			}
		}
		if vacuumed {
			if busy, _, _, err := truncateWAL(ctx, conn); err == nil && busy == 0 {
				truncated = true
			}
		}
	}
	_, _ = conn.ExecContext(ctx, "PRAGMA shrink_memory")
	return checkpointed, truncated, vacuumed
}

const (
	autoVacuumIncremental   = 2
	incrementalVacuumPages  = 1024
	incrementalVacuumMaxRun = 100000
)

// incrementalVacuumInSteps returns free pages to the filesystem a few at a time, taking the lock and
// the connection only for one step so other reads and writes run in between.
func incrementalVacuumInSteps(ctx context.Context, mu *sync.Mutex, conn *sql.DB) bool {
	did := false
	for i := 0; i < incrementalVacuumMaxRun && ctx.Err() == nil; i++ {
		mu.Lock()
		var free int
		err := conn.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&free)
		if err == nil && free > 0 {
			_, err = conn.ExecContext(ctx, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", incrementalVacuumPages))
		}
		mu.Unlock()
		if err != nil || free == 0 {
			break
		}
		did = true
	}
	return did
}

// agedOrExcessRowIDs returns, oldest first and at most historyPruneBatch at a time, the ids of rows in
// table matching where whose tsColumn is older than cutoff, plus the oldest rows beyond maxRows.
func agedOrExcessRowIDs(ctx context.Context, conn *sql.DB, table, tsColumn, where string, cutoff time.Time, maxRows int) []int64 {
	var total int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE "+where).Scan(&total); err != nil || total == 0 {
		return nil
	}
	excess := total - maxRows
	rows, err := conn.QueryContext(ctx, fmt.Sprintf("SELECT id, %s FROM %s WHERE %s ORDER BY id ASC LIMIT %d", tsColumn, table, where, historyPruneBatch))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []int64
	for seen := 0; rows.Next(); seen++ {
		var id int64
		var tsRaw string
		if rows.Scan(&id, &tsRaw) != nil {
			continue
		}
		ts, ok := parseFlexTime(tsRaw)
		if seen < excess || (ok && ts.Before(cutoff)) {
			ids = append(ids, id)
		}
	}
	return ids
}

// finishedRowIDs returns, oldest first and at most historyPruneBatch at a time, the ids of rows in table
// matching where whose tsExpr is a time older than cutoff.
func finishedRowIDs(ctx context.Context, conn *sql.DB, table, tsExpr, where string, cutoff time.Time) []int64 {
	rows, err := conn.QueryContext(ctx, fmt.Sprintf("SELECT id, %s FROM %s WHERE %s ORDER BY id ASC LIMIT %d", tsExpr, table, where, historyPruneBatch))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		var tsRaw string
		if rows.Scan(&id, &tsRaw) != nil {
			continue
		}
		if ts, ok := parseFlexTime(tsRaw); ok && ts.Before(cutoff) {
			ids = append(ids, id)
		}
	}
	return ids
}

// orphanPeerCatalogIDs returns the peers that have a cached catalog but are no longer connected.
// The cache is read first, so a peer added meanwhile is never mistaken for a removed one.
func (m *Manager) orphanPeerCatalogIDs(ctx context.Context) []int64 {
	if m.Main == nil || m.Cache == nil {
		return nil
	}
	readIDs := func(conn *sql.DB, query string) ([]int64, bool) {
		rows, err := conn.QueryContext(ctx, query)
		if err != nil {
			return nil, false
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if rows.Scan(&id) != nil {
				return nil, false
			}
			ids = append(ids, id)
		}
		return ids, rows.Err() == nil
	}
	cached, ok := readIDs(m.Cache, "SELECT peer_id FROM exchange_catalog_cache")
	if !ok || len(cached) == 0 {
		return nil
	}
	peers, ok := readIDs(m.Main, "SELECT id FROM exchange_peers")
	if !ok {
		return nil
	}
	known := make(map[int64]bool, len(peers))
	for _, id := range peers {
		known[id] = true
	}
	var orphans []int64
	for _, id := range cached {
		if !known[id] {
			orphans = append(orphans, id)
		}
	}
	return orphans
}

// Maintain bounds long-running SQLite growth on 24/7 servers by pruning expired sessions,
// old terminal jobs (>14d), expired IPTV EPG entries (>48h), old cleanup runs (>90d),
// old sports candidates (>30d), finished downloads and blocklist entries (>365d or beyond their row
// caps), restored/purged trash, deleted leaving-soon entries, revoked devices, finished exchange passes
// and revoked TV export links (>90d), and
// old/excess activity events (>30d or >50k rows), then
// running WAL checkpoints (escalating to TRUNCATE above 16 MiB), PRAGMA optimize, and PRAGMA shrink_memory.
func (m *Manager) Maintain(ctx context.Context, now time.Time) MaintenanceReport {
	var rep MaintenanceReport
	if m == nil {
		return rep
	}
	nowUTC := now.UTC()
	jobCutoff := nowUTC.Add(-completedJobRetention)
	eventCutoff := nowUTC.Add(-activityEventRetention)
	epgCutoff := nowUTC.Add(-epgProgramRetention)
	cleanupCutoff := nowUTC.Add(-cleanupRunRetention)
	sportsCutoff := nowUTC.Add(-sportsCandidateRetention)
	transcodeCutoff := nowUTC.Add(-transcodeJobRetention)
	inviteCutoff := nowUTC.Add(-inviteRetention)
	inviteExpCutoffUnix := inviteCutoff.Unix()

	if m.Main != nil {
		// 1. Collect expired session token hashes oldest-first using parsed UTC timestamps (handles variable-width RFC3339Nano safely).
		var expiredTokens []string
		if rows, err := m.Main.QueryContext(ctx, "SELECT token_hash, expires_at FROM sessions ORDER BY expires_at ASC LIMIT 5000"); err == nil {
			for rows.Next() {
				var tok, expRaw string
				if rows.Scan(&tok, &expRaw) == nil {
					exp, ok := parseFlexTime(expRaw)
					if !ok || !exp.After(nowUTC) {
						expiredTokens = append(expiredTokens, tok)
					}
				}
			}
			_ = rows.Close()
		}

		// 2. Collect old terminal jobs oldest-first (older than 14 days). The queue writes 'completed',
		// 'failed' and 'cancelled'; 'done' is kept for rows written by early builds.
		var oldJobIDs []int64
		if rows, err := m.Main.QueryContext(ctx, "SELECT id, updated_at FROM jobs WHERE state IN "+terminalJobStatesSQL+" ORDER BY id ASC LIMIT 5000"); err == nil {
			for rows.Next() {
				var id int64
				var updRaw string
				if rows.Scan(&id, &updRaw) == nil {
					if upd, ok := parseFlexTime(updRaw); ok && upd.Before(jobCutoff) {
						oldJobIDs = append(oldJobIDs, id)
					}
				}
			}
			_ = rows.Close()
		}

		// 4. Collect old finished cleanup runs (> 90d; ON DELETE CASCADE prunes cleanup_run_items too).
		var oldCleanupIDs []int64
		if rows, err := m.Main.QueryContext(ctx, "SELECT id, started_at FROM cleanup_runs WHERE state != 'running' ORDER BY id ASC LIMIT 500"); err == nil {
			for rows.Next() {
				var id int64
				var startedRaw string
				if rows.Scan(&id, &startedRaw) == nil {
					if started, ok := parseFlexTime(startedRaw); ok && started.Before(cleanupCutoff) {
						oldCleanupIDs = append(oldCleanupIDs, id)
					}
				}
			}
			_ = rows.Close()
		}

		// 5. Collect stale sports event search candidates (> 30d).
		var oldSportsCandIDs []int64
		if rows, err := m.Main.QueryContext(ctx, "SELECT id, created_at FROM sports_event_candidates ORDER BY id ASC LIMIT 2000"); err == nil {
			for rows.Next() {
				var id int64
				var createdRaw string
				if rows.Scan(&id, &createdRaw) == nil {
					if created, ok := parseFlexTime(createdRaw); ok && created.Before(sportsCutoff) {
						oldSportsCandIDs = append(oldSportsCandIDs, id)
					}
				}
			}
			_ = rows.Close()
		}

		// 6. Collect old terminal transcode jobs (> 90d; never touch queued/running).
		var oldTranscodeIDs []int64
		if rows, err := m.Main.QueryContext(ctx, "SELECT id, updated_at FROM transcode_jobs WHERE state IN ('completed', 'failed', 'cancelled') ORDER BY id ASC LIMIT 1000"); err == nil {
			for rows.Next() {
				var id int64
				var updRaw string
				if rows.Scan(&id, &updRaw) == nil {
					if upd, ok := parseFlexTime(updRaw); ok && upd.Before(transcodeCutoff) {
						oldTranscodeIDs = append(oldTranscodeIDs, id)
					}
				}
			}
			_ = rows.Close()
		}

		// 7. Collect expired (> 30d past expiry) or old revoked (> 30d old) household invites.
		var oldInviteIDs []int64
		if rows, err := m.Main.QueryContext(ctx, "SELECT id, revoked, expires_at, created_at FROM user_invites ORDER BY id ASC LIMIT 500"); err == nil {
			for rows.Next() {
				var id int64
				var revoked int
				var expUnix int64
				var createdRaw string
				if rows.Scan(&id, &revoked, &expUnix, &createdRaw) == nil {
					expiredOld := expUnix > 0 && expUnix < inviteExpCutoffUnix
					revokedOld := false
					if revoked != 0 {
						if ct, ok := parseFlexTime(createdRaw); ok && ct.Before(inviteCutoff) {
							revokedOld = true
						}
					}
					if expiredOld || revokedOld {
						oldInviteIDs = append(oldInviteIDs, id)
					}
				}
			}
			_ = rows.Close()
		}

		// 8. Collect finished downloads, blocklist entries, stale queue strikes, and old network ledger hosts past their retention window or row cap.
		oldDownloadIDs := agedOrExcessRowIDs(ctx, m.Main, "downloads", "updated_at", "state IN "+terminalDownloadStatesSQL,
			nowUTC.Add(-downloadHistoryRetention), maxDownloadHistoryRows)
		oldBlocklistIDs := agedOrExcessRowIDs(ctx, m.Main, "release_blocklist", "created_at", "1 = 1",
			nowUTC.Add(-blocklistRetention), maxBlocklistRows)
		oldWatchHistoryIDs := agedOrExcessRowIDs(ctx, m.Main, "watch_history", "updated_at", "1 = 1",
			nowUTC.Add(-watchHistoryRetention), maxWatchHistoryRows)
		oldResolvedIssueIDs := agedOrExcessRowIDs(ctx, m.Main, "media_issues", "updated_at", "status IN ('resolved','dismissed')",
			nowUTC.Add(-resolvedIssueRetention), maxMediaIssueRows)
		oldStrikeIDs := agedOrExcessRowIDs(ctx, m.Main, "swaparr_strikes", "updated_at", "1 = 1",
			nowUTC.Add(-queueStrikeRetention), maxQueueStrikeRows)

		finishedCutoff := nowUTC.Add(-finishedRecordRetention)
		oldTrashIDs := finishedRowIDs(ctx, m.Main, "library_trash", "CASE WHEN purged_at <> '' THEN purged_at ELSE restored_at END",
			"restored_at <> '' OR purged_at <> ''", finishedCutoff)
		oldLeavingSoonIDs := finishedRowIDs(ctx, m.Main, "cleanup_leaving_soon", "updated_at", "status = 'deleted'", finishedCutoff)
		oldDeviceIDs := finishedRowIDs(ctx, m.Main, "watch_devices", "revoked_at", "revoked_at <> ''", finishedCutoff)
		oldPassIDs := finishedRowIDs(ctx, m.Main, "exchange_passes",
			"CASE WHEN revoked_at <> '' THEN revoked_at WHEN used_at <> '' THEN used_at ELSE expires_at END", "1 = 1", finishedCutoff)
		oldExportLinkIDs := finishedRowIDs(ctx, m.Main, "iptv_export_tokens", "revoked_at", "revoked_at <> ''", finishedCutoff)

		var orphanStreamSourceIDs []int64
		if rows, err := m.Main.QueryContext(ctx, fmt.Sprintf("SELECT id FROM stream_sources WHERE %s ORDER BY id ASC LIMIT %d", orphanStreamSourceSQL, historyPruneBatch)); err == nil {
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					orphanStreamSourceIDs = append(orphanStreamSourceIDs, id)
				}
			}
			_ = rows.Close()
		}

		var oldLedgerHosts []string
		{
			var ledgerTotal int
			if err := m.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM network_ledger").Scan(&ledgerTotal); err == nil && ledgerTotal > 0 {
				ledgerExcess := ledgerTotal - maxNetworkLedgerRows
				ledgerCutoff := nowUTC.Add(-networkLedgerRetention)
				if rows, err := m.Main.QueryContext(ctx, fmt.Sprintf("SELECT host, last_contacted_at FROM network_ledger ORDER BY last_contacted_at ASC LIMIT %d", historyPruneBatch)); err == nil {
					for seen := 0; rows.Next(); seen++ {
						var host, tsRaw string
						if rows.Scan(&host, &tsRaw) != nil {
							continue
						}
						ts, ok := parseFlexTime(tsRaw)
						if seen < ledgerExcess || (ok && ts.Before(ledgerCutoff)) {
							oldLedgerHosts = append(oldLedgerHosts, host)
						}
					}
					_ = rows.Close()
				}
			}
		}

		type indexerStatKey struct {
			indexerID int64
			day       string
		}
		var oldIndexerStats []indexerStatKey
		{
			statsCutoffDay := nowUTC.Add(-indexerStatsRetention).Format("2006-01-02")
			if rows, err := m.Main.QueryContext(ctx,
				fmt.Sprintf("SELECT indexer_id, stat_day FROM indexer_daily_stats WHERE stat_day < ? ORDER BY stat_day ASC LIMIT %d", historyPruneBatch),
				statsCutoffDay,
			); err == nil {
				for rows.Next() {
					var k indexerStatKey
					if rows.Scan(&k.indexerID, &k.day) == nil {
						oldIndexerStats = append(oldIndexerStats, k)
					}
				}
				_ = rows.Close()
			}
		}

		if len(oldIndexerStats) > 0 || len(orphanStreamSourceIDs) > 0 || len(oldPassIDs) > 0 || len(oldExportLinkIDs) > 0 || len(oldTrashIDs) > 0 || len(oldLeavingSoonIDs) > 0 || len(oldDeviceIDs) > 0 || len(oldLedgerHosts) > 0 || len(oldStrikeIDs) > 0 || len(oldDownloadIDs) > 0 || len(oldBlocklistIDs) > 0 || len(oldWatchHistoryIDs) > 0 || len(oldResolvedIssueIDs) > 0 || len(expiredTokens) > 0 || len(oldJobIDs) > 0 || len(oldCleanupIDs) > 0 || len(oldSportsCandIDs) > 0 || len(oldTranscodeIDs) > 0 || len(oldInviteIDs) > 0 {
			_ = m.WriteMain(ctx, func(tx *sql.Tx) error {
				for _, tok := range expiredTokens {
					if res, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tok); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.ExpiredSessionsPruned += int(n)
						}
					}
				}
				for _, id := range oldJobIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM jobs WHERE id = ? AND state IN "+terminalJobStatesSQL, id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldJobsPruned += int(n)
						}
					}
				}
				for _, id := range oldCleanupIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM cleanup_runs WHERE id = ? AND state != 'running'", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldCleanupRunsPruned += int(n)
						}
					}
				}
				for _, id := range oldSportsCandIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM sports_event_candidates WHERE id = ?", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldSportsCandPruned += int(n)
						}
					}
				}
				for _, id := range oldTranscodeIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM transcode_jobs WHERE id = ? AND state IN ('completed', 'failed', 'cancelled')", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldTranscodesPruned += int(n)
						}
					}
				}
				for _, id := range oldInviteIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM user_invites WHERE id = ?", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldInvitesPruned += int(n)
						}
					}
				}
				for _, id := range oldDownloadIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM downloads WHERE id = ? AND state IN "+terminalDownloadStatesSQL, id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldDownloadsPruned += int(n)
						}
					}
				}
				for _, id := range oldBlocklistIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM release_blocklist WHERE id = ?", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldBlocklistPruned += int(n)
						}
					}
				}
				for _, id := range oldWatchHistoryIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM watch_history WHERE id = ?", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldWatchHistoryPruned += int(n)
						}
					}
				}
				for _, id := range oldResolvedIssueIDs {
					_, _ = tx.ExecContext(ctx, "DELETE FROM media_issues WHERE id = ? AND status IN ('resolved','dismissed')", id)
				}
				for _, id := range oldStrikeIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM swaparr_strikes WHERE id = ?", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldQueueStrikesPruned += int(n)
						}
					}
				}
				for _, id := range oldTrashIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM library_trash WHERE id = ? AND (restored_at <> '' OR purged_at <> '')", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldTrashRecordsPruned += int(n)
						}
					}
				}
				for _, id := range oldLeavingSoonIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM cleanup_leaving_soon WHERE id = ? AND status = 'deleted'", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldLeavingSoonPruned += int(n)
						}
					}
				}
				for _, id := range oldDeviceIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM watch_devices WHERE id = ? AND revoked_at <> ''", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldRevokedDevicesPruned += int(n)
						}
					}
				}
				for _, id := range orphanStreamSourceIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM stream_sources WHERE id = ? AND ("+orphanStreamSourceSQL+")", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OrphanStreamSourcesPruned += int(n)
						}
					}
				}
				for _, id := range oldPassIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM exchange_passes WHERE id = ? AND (used_at <> '' OR revoked_at <> '' OR expires_at < ?)", id, finishedCutoff.Format(time.RFC3339)); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldExchangePassesPruned += int(n)
						}
					}
				}
				for _, id := range oldExportLinkIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM iptv_export_tokens WHERE id = ? AND revoked_at <> ''", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldRevokedExportLinksPruned += int(n)
						}
					}
				}
				for _, host := range oldLedgerHosts {
					if res, err := tx.ExecContext(ctx, "DELETE FROM network_ledger WHERE host = ?", host); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldNetworkLedgerPruned += int(n)
						}
					}
				}
				for _, k := range oldIndexerStats {
					if res, err := tx.ExecContext(ctx, "DELETE FROM indexer_daily_stats WHERE indexer_id = ? AND stat_day = ?", k.indexerID, k.day); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldIndexerStatsPruned += int(n)
						}
					}
				}
				return nil
			})
		}

		rep.MainCheckpointed, rep.MainWALTruncated, rep.MainVacuumed = maintainWALAndRAM(ctx, &m.mainMu, m.Main, m.mainPath)
	}

	if m.Activity != nil {
		// 9. Prune activity events older than 30 days and cap total rows at maxActivityEvents.
		// Pre-check read-only so idle maintenance cycles never take an unnecessary write transaction.
		var oldEventIDs []int64
		if rows, err := m.Activity.QueryContext(ctx, "SELECT id, ts FROM events ORDER BY id ASC LIMIT 5000"); err == nil {
			for rows.Next() {
				var id int64
				var tsRaw string
				if rows.Scan(&id, &tsRaw) == nil {
					if created, ok := parseFlexTime(tsRaw); ok && created.Before(eventCutoff) {
						oldEventIDs = append(oldEventIDs, id)
					}
				}
			}
			_ = rows.Close()
		}
		var approxTotal int
		_ = m.Activity.QueryRowContext(ctx, "SELECT COUNT(*) FROM events").Scan(&approxTotal)

		if len(oldEventIDs) > 0 || approxTotal > maxActivityEvents {
			_ = m.WriteActivity(ctx, func(tx *sql.Tx) error {
				for _, id := range oldEventIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM events WHERE id = ?", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldEventsPruned += int(n)
						}
					}
				}
				var total int
				if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM events").Scan(&total); err == nil && total > maxActivityEvents {
					excess := total - maxActivityEvents
					if res, err := tx.ExecContext(ctx,
						"DELETE FROM events WHERE id IN (SELECT id FROM events ORDER BY id ASC LIMIT ?)",
						excess,
					); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.ExcessEventsPruned += int(n)
						}
					}
				}
				return nil
			})
		}

		rep.ActivityCheckpointed, rep.ActivityWALTruncated, rep.ActivityVacuumed = maintainWALAndRAM(ctx, &m.actMu, m.Activity, m.activityPath)
	}

	if m.Cache != nil {
		// 10. Prune expired IPTV EPG program rows (> 48h past end) and expired/excess TMDB cache rows.
		var oldEPGIDs []int64
		if rows, err := m.Cache.QueryContext(ctx, "SELECT id, end_utc FROM iptv_epg_programs ORDER BY end_utc ASC LIMIT 5000"); err == nil {
			for rows.Next() {
				var id int64
				var endRaw string
				if rows.Scan(&id, &endRaw) == nil {
					if endT, ok := parseFlexTime(endRaw); ok && endT.Before(epgCutoff) {
						oldEPGIDs = append(oldEPGIDs, id)
					}
				}
			}
			_ = rows.Close()
		}
		nowUnix := nowUTC.Unix()
		var expiredTMDB, totalTMDB int
		_ = m.Cache.QueryRowContext(ctx, "SELECT COUNT(*) FROM tmdb_cache WHERE expires_at <= ?", nowUnix).Scan(&expiredTMDB)
		_ = m.Cache.QueryRowContext(ctx, "SELECT COUNT(*) FROM tmdb_cache").Scan(&totalTMDB)

		orphanCatalogPeerIDs := m.orphanPeerCatalogIDs(ctx)

		if len(orphanCatalogPeerIDs) > 0 || len(oldEPGIDs) > 0 || expiredTMDB > 0 || totalTMDB > maxTMDBCacheRows {
			_ = m.WriteCache(ctx, func(tx *sql.Tx) error {
				for _, id := range orphanCatalogPeerIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM exchange_catalog_cache WHERE peer_id = ?", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OrphanPeerCatalogsPruned += int(n)
						}
					}
				}
				for _, id := range oldEPGIDs {
					if res, err := tx.ExecContext(ctx, "DELETE FROM iptv_epg_programs WHERE id = ?", id); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.OldEPGProgramsPruned += int(n)
						}
					}
				}
				if expiredTMDB > 0 {
					if res, err := tx.ExecContext(ctx, "DELETE FROM tmdb_cache WHERE expires_at <= ?", nowUnix); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.ExpiredTMDBCachePruned += int(n)
						}
					}
				}
				var rem int
				if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tmdb_cache").Scan(&rem); err == nil && rem > maxTMDBCacheRows {
					excess := rem - maxTMDBCacheRows
					if res, err := tx.ExecContext(ctx,
						"DELETE FROM tmdb_cache WHERE cache_key IN (SELECT cache_key FROM tmdb_cache ORDER BY expires_at ASC, updated_at ASC LIMIT ?)",
						excess,
					); err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							rep.ExcessTMDBCachePruned += int(n)
						}
					}
				}
				return nil
			})
		}

		rep.CacheCheckpointed, rep.CacheWALTruncated, rep.CacheVacuumed = maintainWALAndRAM(ctx, &m.cacheMu, m.Cache, m.cachePath)
	}

	if m.Main != nil && ctx.Err() == nil {
		m.recordMaintenance(ctx, nowUTC)
	}
	return rep
}

const lastMaintenanceKey = "last_maintenance_unix"

// LastMaintenance reports when Maintain last finished, as stored in the database.
func (m *Manager) LastMaintenance(ctx context.Context) (time.Time, bool) {
	if m == nil || m.Main == nil {
		return time.Time{}, false
	}
	var raw string
	if err := m.Main.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", lastMaintenanceKey).Scan(&raw); err != nil {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(sec, 0).UTC(), true
}

func (m *Manager) recordMaintenance(ctx context.Context, now time.Time) {
	_ = m.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, upsertSchemaMeta, lastMaintenanceKey, strconv.FormatInt(now.UTC().Unix(), 10))
		return err
	})
}
