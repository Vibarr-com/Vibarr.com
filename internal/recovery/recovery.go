// Package recovery finds a replacement release for a download that failed, so a wanted movie or
// episode does not stay missing until someone notices.
package recovery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/indexers"
)

// AutoRetrySettingKey is the general setting that switches the automatic sweep on. It is off until
// the owner turns it on.
const AutoRetrySettingKey = "failed_download_auto_retry"

const (
	// sweepInterval is how often the automatic sweep looks for failed downloads.
	sweepInterval = 5 * time.Minute
	// sweepTimeout bounds one sweep, searches included.
	sweepTimeout = 4 * time.Minute
	// maxPerSweep caps how many failed downloads one sweep searches a replacement for.
	maxPerSweep = 3
	// coolDown is how long a download must have been failed before the sweep touches it.
	coolDown = 10 * time.Minute
	// lookBack is how far back the sweep looks; older failures are left for the owner.
	lookBack = 24 * time.Hour
	// maxTargetAttempts caps automatic replacement searches for one movie version or episode per attemptWindow.
	maxTargetAttempts = 3
	attemptWindow     = 24 * time.Hour
	// maxGrabTries is how many ranked releases one attempt offers to the download clients.
	maxGrabTries = 3
	searchPause  = 2 * time.Second
)

const (
	OriginAutomatic = "automatic"
	OriginManual    = "manual"

	OutcomeGrabbed   = "grabbed"
	OutcomeNoRelease = "no_release"
	OutcomeError     = "error"
	OutcomeSkipped   = "skipped"
)

var (
	ErrNotFailed       = errors.New("only a failed or blocked download can be replaced")
	ErrNoTarget        = errors.New("this download is not linked to a movie or episode in the library")
	ErrTargetSatisfied = errors.New("this title is already in the library or downloading")
)

// Hunter is the part of the release search this package uses.
type Hunter interface {
	SearchMovie(ctx context.Context, movieID, slotID int64) (hunt.SearchOutcome, error)
	SearchEpisode(ctx context.Context, titleID, epID int64, profileID string) (hunt.SearchOutcome, error)
	GrabMovie(ctx context.Context, movieID, slotID int64, candidateID string, force bool) (hunt.GrabResult, error)
	GrabEpisode(ctx context.Context, titleID, epID int64, candidateID string, force bool) (hunt.GrabResult, error)
}

type eventPublisher interface {
	Publish(ctx context.Context, eventType string, data map[string]any, entityKind, entityID string) (events.Event, error)
}

// Attempt is the recorded result of one replacement search.
type Attempt struct {
	DownloadID    int64  `json:"download_id"`
	FailedRelease string `json:"failed_release"`
	Origin        string `json:"origin"`
	Outcome       string `json:"outcome"`
	Detail        string `json:"detail,omitempty"`
	Release       string `json:"release,omitempty"`
	NewDownloadID int64  `json:"new_download_id,omitempty"`
}

// SweepReport summarises one automatic sweep.
type SweepReport struct {
	Enabled  bool      `json:"enabled"`
	Attempts []Attempt `json:"attempts"`
}

type targetLockKey struct {
	kind hunt.TargetKind
	id   int64
}

type refMutex struct {
	mu   sync.Mutex
	refs int
}

type Service struct {
	db          *db.Manager
	hunt        Hunter
	events      eventPublisher
	now         func() time.Time
	pause       time.Duration
	targetMu    sync.Mutex
	targetLocks map[targetLockKey]*refMutex
}

func (s *Service) lockTarget(kind hunt.TargetKind, id int64) func() {
	key := targetLockKey{kind: kind, id: id}
	s.targetMu.Lock()
	if s.targetLocks == nil {
		s.targetLocks = make(map[targetLockKey]*refMutex)
	}
	rm := s.targetLocks[key]
	if rm == nil {
		rm = &refMutex{}
		s.targetLocks[key] = rm
	}
	rm.refs++
	s.targetMu.Unlock()

	rm.mu.Lock()
	return func() {
		rm.mu.Unlock()
		s.targetMu.Lock()
		rm.refs--
		if rm.refs == 0 {
			delete(s.targetLocks, key)
		}
		s.targetMu.Unlock()
	}
}

func NewService(dbm *db.Manager, h Hunter, ev eventPublisher) *Service {
	return &Service{db: dbm, hunt: h, events: ev, now: func() time.Time { return time.Now().UTC() }, pause: searchPause}
}

type failedDownload struct {
	id        int64
	titleID   int64
	slotID    int64
	episodeID int64
	release   string
	state     string
	lastError string
}

func (f failedDownload) targetKind() hunt.TargetKind {
	if f.slotID > 0 {
		return hunt.TargetMovieSlot
	}
	return hunt.TargetEpisode
}

