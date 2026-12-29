package indexers

import (
	"context"
	"database/sql"
	"math"
	"sort"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	DefaultLeaderboardDays = 30
	MaxLeaderboardDays     = 180
)

// LeaderboardEntry exposes strictly safe aggregated telemetry for one indexer (never base_url or api_key).
type LeaderboardEntry struct {
	IndexerID      int64   `json:"indexer_id"`
	Name           string  `json:"name"`
	Protocol       string  `json:"protocol"`
	Queries        int64   `json:"queries"`
	Failures       int64   `json:"failures"`
	Grabs          int64   `json:"grabs"`
	Imports        int64   `json:"imports"`
	ImportFails    int64   `json:"import_fails"`
	AvgMs          int64   `json:"avg_ms"`
	WinRatePct     float64 `json:"win_rate_pct"`
	ReliabilityPct float64 `json:"reliability_pct"`
}

type queryStatOutcome struct {
	indexerID int64
	elapsedMS int64
	failed    bool
	counted   bool
}

const upsertIndexerStatSQL = `
INSERT INTO indexer_daily_stats (
	indexer_id, stat_day, queries_count, failures_count, grabs_count, imports_count, import_fails, total_ms, updated_at
)
SELECT id, ?, ?, ?, ?, ?, ?, ?, ?
FROM indexers
WHERE id = ? AND true
ON CONFLICT(indexer_id, stat_day) DO UPDATE SET
	queries_count  = indexer_daily_stats.queries_count  + excluded.queries_count,
	failures_count = indexer_daily_stats.failures_count + excluded.failures_count,
	grabs_count    = indexer_daily_stats.grabs_count    + excluded.grabs_count,
	imports_count  = indexer_daily_stats.imports_count  + excluded.imports_count,
	import_fails   = indexer_daily_stats.import_fails   + excluded.import_fails,
	total_ms       = indexer_daily_stats.total_ms       + excluded.total_ms,
	updated_at     = excluded.updated_at`

func upsertDailyStatTx(ctx context.Context, tx *sql.Tx, indexerID int64, day, now string, queries, failures, grabs, imports, importFails, totalMS int64) error {
	if indexerID <= 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, upsertIndexerStatSQL,
		day, queries, failures, grabs, imports, importFails, max(totalMS, 0), now, indexerID,
	)
	return err
}

func recordQueryOutcomesBatch(ctx context.Context, dbm *db.Manager, outcomes []queryStatOutcome) {
	if dbm == nil || dbm.Main == nil || len(outcomes) == 0 {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	hasCounted := false
	for _, o := range outcomes {
		if o.counted && o.indexerID > 0 {
			hasCounted = true
			break
		}
	}
	if !hasCounted {
		return
	}
	nowUTC := time.Now().UTC()
	day := nowUTC.Format("2006-01-02")
	nowStr := nowUTC.Format(time.RFC3339Nano)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		for _, o := range outcomes {
			if !o.counted || o.indexerID <= 0 {
				continue
			}
			var failInc int64
			if o.failed {
				failInc = 1
			}
			if err := upsertDailyStatTx(wctx, tx, o.indexerID, day, nowStr, 1, failInc, 0, 0, 0, o.elapsedMS); err != nil {
				return err
			}
		}
		return nil
	})
}

// RecordQueryOutcome records a single search query latency and pass/fail count unless ctx was cancelled.
func RecordQueryOutcome(ctx context.Context, dbm *db.Manager, indexerID int64, elapsed time.Duration, failed bool) error {
	if dbm == nil || dbm.Main == nil || indexerID <= 0 {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	nowUTC := time.Now().UTC()
	day := nowUTC.Format("2006-01-02")
	nowStr := nowUTC.Format(time.RFC3339Nano)
	var failInc int64
	if failed {
		failInc = 1
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		return upsertDailyStatTx(wctx, tx, indexerID, day, nowStr, 1, failInc, 0, 0, 0, max(elapsed.Milliseconds(), 0))
	})
}

// RecordGrab increments today's grab count for indexerID when indexerID > 0.
func RecordGrab(ctx context.Context, dbm *db.Manager, indexerID int64) error {
	if dbm == nil || dbm.Main == nil || indexerID <= 0 {
		return nil
	}
	nowUTC := time.Now().UTC()
	day := nowUTC.Format("2006-01-02")
	nowStr := nowUTC.Format(time.RFC3339Nano)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		return upsertDailyStatTx(wctx, tx, indexerID, day, nowStr, 0, 0, 1, 0, 0, 0)
	})
}

