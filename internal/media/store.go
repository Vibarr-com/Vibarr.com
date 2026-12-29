package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/library"
)

var (
	ErrDuplicateActiveTranscode = errors.New("this file already has a queued or running transcode")
	ErrNotQueued                = errors.New("transcode is no longer queued")
)

type TranscodeJob struct {
	ID                int64   `json:"id"`
	JobID             int64   `json:"job_id"`
	RelPath           string  `json:"rel_path"`
	OutputRelPath     string  `json:"output_rel_path"`
	PresetID          string  `json:"preset_id"`
	HWRequest         string  `json:"hw_request"`
	EncoderUsed       string  `json:"encoder_used"`
	AudioStreams      []int   `json:"audio_streams"`
	SubtitleStreams   []int   `json:"subtitle_streams"`
	SampleStartSec    float64 `json:"sample_start_s,omitempty"`
	SampleDurationSec float64 `json:"sample_duration_s,omitempty"`
	ReplaceOriginal   bool    `json:"replace_original"`
	State             string  `json:"state"`
	ProgressPct       float64 `json:"progress_pct"`
	FPS               float64 `json:"fps"`
	Speed             float64 `json:"speed"`
	ETAS              int64   `json:"eta_s"`
	SizeBeforeBytes   int64   `json:"size_before_bytes"`
	SizeAfterBytes    int64   `json:"size_after_bytes"`
	Error             string  `json:"error"`
	Outcome           string  `json:"outcome,omitempty"`
	RequestedBy       int64   `json:"requested_by"`
	StartedAt         string  `json:"started_at"`
	FinishedAt        string  `json:"finished_at"`
	CreatedAt         string  `json:"created_at"`
	UpdatedAt         string  `json:"updated_at"`
}

type StoredOptions struct {
	AudioStreams      []int   `json:"audio_streams,omitempty"`
	SubtitleStreams   []int   `json:"subtitle_streams,omitempty"`
	SampleStartSec    float64 `json:"sample_start_s,omitempty"`
	SampleDurationSec float64 `json:"sample_duration_s,omitempty"`
}

type TranscodeStore struct {
	dbm *db.Manager
}

func NewTranscodeStore(dbm *db.Manager) *TranscodeStore {
	return &TranscodeStore{dbm: dbm}
}

func (s *TranscodeStore) Create(ctx context.Context, relPath, presetID, hwReq string, opts StoredOptions, replaceOrig bool, sizeBefore, requestedBy int64) (TranscodeJob, error) {
	rawOpts, _ := json.Marshal(opts)
	rep := 0
	if replaceOrig {
		rep = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var id int64
	err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			"INSERT INTO transcode_jobs (rel_path, preset_id, hw_request, options_json, replace_original, state, size_before_bytes, requested_by, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?) RETURNING id",
			relPath, presetID, hwReq, string(rawOpts), rep, sizeBefore, requestedBy, now, now,
		).Scan(&id)
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return TranscodeJob{}, ErrDuplicateActiveTranscode
		}
		return TranscodeJob{}, err
	}
	return s.Load(ctx, id)
}

func (s *TranscodeStore) SetJobID(ctx context.Context, id, jobID int64) error {
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE transcode_jobs SET job_id = ? WHERE id = ?", jobID, id)
		return err
	})
}

func (s *TranscodeStore) Load(ctx context.Context, id int64) (TranscodeJob, error) {
	row := s.dbm.Main.QueryRowContext(ctx, selectTCSQL+" WHERE id = ?", id)
	return scanTC(row)
}

func (s *TranscodeStore) List(ctx context.Context, limit int) ([]TranscodeJob, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	rows, err := s.dbm.Main.QueryContext(ctx, selectTCSQL+" ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TranscodeJob{}
	for rows.Next() {
		tj, err := scanTC(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tj)
	}
	return out, rows.Err()
}

// AlreadyConverted reports whether a finished conversion with the same profile made this very file, or,
// when the original is to stay, whether the copy it made from this file is still there.
func (s *TranscodeStore) AlreadyConverted(ctx context.Context, relPath, presetID string, size int64, replaceOrig bool, exists func(rel string) bool) (bool, error) {
	rows, err := s.dbm.Main.QueryContext(ctx,
		"SELECT output_rel_path FROM transcode_jobs WHERE state = 'completed' AND preset_id = ? AND options_json NOT LIKE '%sample_duration_s%' "+
			"AND ((output_rel_path = ? AND size_after_bytes = ?) OR (? = 0 AND rel_path = ? AND replace_original = 0 AND size_before_bytes = ?))",
		presetID, relPath, size, replaceOrig, relPath, size,
	)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var out string
		if err := rows.Scan(&out); err != nil {
			return false, err
		}
		if out == relPath || (out != "" && exists(out)) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *TranscodeStore) MarkRunning(ctx context.Context, id int64, encoder, outRel string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET state='running', encoder_used=?, output_rel_path=?, started_at=?, updated_at=? WHERE id=? AND state='queued'",
			encoder, outRel, now, now, id,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotQueued
		}
		return nil
	})
}