func (f failedDownload) targetID() int64 {
	if f.slotID > 0 {
		return f.slotID
	}
	return f.episodeID
}

// Run sweeps on a timer until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sctx, cancel := context.WithTimeout(ctx, sweepTimeout)
			s.Sweep(sctx)
			cancel()
		}
	}
}

// Sweep searches a replacement for recently failed downloads when the owner has switched the
// automatic retry on. Each failed download is handled once, at most maxPerSweep per sweep, and a
// movie version or episode gets at most maxTargetAttempts automatic searches per attemptWindow.
func (s *Service) Sweep(ctx context.Context) SweepReport {
	rep := SweepReport{Attempts: []Attempt{}}
	if !s.db.GeneralBool(ctx, AutoRetrySettingKey, false) {
		return rep
	}
	rep.Enabled = true
	now := s.now()
	pending, err := s.pendingFailures(ctx, now)
	if err != nil {
		return rep
	}
	huntCtx := indexers.WithAutoHuntOnly(ctx)
	for i, f := range pending {
		if ctx.Err() != nil {
			break
		}
		if i > 0 && s.pause > 0 {
			select {
			case <-ctx.Done():
				return rep
			case <-time.After(s.pause):
			}
		}
		att := Attempt{DownloadID: f.id, FailedRelease: f.release, Origin: OriginAutomatic}
		unlock := s.lockTarget(f.targetKind(), f.targetID())
		reason, skipErr := s.skipReason(ctx, f, now)
		if skipErr != nil {
			unlock()
			slog.Warn("recovery sweep deferred due to database error", "download_id", f.id, "error", skipErr)
			continue
		}
		if reason != "" {
			att.Outcome, att.Detail = OutcomeSkipped, reason
		} else {
			s.replace(huntCtx, f, &att)
			// A search cut short by shutdown or the sweep deadline is not an attempt, so the next
			// sweep repeats it. One that used up a whole sweep alone is recorded, or it would
			// hold up every later download.
			usedWholeSweep := i == 0 && errors.Is(ctx.Err(), context.DeadlineExceeded)
			if ctx.Err() != nil && att.Outcome != OutcomeGrabbed && !usedWholeSweep {
				unlock()
				break
			}
		}
		s.record(ctx, f, att)
		unlock()
		rep.Attempts = append(rep.Attempts, att)
	}
	return rep
}

// SearchAgain looks for a different release for one failed or blocked download and sends the best
// accepted one to a download client. It never picks a release that already failed for the same
// movie version or episode, and never one on the blocklist.
func (s *Service) SearchAgain(ctx context.Context, downloadID int64) (Attempt, error) {
	f, err := s.loadFailure(ctx, downloadID)
	if err != nil {
		return Attempt{}, err
	}
	if f.state != "failed" && f.state != "blocked" {
		return Attempt{}, ErrNotFailed
	}
	if f.titleID <= 0 || f.targetID() <= 0 {
		return Attempt{}, ErrNoTarget
	}
	unlock := s.lockTarget(f.targetKind(), f.targetID())
	defer unlock()
	reason, err := s.targetBlocker(ctx, f)
	if err != nil {
		return Attempt{}, err
	}
	if reason != "" {
		return Attempt{}, fmt.Errorf("%w: %s", ErrTargetSatisfied, reason)
	}
	att := Attempt{DownloadID: f.id, FailedRelease: f.release, Origin: OriginManual}
	s.replace(ctx, f, &att)
	if att.Outcome == OutcomeSkipped {
		return Attempt{}, fmt.Errorf("%w: %s", ErrTargetSatisfied, att.Detail)
	}
	s.record(ctx, f, att)
	return att, nil
}

func (s *Service) loadFailure(ctx context.Context, id int64) (failedDownload, error) {
	f := failedDownload{id: id}
	err := s.db.Main.QueryRowContext(ctx,
		"SELECT COALESCE(title_id, 0), COALESCE(slot_id, 0), COALESCE(episode_id, 0), release_title, state, COALESCE(last_error, '') FROM downloads WHERE id = ?", id,
	).Scan(&f.titleID, &f.slotID, &f.episodeID, &f.release, &f.state, &f.lastError)
	return f, err
}

