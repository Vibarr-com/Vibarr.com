package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

// ErrLeaseLost is returned when a worker attempts to heartbeat, complete, fail, or requeue a job
// whose lease was cancelled, expired, or reclaimed by another worker.
var ErrLeaseLost = errors.New("job lease lost or job no longer running")

func newLeaseToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type Job struct {
	ID             int64          `json:"id"`
	Kind           string         `json:"kind"`
	Payload        map[string]any `json:"payload"`
	State          string         `json:"state"`
	Priority       int            `json:"priority"`
	Attempts       int            `json:"attempts"`
	MaxAttempts    int            `json:"max_attempts"`
	RunAfter       string         `json:"run_after"`
	LeaseUntil     *string        `json:"lease_until"`
	LeaseToken     string         `json:"-"`
	IdempotencyKey *string        `json:"idempotency_key"`
	LastError      *string        `json:"last_error"`
	CreatedAt      string         `json:"created_at"`
	UpdatedAt      string         `json:"updated_at"`
}

// jobTimeFormat is fixed-width UTC RFC3339 with zero-padded nanoseconds so SQLite TEXT
// comparisons (run_after <= ?, lease_until < ?) always order identically to instants.
// Variable-width time.RFC3339Nano strips trailing zeros (e.g. ".1Z" > ".101Z" in ASCII!).
const jobTimeFormat = "2006-01-02T15:04:05.000000000Z"

type Queue struct {
	db *db.Manager
	// leasePrefix starts every lease token this queue issues, so a lease can be told apart from
	// one left behind by an earlier run.
	leasePrefix string
}

func NewQueue(dbm *db.Manager) *Queue {
	return &Queue{db: dbm, leasePrefix: newLeaseToken()[:16] + "."}
}

func (q *Queue) issueLeaseToken() string {
	if q.leasePrefix == "" {
		return newLeaseToken()
	}
	return q.leasePrefix + newLeaseToken()
}

func (q *Queue) ReclaimExpiredLeases(ctx context.Context) (int64, error) {
	now := time.Now().UTC().Format(jobTimeFormat)
	// Fast read-only pre-check keeps idle sweeps strictly zero-write when no leases have expired.
	var one int
	if err := q.db.Main.QueryRowContext(
		ctx,
		"SELECT 1 FROM jobs WHERE state = 'running' AND lease_until IS NOT NULL AND lease_until < ? LIMIT 1",
		now,
	).Scan(&one); err != nil {
		if err == sql.ErrNoRows {
			return 0, nil
		}
		return 0, err
	}
	var reclaimed int64
	err := q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// Fail expired jobs that already reached max_attempts instead of re-queueing them in a loop.
		res, err := tx.ExecContext(
			ctx,
			"UPDATE jobs SET state = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'queued' END, "+
				"lease_until = NULL, lease_token = '', "+
				"idempotency_key = CASE WHEN attempts >= max_attempts THEN NULL ELSE idempotency_key END, "+
				"last_error = CASE WHEN attempts >= max_attempts THEN COALESCE(NULLIF(last_error, ''), 'job lease expired after maximum attempts') ELSE last_error END, "+
				"updated_at = ? "+
				"WHERE state = 'running' AND lease_until IS NOT NULL AND lease_until < ?",
			now, now,
		)
		if err != nil {
			return err
		}
		reclaimed, err = res.RowsAffected()
		return err
	})
	return reclaimed, err
}

func (q *Queue) Enqueue(ctx context.Context, kind string, payload map[string]any, priority int, idempotencyKey string) (Job, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return Job{}, err
	}
	now := time.Now().UTC().Format(jobTimeFormat)

	var out Job
	err = q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if idempotencyKey != "" {
			row := tx.QueryRowContext(ctx, selectJobSQL+" WHERE idempotency_key = ?", idempotencyKey)
			if existing, scanErr := scanJob(row); scanErr == nil {
				out = existing
				return nil
			}
		}
		var idem sql.NullString
		if idempotencyKey != "" {
			idem = sql.NullString{String: idempotencyKey, Valid: true}
		}
		row := tx.QueryRowContext(
			ctx,
			"INSERT INTO jobs (kind, payload_json, state, priority, attempts, max_attempts, run_after, idempotency_key, created_at, updated_at) "+
				"VALUES (?, ?, 'queued', ?, 0, 3, ?, ?, ?, ?) RETURNING "+jobCols,
			kind, string(raw), priority, now, idem, now, now,
		)
		var scanErr error
		out, scanErr = scanJob(row)
		return scanErr
	})
	return out, err
}

