package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

var (
	ErrAlreadyRunning = errors.New("schedule is already running")
	ErrUnknownTask    = errors.New("task runner not registered")
)

var ValidPresets = map[string]bool{
	"every_5m":  true,
	"every_15m": true,
	"every_30m": true,
	"hourly":    true,
	"every_6h":  true,
	"daily":     true,
	"weekly":    true,
}

type Runner func(ctx context.Context, payload map[string]any) (summary string, skipped bool, err error)

type Schedule struct {
	ID             int64          `json:"id"`
	Task           string         `json:"task"`
	Enabled        bool           `json:"enabled"`
	Preset         string         `json:"preset"`
	AtHour         int            `json:"at_hour"`
	AtMinute       int            `json:"at_minute"`
	Weekday        int            `json:"weekday"`
	Payload        map[string]any `json:"payload"`
	LastRunAt      string         `json:"last_run_at"`
	LastStatus     string         `json:"last_status"`
	LastError      string         `json:"last_error"`
	LastSummary    string         `json:"last_summary"`
	LastDurationMs int64          `json:"last_duration_ms"`
	NextRunAt      string         `json:"next_run_at"`
	RunningUntil   string         `json:"running_until"`
	UpdatedAt      string         `json:"updated_at"`
}

type UpdateInput struct {
	Enabled  *bool          `json:"enabled"`
	Preset   *string        `json:"preset"`
	AtHour   *int           `json:"at_hour"`
	AtMinute *int           `json:"at_minute"`
	Weekday  *int           `json:"weekday"`
	Payload  map[string]any `json:"payload"`
}

type Engine struct {
	dbm      *db.Manager
	bus      *events.Bus
	loc      *time.Location
	now      func() time.Time
	runners  map[string]Runner
	timeouts map[string]time.Duration

	mu       sync.Mutex
	inflight map[string]bool
	wg       sync.WaitGroup
	baseCtx  context.Context
}

func New(dbm *db.Manager, bus *events.Bus, loc *time.Location) *Engine {
	if loc == nil {
		loc = time.Local
	}
	return &Engine{
		dbm:      dbm,
		bus:      bus,
		loc:      loc,
		now:      func() time.Time { return time.Now().UTC() },
		runners:  map[string]Runner{},
		timeouts: map[string]time.Duration{},
		inflight: map[string]bool{},
	}
}

func (e *Engine) SetClock(fn func() time.Time) {
	if fn != nil {
		e.now = fn
	}
}

func (e *Engine) SetLocation(loc *time.Location) {
	if loc != nil {
		e.mu.Lock()
		e.loc = loc
		e.mu.Unlock()
	}
}

func (e *Engine) Location() *time.Location {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.loc
}