func (s *TranscodeStore) UpdateProgress(ctx context.Context, id int64, p Progress) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET progress_pct=?, fps=?, speed=?, eta_s=?, updated_at=? WHERE id=? AND state='running'",
			p.Pct, p.FPS, p.Speed, p.ETAS, now, id,
		)
		return err
	})
}

func (s *TranscodeStore) MarkCompleted(ctx context.Context, id int64, outRel, encoder string, sizeAfter int64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET state='completed', error='', output_rel_path=?, encoder_used=?, progress_pct=100, eta_s=0, size_after_bytes=?, finished_at=?, updated_at=? WHERE id=? AND state='running'",
			outRel, encoder, sizeAfter, now, now, id,
		)
		return err
	})
}

// MarkRecoveredCompleted finishes a boot-recovered job whose file replacement had already completed
// on disk before the server restarted (after FailStaleRunningOnBoot transitioned it to 'failed').
func (s *TranscodeStore) MarkRecoveredCompleted(ctx context.Context, id int64, outRel, encoder string, sizeAfter int64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET state='completed', error='', output_rel_path=?, encoder_used=?, progress_pct=100, eta_s=0, size_after_bytes=?, finished_at=?, updated_at=? WHERE id=? AND state='failed'",
			outRel, encoder, sizeAfter, now, now, id,
		)
		return err
	})
}

// OutcomeOriginalKept marks a finished job whose result was discarded because it was not smaller.
const OutcomeOriginalKept = "original_kept"

// MarkOriginalKept finishes a job whose result was discarded so the untouched original stays in place.
func (s *TranscodeStore) MarkOriginalKept(ctx context.Context, id int64, note string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET state='completed', error=?, output_rel_path=rel_path, progress_pct=100, eta_s=0, size_after_bytes=size_before_bytes, finished_at=?, updated_at=? WHERE id=? AND state='running'",
			note, now, now, id,
		)
		return err
	})
}

func (s *TranscodeStore) MarkQueued(ctx context.Context, id int64, note string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET state='queued', error=?, updated_at=? WHERE id=? AND state='running'",
			note, now, id,
		)
		return err
	})
}

func (s *TranscodeStore) MarkFailed(ctx context.Context, id int64, errMsg string) error {
	if len(errMsg) > 2048 {
		errMsg = errMsg[len(errMsg)-2048:]
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET state='failed', error=?, finished_at=?, updated_at=? WHERE id=?",
			errMsg, now, now, id,
		)
		return err
	})
}

func (s *TranscodeStore) MarkCancelled(ctx context.Context, id int64) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	changed := false
	err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET state='cancelled', finished_at=?, updated_at=? WHERE id=? AND state IN ('queued','running')",
			now, now, id,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		changed = n > 0
		return nil
	})
	return changed, err
}

// FailStaleRunningOnBoot marks interrupted running rows as failed and returns their (id, job_id, rel_path) so temp files & jobs can be cleaned.
func (s *TranscodeStore) FailStaleRunningOnBoot(ctx context.Context) ([]TranscodeJob, error) {
	rows, err := s.dbm.Main.QueryContext(ctx, selectTCSQL+" WHERE state = 'running'")
	if err != nil {
		return nil, err
	}
	var stale []TranscodeJob
	for rows.Next() {
		if tj, err := scanTC(rows); err == nil {
			stale = append(stale, tj)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if len(stale) == 0 {
		return nil, nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_ = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE transcode_jobs SET state='failed', error='interrupted by restart, re-queue from UI', finished_at=?, updated_at=? WHERE state='running'",
			now, now,
		)
		return err
	})
	return stale, nil
}

