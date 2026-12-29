package importer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/fserr"
)

func (s *Service) shouldSkipBackoff(id int64) (bool, time.Duration) {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	st, ok := s.retries[id]
	if !ok {
		return false, 0
	}
	now := s.opt.Now()
	if now.Before(st.nextAt) {
		return true, st.nextAt.Sub(now)
	}
	return false, 0
}

func (s *Service) recordTransientFailure(id int64) (attempts int, quarantined bool) {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	st, ok := s.retries[id]
	if !ok {
		st = &retryState{}
		s.retries[id] = st
	}
	st.count++
	if st.count >= s.opt.MaxSweepRetries {
		delete(s.retries, id)
		return st.count, true
	}
	idx := st.count - 1
	if idx >= len(s.opt.RetryBackoff) {
		idx = len(s.opt.RetryBackoff) - 1
	}
	st.nextAt = s.opt.Now().Add(s.opt.RetryBackoff[idx])
	return st.count, false
}

// RetryNow lets every import that is waiting out a retry delay be attempted by the next sweep.
// A person who presses "sweep now" expects an attempt, not a countdown. With forget set, the
// failure counts are dropped as well: use it when the folders or path mappings changed, because
// earlier failures say nothing about the new configuration.
func (s *Service) RetryNow(forget bool) {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if forget {
		clear(s.retries)
		return
	}
	for _, st := range s.retries {
		st.nextAt = time.Time{}
	}
}

func (s *Service) clearRetry(id int64) {
	s.retryMu.Lock()
	delete(s.retries, id)
	s.retryMu.Unlock()
}

// recordTransientNote surfaces the latest retry reason on downloads.last_error while keeping
// the download active for backoff retries, so users never stare at a silent stuck import.
func (s *Service) recordTransientNote(ctx context.Context, id int64, attempts int, reason string) {
	cleanReason := downloads.RedactString(strings.TrimSpace(reason))
	if cleanReason == "" {
		return
	}
	note := fmt.Sprintf("Retry %d/%d: %s", attempts, s.opt.MaxSweepRetries, cleanReason)
	if len(note) > 300 {
		note = note[:297] + "..."
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE downloads SET last_error = ?, updated_at = ? WHERE id = ? AND state NOT IN ('imported', 'failed', 'blocked')",
			note, now, id,
		)
		return err
	})
}

// recordWaitingNote shows why a download is held back on its row without counting an attempt.
func (s *Service) recordWaitingNote(ctx context.Context, id int64, note string) {
	note = downloads.RedactString(strings.TrimSpace(note))
	if len(note) > 300 {
		note = note[:297] + "..."
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE downloads SET last_error = ?, updated_at = ? WHERE id = ? AND last_error != ? AND state NOT IN ('imported', 'failed', 'blocked')",
			note, now, id, note)
		return err
	})
}

// shouldBlocklistClientFailure returns true for download failures caused by a bad release
// (DMCA / missing articles, PAR2/unpack failure, password-protected archive) and false for a full
// disk on this machine.
func shouldBlocklistClientFailure(reason string) bool {
	up := strings.ToUpper(strings.TrimSpace(reason))
	if strings.Contains(up, "DISK FULL") ||
		strings.Contains(up, "OUT OF DISK SPACE") ||
		strings.Contains(up, "NO SPACE LEFT") {
		return false
	}
	return true
}

// isLocalImportError reports whether err came from this machine's storage, permissions, or path
// configuration rather than the downloaded release itself.
func isLocalImportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNoPlayableVideo) || errors.Is(err, ErrNeedsExtraction) ||
		errors.Is(err, ErrEncryptedArchive) || errors.Is(err, ErrCorruptMedia) ||
		errors.Is(err, ErrFailedUnpack) || errors.Is(err, ErrUnsupportedFormat) ||
		errors.Is(err, ErrMalwareFound) || errors.Is(err, ErrUnrelatedMedia) {
		return false
	}
	if errors.Is(err, ErrLowDisk) || errors.Is(err, ErrTargetExists) || errors.Is(err, ErrBusy) ||
		errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EIO) ||
		fserr.IsDiskFull(err) || fserr.IsReadOnly(err) || fserr.IsInUse(err) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "no space left") || strings.Contains(low, "disk full") ||
		strings.Contains(low, "read-only") || strings.Contains(low, "permission denied") ||
		strings.Contains(low, "path does not exist") || strings.Contains(low, "not found inside staging")
}

func (s *Service) markFailed(ctx context.Context, item downloads.DownloadItem, toState, reason string, blocklistRelease, localFault bool) {
	cleanReason := downloads.RedactString(reason)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var cur string
		if err := tx.QueryRowContext(ctx, "SELECT state FROM downloads WHERE id = ?", item.ID).Scan(&cur); err != nil {
			return err
		}
		if cur == "imported" || cur == "failed" || cur == "blocked" {
			return nil
		}
		if err := s.dl.AdvanceTx(ctx, tx, item.ID, cur, toState, "", "", cleanReason); err != nil {
			return err
		}
		if localFault {
			_, _ = tx.ExecContext(ctx, "UPDATE downloads SET local_fault = 1 WHERE id = ?", item.ID)
		}
		downloads.ReleaseGrabbedTargetsTx(ctx, tx, item.ID, item.TitleID, item.SlotID, item.EpisodeID, now)
		if blocklistRelease {
			relTitle := strings.TrimSpace(item.ReleaseTitle)
			if relTitle != "" {
				var dup int
				_ = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM release_blocklist WHERE lower(trim(release_title)) = lower(?)", relTitle).Scan(&dup)
				if dup == 0 {
					src := strings.TrimSpace(item.ClientName)
					if src == "" {
						src = "Importer"
					}
					mediaType := "movie"
					if item.EpisodeID > 0 {
						mediaType = "tv"
					} else if item.TitleID != nil && *item.TitleID > 0 {
						var mt string
						if err := tx.QueryRowContext(ctx, "SELECT media_type FROM titles WHERE id = ?", *item.TitleID).Scan(&mt); err == nil && strings.TrimSpace(mt) != "" {
							mediaType = mt
						}
					}
					blReason := cleanReason
					if len(blReason) > 200 {
						blReason = blReason[:197] + "..."
					}
					_, _ = tx.ExecContext(ctx,
						"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, ?, ?, ?, ?)",
						relTitle, src, mediaType, blReason, now,
					)
				}
			}
		}
		return nil
	})
	if s.ev != nil {
		_, _ = s.ev.Publish(ctx, "download.import_failed", map[string]any{
			"id":            item.ID,
			"release_title": item.ReleaseTitle,
			"state":         toState,
			"reason":        cleanReason,
			"blocklisted":   blocklistRelease,
		}, "download", strconv.FormatInt(item.ID, 10))
	}
}