// RecomputeCalendarSchedules recalculates next_run_at for daily and weekly tasks in the current location.
func (e *Engine) RecomputeCalendarSchedules(ctx context.Context) error {
	loc := e.Location()
	now := e.now().UTC()
	nowStr := now.Format(time.RFC3339)
	return e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			"SELECT id, preset, at_hour, at_minute, weekday, payload_json, next_run_at FROM schedules WHERE preset IN ('daily', 'weekly')",
		)
		if err != nil {
			return err
		}
		type item struct {
			id         int64
			preset     string
			hour       int
			minute     int
			weekday    int
			payloadRaw string
			nextRunAt  string
		}
		var list []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.preset, &it.hour, &it.minute, &it.weekday, &it.payloadRaw, &it.nextRunAt); err != nil {
				_ = rows.Close()
				return err
			}
			list = append(list, it)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		for _, it := range list {
			payload := map[string]any{}
			if it.payloadRaw != "" {
				_ = json.Unmarshal([]byte(it.payloadRaw), &payload)
			}
			nextStr := nextRunKeepingPlan(it.preset, it.hour, it.minute, it.weekday, payload, it.nextRunAt, now, loc).UTC().Format(time.RFC3339)
			if _, err := tx.ExecContext(ctx, "UPDATE schedules SET next_run_at = ?, updated_at = ? WHERE id = ?", nextStr, nowStr, it.id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (e *Engine) Register(task string, r Runner, timeout time.Duration) {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	e.mu.Lock()
	e.runners[task] = r
	e.timeouts[task] = timeout
	e.mu.Unlock()
}

// SetBaseContext sets the parent context for every task run. Cancelling it (server stop)
// cancels in-flight runs so their child processes are stopped instead of outliving the daemon.
func (e *Engine) SetBaseContext(ctx context.Context) {
	e.mu.Lock()
	e.baseCtx = ctx
	e.mu.Unlock()
}

func (e *Engine) Wait() {
	e.wg.Wait()
}

// NextRun computes the next UTC run time strictly after from, with no catch-up bursts and DST-safe local wall-clock calculation.
func NextRun(preset string, hour, minute, weekday int, from time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	fromUTC := from.UTC()
	switch preset {
	case "every_5m":
		return fromUTC.Add(5 * time.Minute)
	case "every_15m":
		return fromUTC.Add(15 * time.Minute)
	case "every_30m":
		return fromUTC.Add(30 * time.Minute)
	case "hourly":
		return fromUTC.Add(1 * time.Hour)
	case "every_6h":
		return fromUTC.Add(6 * time.Hour)
	case "daily":
		local := fromUTC.In(loc)
		cand := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
		if !cand.After(local) {
			cand = time.Date(local.Year(), local.Month(), local.Day()+1, hour, minute, 0, 0, loc)
		}
		return cand.UTC()
	case "weekly":
		local := fromUTC.In(loc)
		daysAhead := (weekday - int(local.Weekday()) + 7) % 7
		cand := time.Date(local.Year(), local.Month(), local.Day()+daysAhead, hour, minute, 0, 0, loc)
		if !cand.After(local) {
			cand = time.Date(local.Year(), local.Month(), local.Day()+daysAhead+7, hour, minute, 0, 0, loc)
		}
		return cand.UTC()
	default:
		return fromUTC.Add(1 * time.Hour)
	}
}

// payloadPositiveInt extracts a positive integer from a decoded JSON schedule payload.
func payloadPositiveInt(payload map[string]any, key string) (int, bool) {
	if payload == nil {
		return 0, false
	}
	v, ok := payload[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

// NextRunWithPayload computes the next UTC run time, honoring payload["interval_hours"]
// (1..720 hours) when present and otherwise falling back to NextRun(preset, ...).
func NextRunWithPayload(preset string, hour, minute, weekday int, payload map[string]any, from time.Time, loc *time.Location) time.Time {
	if hours, ok := payloadPositiveInt(payload, "interval_hours"); ok && hours >= 1 && hours <= 720 {
		return from.UTC().Add(time.Duration(hours) * time.Hour)
	}
	return NextRun(preset, hour, minute, weekday, from, loc)
}

func payloadInterval(payload map[string]any) (time.Duration, bool) {
	if hours, ok := payloadPositiveInt(payload, "interval_hours"); ok && hours >= 1 && hours <= 720 {
		return time.Duration(hours) * time.Hour, true
	}
	return 0, false
}

// nextRunKeepingPlan is NextRunWithPayload for a schedule that already has a planned run (prevNext):
// an interval schedule stays on that plan, stepping whole intervals until it is after from.
func nextRunKeepingPlan(preset string, hour, minute, weekday int, payload map[string]any, prevNext string, from time.Time, loc *time.Location) time.Time {
	interval, ok := payloadInterval(payload)
	if !ok {
		return NextRun(preset, hour, minute, weekday, from, loc)
	}
	from = from.UTC()
	prev, err := time.Parse(time.RFC3339, prevNext)
	if err != nil || prev.After(from.Add(interval)) {
		return from.Add(interval)
	}
	prev = prev.UTC()
	if prev.After(from) {
		return prev
	}
	return prev.Add((from.Sub(prev)/interval + 1) * interval)
}

// SeedDefaults idempotently ensures the 6 built-in schedules exist without overwriting owner edits.
func (e *Engine) SeedDefaults(ctx context.Context) error {
	now := e.now().UTC()
	nowStr := now.Format(time.RFC3339)
	loc := e.Location()

	type seedRow struct {
		task    string
		enabled int
		preset  string
		hour    int
		minute  int
		weekday int
		payload string
		nextAt  string
	}
	seeds := []seedRow{
		{"disk_sweep", 1, "every_5m", 0, 0, 0, `{}`, nowStr},
		{"swaparr_sweep", 1, "every_15m", 0, 0, 0, `{}`, now.Add(15 * time.Minute).Format(time.RFC3339)},
		{"verified_backup", 1, "daily", 3, 30, 0, `{"keep_last":7,"interval_hours":24}`, NextRun("daily", 3, 30, 0, now, loc).Format(time.RFC3339)},
		{"smart_cleanup", 1, "weekly", 4, 0, 0, `{"dry_run":true,"rule_ids":[]}`, NextRun("weekly", 4, 0, 0, now, loc).Format(time.RFC3339)},
		{"creator_sync", 0, "daily", 5, 0, 0, `{}`, NextRun("daily", 5, 0, 0, now, loc).Format(time.RFC3339)},
		{"missing_hunt", 0, "hourly", 0, 0, 0, `{"dry_run":true,"max_items_per_run":3,"min_retry_hours":6,"max_active_queue":10,"daily_download_gb":0}`, now.Add(time.Hour).Format(time.RFC3339)},
	}

	return e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, s := range seeds {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO schedules (task, enabled, preset, at_hour, at_minute, weekday, payload_json, next_run_at, created_at, updated_at) "+
					"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(task) DO NOTHING",
				s.task, s.enabled, s.preset, s.hour, s.minute, s.weekday, s.payload, s.nextAt, nowStr, nowStr,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// RecoverOnBoot marks any stale 'running' schedules from an unexpected crash as 'interrupted' and clears their leases.
func (e *Engine) RecoverOnBoot(ctx context.Context) error {
	nowStr := e.now().UTC().Format(time.RFC3339)
	return e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE schedules SET last_status = 'interrupted', running_until = '', updated_at = ? WHERE last_status = 'running' OR running_until != ''",
			nowStr,
		)
		return err
	})
}

func (e *Engine) List(ctx context.Context) ([]Schedule, error) {
	rows, err := e.dbm.ReadMain().QueryContext(ctx,
		"SELECT id, task, enabled, preset, at_hour, at_minute, weekday, payload_json, "+
			"last_run_at, last_status, last_error, last_summary, last_duration_ms, next_run_at, running_until, updated_at "+
			"FROM schedules ORDER BY id ASC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (e *Engine) Get(ctx context.Context, id int64) (Schedule, error) {
	row := e.dbm.Main.QueryRowContext(ctx,
		"SELECT id, task, enabled, preset, at_hour, at_minute, weekday, payload_json, "+
			"last_run_at, last_status, last_error, last_summary, last_duration_ms, next_run_at, running_until, updated_at "+
			"FROM schedules WHERE id = ?",
		id,
	)
	return scanSchedule(row)
}

func (e *Engine) Update(ctx context.Context, id int64, in UpdateInput) (Schedule, error) {
	if in.Preset != nil && !ValidPresets[*in.Preset] {
		return Schedule{}, fmt.Errorf("invalid schedule preset %q", *in.Preset)
	}
	if in.AtHour != nil && (*in.AtHour < 0 || *in.AtHour > 23) {
		return Schedule{}, errors.New("at_hour must be 0..23")
	}
	if in.AtMinute != nil && (*in.AtMinute < 0 || *in.AtMinute > 59) {
		return Schedule{}, errors.New("at_minute must be 0..59")
	}
	if in.Weekday != nil && (*in.Weekday < 0 || *in.Weekday > 6) {
		return Schedule{}, errors.New("weekday must be 0..6")
	}
	now := e.now().UTC()
	loc := e.Location()
	err := e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			"SELECT id, task, enabled, preset, at_hour, at_minute, weekday, payload_json, "+
				"last_run_at, last_status, last_error, last_summary, last_duration_ms, next_run_at, running_until, updated_at "+
				"FROM schedules WHERE id = ?",
			id,
		)
		sc, err := scanSchedule(row)
		if err != nil {
			return err
		}
		oldInterval, _ := payloadInterval(sc.Payload)
		if in.Enabled != nil {
			sc.Enabled = *in.Enabled
		}
		if in.Preset != nil {
			sc.Preset = *in.Preset
		}
		if in.AtHour != nil {
			sc.AtHour = *in.AtHour
		}
		if in.AtMinute != nil {
			sc.AtMinute = *in.AtMinute
		}
		if in.Weekday != nil {
			sc.Weekday = *in.Weekday
		}
		if in.Payload != nil {
			if sc.Task == "verified_backup" {
				if rawKL, exists := in.Payload["keep_last"]; exists && rawKL != nil {
					kl, ok := payloadPositiveInt(in.Payload, "keep_last")
					if !ok || kl < 1 || kl > 100 {
						return errors.New("keep_last must be a whole number between 1 and 100")
					}
				}
				if rawIH, exists := in.Payload["interval_hours"]; exists && rawIH != nil {
					ih, ok := payloadPositiveInt(in.Payload, "interval_hours")
					if !ok || ih < 1 || ih > 720 {
						return errors.New("interval_hours must be a whole number between 1 and 720")
					}
				}
			}
			sc.Payload = in.Payload
		}
		next := NextRunWithPayload(sc.Preset, sc.AtHour, sc.AtMinute, sc.Weekday, sc.Payload, now, loc)
		if interval, ok := payloadInterval(sc.Payload); ok && interval == oldInterval {
			next = nextRunKeepingPlan(sc.Preset, sc.AtHour, sc.AtMinute, sc.Weekday, sc.Payload, sc.NextRunAt, now, loc)
		}
		nextAt := next.Format(time.RFC3339)
		rawPayload, _ := json.Marshal(sc.Payload)
		en := 0
		if sc.Enabled {
			en = 1
		}
		_, err = tx.ExecContext(ctx,
			"UPDATE schedules SET enabled=?, preset=?, at_hour=?, at_minute=?, weekday=?, payload_json=?, next_run_at=?, updated_at=? WHERE id=?",
			en, sc.Preset, sc.AtHour, sc.AtMinute, sc.Weekday, string(rawPayload), nextAt, now.Format(time.RFC3339), id,
		)
		return err
	})
	if err != nil {
		return Schedule{}, err
	}
	return e.Get(ctx, id)
}

// HealFutureTimestamps repairs schedule next_run_at or running_until timestamps stranded far in the
// future after a temporary system clock jump or container RTC reset.
func (e *Engine) HealFutureTimestamps(ctx context.Context) int {
	now := e.now().UTC()
	// Stay strictly above the maximum configurable interval_hours (720h = 30 days) so long backup
	// intervals are never mistaken for clock skew.
	maxFutureNext := now.Add(35 * 24 * time.Hour).Format(time.RFC3339)
	maxFutureLease := now.Add(2 * time.Hour).Format(time.RFC3339)

	var suspect int
	if err := e.dbm.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM schedules WHERE (enabled = 1 AND next_run_at > ?) OR (running_until != '' AND running_until > ?)",
		maxFutureNext, maxFutureLease,
	).Scan(&suspect); err != nil || suspect == 0 {
		return 0
	}

	e.mu.Lock()
	loc := e.loc
	e.mu.Unlock()

	healed := 0
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			"SELECT id, preset, at_hour, at_minute, weekday, payload_json, next_run_at, running_until FROM schedules WHERE (enabled = 1 AND next_run_at > ?) OR (running_until != '' AND running_until > ?)",
			maxFutureNext, maxFutureLease,
		)
		if err != nil {
			return err
		}
		type badRow struct {
			id           int64
			preset       string
			atHour       int
			atMinute     int
			weekday      int
			payloadRaw   string
			nextRunAt    string
			runningUntil string
		}
		var bad []badRow
		for rows.Next() {
			var r badRow
			if rows.Scan(&r.id, &r.preset, &r.atHour, &r.atMinute, &r.weekday, &r.payloadRaw, &r.nextRunAt, &r.runningUntil) == nil {
				bad = append(bad, r)
			}
		}
		rows.Close()

		nowStr := now.Format(time.RFC3339)
		for _, r := range bad {
			newNext := r.nextRunAt
			if newNext > maxFutureNext {
				payload := map[string]any{}
				if r.payloadRaw != "" {
					_ = json.Unmarshal([]byte(r.payloadRaw), &payload)
				}
				newNext = NextRunWithPayload(r.preset, r.atHour, r.atMinute, r.weekday, payload, now, loc).Format(time.RFC3339)
			}
			newLease := r.runningUntil
			if newLease != "" && newLease > maxFutureLease {
				newLease = ""
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE schedules SET next_run_at = ?, running_until = ?, updated_at = ? WHERE id = ?",
				newNext, newLease, nowStr, r.id,
			); err == nil {
				healed++
			}
		}
		return nil
	})
	if healed > 0 {
		slog.Warn("scheduler healed future-skewed timestamps", "count", healed)
	}
	return healed
}