// RecordImportOutcome increments today's completed import or failed import count for indexerID when indexerID > 0.
func RecordImportOutcome(ctx context.Context, dbm *db.Manager, indexerID int64, ok bool) error {
	if dbm == nil || dbm.Main == nil || indexerID <= 0 {
		return nil
	}
	nowUTC := time.Now().UTC()
	day := nowUTC.Format("2006-01-02")
	nowStr := nowUTC.Format(time.RFC3339Nano)
	var impInc, failInc int64
	if ok {
		impInc = 1
	} else {
		failInc = 1
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		return upsertDailyStatTx(wctx, tx, indexerID, day, nowStr, 0, 0, 0, impInc, failInc, 0)
	})
}

// RecordDownloadImportOutcome attributes a download row's import success or failure to its originating indexer.
func RecordDownloadImportOutcome(ctx context.Context, dbm *db.Manager, downloadID int64, ok bool) error {
	if dbm == nil || dbm.Main == nil || downloadID <= 0 {
		return nil
	}
	var indexerID int64
	if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COALESCE(indexer_id, 0) FROM downloads WHERE id = ?", downloadID).Scan(&indexerID); err != nil || indexerID <= 0 {
		return nil
	}
	return RecordImportOutcome(ctx, dbm, indexerID, ok)
}

// Leaderboard aggregates daily indexer telemetry over the requested window (1..180 days, default 30).
// It never selects or exposes base_url or api_key.
func Leaderboard(ctx context.Context, dbm *db.Manager, days int) ([]LeaderboardEntry, error) {
	if dbm == nil || dbm.Main == nil {
		return []LeaderboardEntry{}, nil
	}
	if days <= 0 {
		days = DefaultLeaderboardDays
	}
	if days > MaxLeaderboardDays {
		days = MaxLeaderboardDays
	}
	cutoffDay := time.Now().UTC().AddDate(0, 0, -(days - 1)).Format("2006-01-02")

	rows, err := dbm.ReadMain().QueryContext(ctx, `
		SELECT
			i.id,
			i.name,
			i.protocol,
			COALESCE(SUM(s.queries_count), 0),
			COALESCE(SUM(s.failures_count), 0),
			COALESCE(SUM(s.grabs_count), 0),
			COALESCE(SUM(s.imports_count), 0),
			COALESCE(SUM(s.import_fails), 0),
			COALESCE(SUM(s.total_ms), 0)
		FROM indexers i
		LEFT JOIN indexer_daily_stats s ON s.indexer_id = i.id AND s.stat_day >= ?
		GROUP BY i.id, i.name, i.protocol
	`, cutoffDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rawEntry struct {
		LeaderboardEntry
		totalMS int64
	}
	var raw []rawEntry
	var totalGrabs int64
	for rows.Next() {
		var r rawEntry
		if err := rows.Scan(
			&r.IndexerID,
			&r.Name,
			&r.Protocol,
			&r.Queries,
			&r.Failures,
			&r.Grabs,
			&r.Imports,
			&r.ImportFails,
			&r.totalMS,
		); err != nil {
			return nil, err
		}
		totalGrabs += r.Grabs
		raw = append(raw, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]LeaderboardEntry, len(raw))
	for i, r := range raw {
		e := r.LeaderboardEntry
		if e.Queries > 0 {
			e.AvgMs = (r.totalMS + e.Queries/2) / e.Queries
		}
		if totalGrabs > 0 && e.Grabs > 0 {
			e.WinRatePct = roundPct((float64(e.Grabs) / float64(totalGrabs)) * 100.0)
		}
		totalOps := e.Queries + e.Imports + e.ImportFails
		if totalOps > 0 {
			goodQueries := max(e.Queries-e.Failures, 0)
			goodOps := goodQueries + e.Imports
			e.ReliabilityPct = roundPct((float64(goodOps) / float64(totalOps)) * 100.0)
		}
		out[i] = e
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Grabs != out[j].Grabs {
			return out[i].Grabs > out[j].Grabs
		}
		if out[i].Imports != out[j].Imports {
			return out[i].Imports > out[j].Imports
		}
		if out[i].ReliabilityPct != out[j].ReliabilityPct {
			return out[i].ReliabilityPct > out[j].ReliabilityPct
		}
		if out[i].Queries != out[j].Queries {
			return out[i].Queries > out[j].Queries
		}
		return out[i].IndexerID < out[j].IndexerID
	})
	return out, nil
}

func roundPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}