// pendingFailures lists failed downloads the sweep has not handled yet, oldest first. The cursor is
// closed before the caller runs any other query.
func (s *Service) pendingFailures(ctx context.Context, now time.Time) ([]failedDownload, error) {
	rows, err := s.db.Main.QueryContext(ctx, `
		SELECT d.id, COALESCE(d.title_id, 0), COALESCE(d.slot_id, 0), COALESCE(d.episode_id, 0), d.release_title, d.state, COALESCE(d.last_error, '')
		FROM downloads d
		WHERE d.state IN ('failed', 'blocked')
		  AND COALESCE(d.local_fault, 0) = 0
		  AND d.title_id IS NOT NULL
		  AND (COALESCE(d.slot_id, 0) > 0 OR COALESCE(d.episode_id, 0) > 0)
		  AND d.updated_at >= ? AND d.updated_at <= ?
		  AND NOT EXISTS (SELECT 1 FROM download_recovery_attempts a WHERE a.download_id = d.id)
		ORDER BY d.updated_at ASC, d.id ASC
		LIMIT ?`,
		now.Add(-lookBack).Format(time.RFC3339Nano), now.Add(-coolDown).Format(time.RFC3339Nano), maxPerSweep)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []failedDownload
	for rows.Next() {
		var f failedDownload
		if err := rows.Scan(&f.id, &f.titleID, &f.slotID, &f.episodeID, &f.release, &f.state, &f.lastError); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// skipReason explains why the sweep leaves a failed download alone, or "" when it may be replaced.
// Transient database errors are returned as err so callers retry on a later sweep instead of
// recording a permanent skip.
func (s *Service) skipReason(ctx context.Context, f failedDownload, now time.Time) (string, error) {
	reason, err := s.targetBlocker(ctx, f)
	if err != nil {
		return "", err
	}
	if reason != "" {
		return reason, nil
	}
	var monitored int
	if err := s.db.Main.QueryRowContext(ctx, "SELECT monitored FROM titles WHERE id = ?", f.titleID).Scan(&monitored); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "the title is not monitored", nil
		}
		return "", err
	}
	if monitored == 0 {
		return "the title is not monitored", nil
	}
	if downloads.RemovedByOwner(f.lastError) {
		// Removing a download by hand is not a failure; only removing and blocking it asks for another release.
		var blocked int
		if err := s.db.Main.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM release_blocklist WHERE lower(trim(release_title)) = lower(?)", strings.TrimSpace(f.release),
		).Scan(&blocked); err != nil {
			return "", err
		}
		if blocked == 0 {
			return "the download was removed by hand", nil
		}
	}
	var recent int
	if err := s.db.Main.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM download_recovery_attempts WHERE target_kind = ? AND target_id = ? AND origin = ? AND outcome != ? AND created_at >= ?",
		string(f.targetKind()), f.targetID(), OriginAutomatic, OutcomeSkipped, now.Add(-attemptWindow).Format(time.RFC3339Nano),
	).Scan(&recent); err != nil {
		return "", err
	}
	if recent >= maxTargetAttempts {
		return fmt.Sprintf("already searched %d times in the last %d hours", recent, int(attemptWindow.Hours())), nil
	}
	return "", nil
}

// targetBlocker reports why the movie version or episode needs no new download, or "".
func (s *Service) targetBlocker(ctx context.Context, f failedDownload) (string, error) {
	table, column := "slots", "slot_id"
	if f.targetKind() == hunt.TargetEpisode {
		table, column = "episodes", "episode_id"
	}
	var status string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT status FROM "+table+" WHERE id = ? AND title_id = ?", f.targetID(), f.titleID).Scan(&status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "the movie version or episode no longer exists", nil
		}
		return "", err
	}
	if status == "available" {
		return "it is already in the library", nil
	}
	if status == "grabbed" {
		return "another download for it is already in progress", nil
	}
	var active int
	if err := s.db.Main.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM downloads WHERE "+column+" = ? AND state NOT IN ('imported', 'failed', 'blocked')", f.targetID(),
	).Scan(&active); err != nil {
		return "", err
	}
	if active > 0 {
		return "another download for it is already in progress", nil
	}
	if f.targetKind() == hunt.TargetEpisode {
		var packActive int
		if err := s.db.Main.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM downloads WHERE title_id = ? AND COALESCE(slot_id, 0) = 0 AND COALESCE(episode_id, 0) = 0 AND state NOT IN ('imported', 'failed', 'blocked')",
			f.titleID,
		).Scan(&packActive); err != nil {
			return "", err
		}
		if packActive > 0 {
			return "a season pack download for this series is already in progress", nil
		}
	}
	return "", nil
}

// failedReleases returns the lower-cased titles of every release that already failed for the target.
func (s *Service) failedReleases(ctx context.Context, f failedDownload) map[string]bool {
	column := "slot_id"
	if f.targetKind() == hunt.TargetEpisode {
		column = "episode_id"
	}
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(f.release)): true}
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT release_title FROM downloads WHERE "+column+" = ? AND state IN ('failed', 'blocked') ORDER BY id DESC LIMIT 200", f.targetID())
	if err != nil {
		slog.Warn("could not load earlier failed releases for recovery target", "download_id", f.id, "error", err)
		return seen
	}
	defer rows.Close()
	for rows.Next() {
		var title string
		if rows.Scan(&title) == nil {
			seen[strings.ToLower(strings.TrimSpace(title))] = true
		}
	}
	return seen
}