// Tick checks for due, enabled, non-running schedules and launches each atomically in its own goroutine.
func (e *Engine) Tick(ctx context.Context) int {
	e.HealFutureTimestamps(ctx)
	nowStr := e.now().UTC().Format(time.RFC3339)
	rows, err := e.dbm.Main.QueryContext(ctx,
		"SELECT id, task FROM schedules WHERE enabled = 1 AND next_run_at <= ? AND (running_until = '' OR running_until < ?) ORDER BY next_run_at ASC",
		nowStr, nowStr,
	)
	if err != nil {
		return 0
	}
	type due struct {
		id   int64
		task string
	}
	var list []due
	for rows.Next() {
		var d due
		if rows.Scan(&d.id, &d.task) == nil {
			list = append(list, d)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0
	}
	rows.Close()

	started := 0
	for _, d := range list {
		if err := e.startOne(ctx, d.id, false); err == nil {
			started++
		}
	}
	return started
}

// RunNow triggers a schedule immediately without altering its recurring next_run_at.
func (e *Engine) RunNow(ctx context.Context, id int64) error {
	return e.startOne(ctx, id, true)
}

func (e *Engine) startOne(ctx context.Context, id int64, manual bool) error {
	sc, err := e.Get(ctx, id)
	if err != nil {
		return err
	}
	e.mu.Lock()
	runner, ok := e.runners[sc.Task]
	timeout := e.timeouts[sc.Task]
	base := e.baseCtx
	if base != nil && base.Err() != nil {
		e.mu.Unlock()
		return base.Err()
	}
	if !ok {
		e.mu.Unlock()
		return ErrUnknownTask
	}
	if e.inflight[sc.Task] {
		e.mu.Unlock()
		return ErrAlreadyRunning
	}
	e.inflight[sc.Task] = true
	e.wg.Add(1)
	e.mu.Unlock()

	now := e.now().UTC()
	nowStr := now.Format(time.RFC3339)
	leaseUntil := now.Add(timeout + time.Minute).Format(time.RFC3339)
	manFlag := 0
	if manual {
		manFlag = 1
	}

	claimed := false
	err = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE schedules SET running_until = ?, last_status = 'running', updated_at = ? "+
				"WHERE id = ? AND (running_until = '' OR running_until < ?) AND (? = 1 OR (enabled = 1 AND next_run_at <= ?))",
			leaseUntil, nowStr, id, nowStr, manFlag, nowStr,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		claimed = n == 1
		return nil
	})
	if err != nil || !claimed {
		e.mu.Lock()
		delete(e.inflight, sc.Task)
		e.mu.Unlock()
		e.wg.Done()
		if err != nil {
			return err
		}
		return ErrAlreadyRunning
	}

	trigger := "schedule"
	if manual {
		trigger = "manual"
	}

	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			delete(e.inflight, sc.Task)
			e.mu.Unlock()
		}()

		startWall := time.Now()
		if base == nil {
			base = context.Background()
		}
		rctx, cancel := context.WithTimeout(base, timeout)
		defer cancel()

		var summary string
		var skipped bool
		var runErr error

		func() {
			defer func() {
				if rec := recover(); rec != nil {
					runErr = fmt.Errorf("panic: %v", rec)
				}
			}()
			summary, skipped, runErr = runner(rctx, sc.Payload)
		}()

		durMs := time.Since(startWall).Milliseconds()
		fin := e.now().UTC()
		status := "ok"
		errStr := ""
		if runErr != nil {
			status = "error"
			errStr = runErr.Error()
		} else if skipped {
			status = "skipped"
		}

		// Re-read current schedule fields inside the write transaction so mid-run user edits
		// to frequency, hour, minute, or weekday are never overwritten by the pre-run snapshot.
		if werr := e.dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
			curPreset, curHour, curMin, curWD, curNext := sc.Preset, sc.AtHour, sc.AtMinute, sc.Weekday, sc.NextRunAt
			var curPayloadRaw string
			_ = tx.QueryRowContext(context.Background(),
				"SELECT preset, at_hour, at_minute, weekday, next_run_at, payload_json FROM schedules WHERE id=?",
				id,
			).Scan(&curPreset, &curHour, &curMin, &curWD, &curNext, &curPayloadRaw)
			curPayload := sc.Payload
			if curPayloadRaw != "" {
				parsed := map[string]any{}
				if json.Unmarshal([]byte(curPayloadRaw), &parsed) == nil {
					curPayload = parsed
				}
			}

			nextRunStr := curNext
			if !manual {
				anchor := now
				if fin.After(anchor) {
					anchor = fin
				}
				nextRunStr = nextRunKeepingPlan(curPreset, curHour, curMin, curWD, curPayload, curNext, anchor, e.Location()).Format(time.RFC3339)
			} else if prevNext, perr := time.Parse(time.RFC3339, curNext); perr == nil && !prevNext.After(fin) {
				// If a scheduled run came due while a manual RunNow was executing, advance next_run_at
				// so the next tick does not immediately launch a back-to-back duplicate run.
				nextRunStr = nextRunKeepingPlan(curPreset, curHour, curMin, curWD, curPayload, curNext, fin, e.Location()).Format(time.RFC3339)
			}
			_, err := tx.ExecContext(context.Background(),
				"UPDATE schedules SET last_run_at=?, last_status=?, last_error=?, last_summary=?, last_duration_ms=?, running_until='', next_run_at=?, updated_at=? WHERE id=?",
				nowStr, status, errStr, summary, durMs, nextRunStr, fin.Format(time.RFC3339), id,
			)
			return err
		}); werr != nil {
			slog.Error("scheduler failed to persist run completion", "task", sc.Task, "id", id, "err", werr)
		}

		if e.bus != nil && (manual || status != "skipped") {
			_, _ = e.bus.Publish(context.Background(), "scheduler.run", map[string]any{
				"task":        sc.Task,
				"status":      status,
				"summary":     summary,
				"error":       errStr,
				"duration_ms": durMs,
				"trigger":     trigger,
			}, "schedule", sc.Task)
		}
	}()
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSchedule(s rowScanner) (Schedule, error) {
	var sc Schedule
	var en int
	var rawPayload string
	if err := s.Scan(
		&sc.ID, &sc.Task, &en, &sc.Preset, &sc.AtHour, &sc.AtMinute, &sc.Weekday, &rawPayload,
		&sc.LastRunAt, &sc.LastStatus, &sc.LastError, &sc.LastSummary, &sc.LastDurationMs,
		&sc.NextRunAt, &sc.RunningUntil, &sc.UpdatedAt,
	); err != nil {
		return Schedule{}, err
	}
	sc.Enabled = en != 0
	sc.Payload = map[string]any{}
	_ = json.Unmarshal([]byte(rawPayload), &sc.Payload)
	return sc, nil
}