// StrandedBackupPaths lists the files of failed replace-original jobs whose error says the original was
// left behind as a backup, so it can be put back on the next start.
func (s *TranscodeStore) StrandedBackupPaths(ctx context.Context) ([]string, error) {
	rows, err := s.dbm.Main.QueryContext(ctx,
		"SELECT DISTINCT rel_path FROM transcode_jobs WHERE state = 'failed' AND replace_original = 1 AND error LIKE ? ORDER BY id DESC LIMIT 200",
		"%"+BackupSuffix+"%",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var rel string
		if err := rows.Scan(&rel); err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	return out, rows.Err()
}

// UpdateLibraryPaths atomically repoints slots, episodes, channel_items, and watch_progress when replace_original=true succeeds.
func (s *TranscodeStore) UpdateLibraryPaths(ctx context.Context, oldRel, newRel string, newSize int64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		// Conversions run in the main library folder; rows of other folders sharing the path are untouched.
		if _, err := tx.ExecContext(ctx, "UPDATE slots AS x SET file_path=?, file_size_bytes=?, updated_at=? WHERE file_path=? AND "+library.OnMainRootSQL("x"), newRel, newSize, now, oldRel); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE episodes AS x SET file_path=?, file_size_bytes=?, updated_at=? WHERE file_path=? AND "+library.OnMainRootSQL("x"), newRel, newSize, now, oldRel); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE channel_items AS x SET file_path=?, updated_at=? WHERE file_path=? AND "+library.OnMainRootSQL("x"), newRel, now, oldRel); err != nil {
			return err
		}
		if newRel != oldRel {
			// A viewer may already have a position under the new name; only the newer of the two is kept.
			if _, err := tx.ExecContext(ctx, `DELETE FROM watch_progress AS x WHERE rel_path=? AND `+library.OnMainRootSQL("x")+`
				AND EXISTS (SELECT 1 FROM watch_progress o WHERE o.user_id=x.user_id AND o.root_id=x.root_id AND o.rel_path=? AND o.updated_at >= x.updated_at)`, newRel, oldRel); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM watch_progress AS x WHERE rel_path=? AND `+library.OnMainRootSQL("x")+`
				AND EXISTS (SELECT 1 FROM watch_progress o WHERE o.user_id=x.user_id AND o.root_id=x.root_id AND o.rel_path=?)`, oldRel, newRel); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE watch_progress AS x SET rel_path=?, updated_at=? WHERE rel_path=? AND "+library.OnMainRootSQL("x"), newRel, now, oldRel); err != nil {
			return err
		}
		return nil
	})
}

const selectTCSQL = "SELECT id, job_id, rel_path, output_rel_path, preset_id, hw_request, encoder_used, options_json, replace_original, state, progress_pct, fps, speed, eta_s, size_before_bytes, size_after_bytes, error, requested_by, started_at, finished_at, created_at, updated_at FROM transcode_jobs"

type tcScanner interface {
	Scan(dest ...any) error
}

func scanTC(s tcScanner) (TranscodeJob, error) {
	var tj TranscodeJob
	var optsRaw string
	var rep int
	if err := s.Scan(
		&tj.ID, &tj.JobID, &tj.RelPath, &tj.OutputRelPath, &tj.PresetID, &tj.HWRequest, &tj.EncoderUsed,
		&optsRaw, &rep, &tj.State, &tj.ProgressPct, &tj.FPS, &tj.Speed, &tj.ETAS,
		&tj.SizeBeforeBytes, &tj.SizeAfterBytes, &tj.Error, &tj.RequestedBy,
		&tj.StartedAt, &tj.FinishedAt, &tj.CreatedAt, &tj.UpdatedAt,
	); err != nil {
		return TranscodeJob{}, err
	}
	tj.ReplaceOriginal = rep != 0
	var opts StoredOptions
	_ = json.Unmarshal([]byte(optsRaw), &opts)
	tj.AudioStreams = opts.AudioStreams
	tj.SubtitleStreams = opts.SubtitleStreams
	tj.SampleStartSec = opts.SampleStartSec
	tj.SampleDurationSec = opts.SampleDurationSec
	if tj.State == "completed" && tj.Error != "" {
		tj.Outcome = OutcomeOriginalKept
	}
	if tj.AudioStreams == nil {
		tj.AudioStreams = []int{}
	}
	if tj.SubtitleStreams == nil {
		tj.SubtitleStreams = []int{}
	}
	return tj, nil
}