// replace searches for the target of a failed download and grabs the best release that has not
// already failed for it, filling in att.
func (s *Service) replace(ctx context.Context, f failedDownload, att *Attempt) {
	already := s.failedReleases(ctx, f)
	var (
		out hunt.SearchOutcome
		err error
	)
	if f.targetKind() == hunt.TargetMovieSlot {
		out, err = s.hunt.SearchMovie(ctx, f.titleID, f.slotID)
	} else {
		out, err = s.hunt.SearchEpisode(ctx, f.titleID, f.episodeID, "")
	}
	if err != nil {
		att.Outcome, att.Detail = OutcomeError, downloads.RedactError(err)
		return
	}
	tries := 0
	var lastErr error
	for _, c := range out.Candidates {
		if !c.Accepted || c.Blocklisted || already[strings.ToLower(strings.TrimSpace(c.ReleaseTitle))] {
			continue
		}
		if tries >= maxGrabTries {
			break
		}
		tries++
		// The search takes a while; another search for the same target (the automatic sweep or a
		// second manual one) may have grabbed a release meanwhile, so check again right before grabbing.
		if reason, berr := s.targetBlocker(ctx, f); berr != nil {
			att.Outcome, att.Detail = OutcomeError, downloads.RedactError(berr)
			return
		} else if reason != "" {
			att.Outcome, att.Detail = OutcomeSkipped, reason
			return
		}
		var res hunt.GrabResult
		if f.targetKind() == hunt.TargetMovieSlot {
			res, err = s.hunt.GrabMovie(ctx, f.titleID, f.slotID, c.ID, false)
		} else {
			res, err = s.hunt.GrabEpisode(ctx, f.titleID, f.episodeID, c.ID, false)
		}
		if err != nil {
			lastErr = err
			if errors.Is(err, downloads.ErrDuplicateDownload) {
				break
			}
			continue
		}
		att.Outcome, att.Release, att.NewDownloadID = OutcomeGrabbed, res.Download.ReleaseTitle, res.Download.ID
		return
	}
	if lastErr != nil {
		att.Outcome, att.Detail = OutcomeError, downloads.RedactError(lastErr)
		return
	}
	att.Outcome, att.Detail = OutcomeNoRelease, "no other accepted release was found"
}

// record stores the attempt (one row per failed download; a later manual search replaces it) and
// publishes it to the activity log.
func (s *Service) record(ctx context.Context, f failedDownload, att Attempt) {
	detail := att.Detail
	if runes := []rune(detail); len(runes) > 300 {
		detail = string(runes[:297]) + "..."
	}
	// Detach from caller cancellation/deadline so an expired sweep timeout or closed HTTP
	// connection never drops the attempt row and triggers repeated retry loops.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.db.WriteMain(rctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(rctx, `
			INSERT INTO download_recovery_attempts (download_id, target_kind, target_id, origin, outcome, detail, release_title, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(download_id) DO UPDATE SET
				origin = CASE WHEN download_recovery_attempts.origin = 'automatic' THEN 'automatic' ELSE excluded.origin END,
				outcome = CASE WHEN download_recovery_attempts.origin = 'automatic' AND excluded.origin <> 'automatic' THEN download_recovery_attempts.outcome ELSE excluded.outcome END,
				detail = excluded.detail,
				release_title = excluded.release_title,
				created_at = CASE WHEN download_recovery_attempts.origin = 'automatic' AND excluded.origin <> 'automatic' THEN download_recovery_attempts.created_at ELSE excluded.created_at END`,
			f.id, string(f.targetKind()), f.targetID(), att.Origin, att.Outcome, detail, att.Release, s.now().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		slog.Warn("failed to record download recovery attempt", "download_id", f.id, "outcome", att.Outcome, "error", err)
	}
	switch att.Outcome {
	case OutcomeGrabbed:
		slog.Info("replacement release grabbed for failed download",
			"download_id", f.id, "failed_release", f.release, "replacement", att.Release, "new_download_id", att.NewDownloadID, "origin", att.Origin)
	case OutcomeNoRelease, OutcomeError:
		slog.Warn("replacement search did not grab a release",
			"download_id", f.id, "failed_release", f.release, "outcome", att.Outcome, "origin", att.Origin, "detail", detail)
	}
	if s.events == nil || att.Outcome == OutcomeSkipped {
		return
	}
	_, _ = s.events.Publish(rctx, "download.replacement_"+att.Outcome, map[string]any{
		"id":             f.id,
		"failed_release": f.release,
		"release":        att.Release,
		"origin":         att.Origin,
		"detail":         detail,
	}, "download", fmt.Sprintf("%d", f.id))
}