func (q *Queue) List(ctx context.Context, limit int) ([]Job, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := q.db.ReadMain().QueryContext(ctx, selectJobSQL+" ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ClaimNext atomically claims the highest-priority ready queued job with a lease.
func (q *Queue) ClaimNext(ctx context.Context, leaseSeconds int) (*Job, error) {
	return q.ClaimNextKinds(ctx, leaseSeconds, "")
}

// ClaimNextKinds atomically claims the next ready job optionally filtered by kind SQL LIKE prefix
// (includeLike, e.g. "channel.%") or excluding one or more prefixes (excludeLike, e.g. "channel.%", "media.transcode").
func (q *Queue) ClaimNextKinds(ctx context.Context, leaseSeconds int, includeLike string, excludeLike ...string) (*Job, error) {
	if leaseSeconds <= 0 {
		leaseSeconds = 60
	}
	now := time.Now().UTC()
	nowStr := now.Format(jobTimeFormat)
	leaseUntil := now.Add(time.Duration(leaseSeconds) * time.Second).Format(jobTimeFormat)

	where := " WHERE state = 'queued' AND run_after <= ?"
	args := []any{nowStr}
	if includeLike != "" {
		where += " AND kind LIKE ?"
		args = append(args, includeLike)
	}
	for _, ex := range excludeLike {
		if ex != "" {
			where += " AND kind NOT LIKE ?"
			args = append(args, ex)
		}
	}

	// Fast read-only pre-check avoids opening a SQLite BEGIN IMMEDIATE write transaction every 3-4s when idle.
	var hasReady int
	if err := q.db.ReadMain().QueryRowContext(ctx, "SELECT 1 FROM jobs"+where+" LIMIT 1", args...).Scan(&hasReady); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	var claimed *Job
	err := q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			selectJobSQL+where+" ORDER BY priority DESC, id ASC LIMIT 1",
			args...,
		)
		j, err := scanJob(row)
		if err != nil {
			if err == sql.ErrNoRows {
				return nil
			}
			return err
		}
		token := q.issueLeaseToken()
		_, err = tx.ExecContext(ctx,
			"UPDATE jobs SET state = 'running', attempts = attempts + 1, lease_until = ?, lease_token = ?, updated_at = ? WHERE id = ?",
			leaseUntil, token, nowStr, j.ID,
		)
		if err != nil {
			return err
		}
		j.State = "running"
		j.Attempts++
		j.LeaseToken = token
		claimed = &j
		return nil
	})
	return claimed, err
}

// HeartbeatWithLease extends the lease only if the job is still running and (when leaseToken is non-empty) owned by leaseToken.
func (q *Queue) HeartbeatWithLease(ctx context.Context, id int64, leaseToken string, leaseSeconds int) error {
	if leaseSeconds <= 0 {
		leaseSeconds = 900
	}
	now := time.Now().UTC()
	nowStr := now.Format(jobTimeFormat)
	leaseUntil := now.Add(time.Duration(leaseSeconds) * time.Second).Format(jobTimeFormat)
	return q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var (
			res sql.Result
			err error
		)
		if leaseToken != "" {
			res, err = tx.ExecContext(ctx,
				"UPDATE jobs SET lease_until = ?, updated_at = ? WHERE id = ? AND state = 'running' AND lease_token = ?",
				leaseUntil, nowStr, id, leaseToken,
			)
		} else {
			res, err = tx.ExecContext(ctx,
				"UPDATE jobs SET lease_until = ?, updated_at = ? WHERE id = ? AND state = 'running'",
				leaseUntil, nowStr, id,
			)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

// RequeueAfterWithLease returns a running job to queued only if still owned by leaseToken (when non-empty).
func (q *Queue) RequeueAfterWithLease(ctx context.Context, id int64, leaseToken string, delay time.Duration, reason string) error {
	now := time.Now().UTC()
	nowStr := now.Format(jobTimeFormat)
	runAfter := now.Add(delay).Format(jobTimeFormat)
	return q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var (
			res sql.Result
			err error
		)
		if leaseToken != "" {
			res, err = tx.ExecContext(ctx,
				"UPDATE jobs SET state = 'queued', attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END, lease_until = NULL, lease_token = '', run_after = ?, last_error = ?, updated_at = ? WHERE id = ? AND state = 'running' AND lease_token = ?",
				runAfter, reason, nowStr, id, leaseToken,
			)
		} else {
			res, err = tx.ExecContext(ctx,
				"UPDATE jobs SET state = 'queued', attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END, lease_until = NULL, lease_token = '', run_after = ?, last_error = ?, updated_at = ? WHERE id = ? AND state NOT IN ('cancelled', 'completed', 'failed')",
				runAfter, reason, nowStr, id,
			)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

func (q *Queue) Complete(ctx context.Context, id int64) error {
	return q.CompleteWithLease(ctx, id, "")
}

// CompleteWithLease marks a job completed only if it has not been cancelled/terminated, and (when leaseToken is non-empty)
// only if the job is still running under leaseToken.
func (q *Queue) CompleteWithLease(ctx context.Context, id int64, leaseToken string) error {
	now := time.Now().UTC().Format(jobTimeFormat)
	return q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var (
			res sql.Result
			err error
		)
		if leaseToken != "" {
			res, err = tx.ExecContext(ctx,
				"UPDATE jobs SET state = 'completed', lease_until = NULL, lease_token = '', idempotency_key = NULL, updated_at = ? WHERE id = ? AND state = 'running' AND lease_token = ?",
				now, id, leaseToken,
			)
		} else {
			res, err = tx.ExecContext(ctx,
				"UPDATE jobs SET state = 'completed', lease_until = NULL, lease_token = '', idempotency_key = NULL, updated_at = ? WHERE id = ? AND state NOT IN ('cancelled', 'completed', 'failed')",
				now, id,
			)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

// FailWithLease records a job failure only if still owned by leaseToken (when non-empty) and not already cancelled/terminal.
// Transient retries back off exponentially (15s, 30s, 60s, ..., capped at 5m) so brief outages do not exhaust all attempts immediately.
func (q *Queue) FailWithLease(ctx context.Context, id int64, leaseToken, errMsg string) error {
	nowTime := time.Now().UTC()
	now := nowTime.Format(jobTimeFormat)
	return q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var attempts, maxAttempts int
		var qerr error
		if leaseToken != "" {
			qerr = tx.QueryRowContext(ctx,
				"SELECT attempts, max_attempts FROM jobs WHERE id = ? AND state = 'running' AND lease_token = ?",
				id, leaseToken,
			).Scan(&attempts, &maxAttempts)
		} else {
			qerr = tx.QueryRowContext(ctx,
				"SELECT attempts, max_attempts FROM jobs WHERE id = ? AND state NOT IN ('cancelled', 'completed', 'failed')",
				id,
			).Scan(&attempts, &maxAttempts)
		}
		if errors.Is(qerr, sql.ErrNoRows) {
			return ErrLeaseLost
		}
		if qerr != nil {
			return qerr
		}

		nextState := "queued"
		runAfter := now
		clearIdem := false
		if attempts >= maxAttempts {
			nextState = "failed"
			clearIdem = true
		} else {
			shift := attempts - 1
			if shift < 0 {
				shift = 0
			}
			if shift > 6 {
				shift = 6
			}
			backoff := 15 * time.Second << shift
			if backoff > 5*time.Minute {
				backoff = 5 * time.Minute
			}
			runAfter = nowTime.Add(backoff).Format(jobTimeFormat)
		}

		var (
			res sql.Result
			err error
		)
		if leaseToken != "" {
			if clearIdem {
				res, err = tx.ExecContext(ctx,
					"UPDATE jobs SET state = ?, lease_until = NULL, lease_token = '', idempotency_key = NULL, last_error = ?, updated_at = ? WHERE id = ? AND state = 'running' AND lease_token = ?",
					nextState, errMsg, now, id, leaseToken,
				)
			} else {
				res, err = tx.ExecContext(ctx,
					"UPDATE jobs SET state = ?, run_after = ?, lease_until = NULL, lease_token = '', last_error = ?, updated_at = ? WHERE id = ? AND state = 'running' AND lease_token = ?",
					nextState, runAfter, errMsg, now, id, leaseToken,
				)
			}
		} else {
			if clearIdem {
				res, err = tx.ExecContext(ctx,
					"UPDATE jobs SET state = ?, lease_until = NULL, lease_token = '', idempotency_key = NULL, last_error = ?, updated_at = ? WHERE id = ? AND state NOT IN ('cancelled', 'completed', 'failed')",
					nextState, errMsg, now, id,
				)
			} else {
				res, err = tx.ExecContext(ctx,
					"UPDATE jobs SET state = ?, run_after = ?, lease_until = NULL, lease_token = '', last_error = ?, updated_at = ? WHERE id = ? AND state NOT IN ('cancelled', 'completed', 'failed')",
					nextState, runAfter, errMsg, now, id,
				)
			}
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

// FailTerminal immediately transitions a job to terminal 'failed' without retrying (avoids wasting hours retrying deterministic transcode errors).
func (q *Queue) FailTerminal(ctx context.Context, id int64, errMsg string) error {
	return q.FailTerminalWithLease(ctx, id, "", errMsg)
}

// FailTerminalWithLease immediately marks a job failed only if still owned by leaseToken (when non-empty) and not already cancelled/terminal.
func (q *Queue) FailTerminalWithLease(ctx context.Context, id int64, leaseToken, errMsg string) error {
	now := time.Now().UTC().Format(jobTimeFormat)
	return q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var (
			res sql.Result
			err error
		)
		if leaseToken != "" {
			res, err = tx.ExecContext(ctx,
				"UPDATE jobs SET state = 'failed', lease_until = NULL, lease_token = '', idempotency_key = NULL, last_error = ?, updated_at = ? WHERE id = ? AND state = 'running' AND lease_token = ?",
				errMsg, now, id, leaseToken,
			)
		} else {
			res, err = tx.ExecContext(ctx,
				"UPDATE jobs SET state = 'failed', lease_until = NULL, lease_token = '', idempotency_key = NULL, last_error = ?, updated_at = ? WHERE id = ? AND state NOT IN ('cancelled', 'completed', 'failed')",
				errMsg, now, id,
			)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

// FailStaleBootJob terminally fails a job an earlier run left unfinished, so it is not rerun by
// surprise. A job running under a lease this queue issued belongs to a live worker: it is left
// alone and ErrLeaseLost is returned.
func (q *Queue) FailStaleBootJob(ctx context.Context, id int64, errMsg string) error {
	now := time.Now().UTC().Format(jobTimeFormat)
	return q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE jobs SET state = 'failed', lease_until = NULL, lease_token = '', idempotency_key = NULL, last_error = ?, updated_at = ? "+
				"WHERE id = ? AND state NOT IN ('cancelled', 'completed', 'failed') "+
				"AND NOT (state = 'running' AND ? != '' AND substr(lease_token, 1, length(?)) = ?)",
			errMsg, now, id, q.leasePrefix, q.leasePrefix, q.leasePrefix,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

// Cancel marks a queued or running job as 'cancelled' and clears its lease and idempotency key.
// Terminal jobs (completed, failed, cancelled) are left untouched.
func (q *Queue) Cancel(ctx context.Context, id int64) error {
	now := time.Now().UTC().Format(jobTimeFormat)
	return q.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE jobs SET state = 'cancelled', lease_until = NULL, lease_token = '', idempotency_key = NULL, updated_at = ? WHERE id = ? AND state NOT IN ('completed', 'failed', 'cancelled')",
			now, id,
		)
		return err
	})
}

const jobCols = "id, kind, payload_json, state, priority, attempts, max_attempts, run_after, lease_until, lease_token, idempotency_key, last_error, created_at, updated_at"
const selectJobSQL = "SELECT " + jobCols + " FROM jobs"

type scanner interface {
	Scan(dest ...any) error
}

func scanJob(s scanner) (Job, error) {
	var j Job
	var payloadJSON string
	var lease, idem, lastErr sql.NullString
	if err := s.Scan(
		&j.ID, &j.Kind, &payloadJSON, &j.State, &j.Priority,
		&j.Attempts, &j.MaxAttempts, &j.RunAfter,
		&lease, &j.LeaseToken, &idem, &lastErr, &j.CreatedAt, &j.UpdatedAt,
	); err != nil {
		return Job{}, err
	}
	_ = json.Unmarshal([]byte(payloadJSON), &j.Payload)
	if j.Payload == nil {
		j.Payload = map[string]any{}
	}
	if lease.Valid {
		j.LeaseUntil = &lease.String
	}
	if idem.Valid {
		j.IdempotencyKey = &idem.String
	}
	if lastErr.Valid {
		j.LastError = &lastErr.String
	}
	return j, nil
}
