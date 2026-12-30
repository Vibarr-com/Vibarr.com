package recovery

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

func (e *recoveryEnv) removeByHand(t *testing.T, release string, age time.Duration, blocklisted bool) int64 {
	t.Helper()
	id := e.fail(release, age)
	if err := e.dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE downloads SET last_error = ? WHERE id = ?", downloads.RemovedByOwnerReason, id); err != nil {
			return err
		}
		if !blocklisted {
			return nil
		}
		_, err := tx.Exec("INSERT INTO release_blocklist (release_title, reason, created_at) VALUES (?, 'blocked on removal', ?)",
			strings.TrimSpace(release), time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatalf("mark removed: %v", err)
	}
	return id
}

func TestSweepLeavesADownloadTheOwnerRemovedAlone(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	ctx := context.Background()
	id := e.removeByHand(t, "Dune.2021.1080p.WEB-DL-REMOVED", time.Hour, false)

	rep := e.svc.Sweep(ctx)
	if len(rep.Attempts) != 1 || rep.Attempts[0].Outcome != OutcomeSkipped || e.hunt.searches != 0 {
		t.Fatalf("a download the owner removed must not be replaced on its own, got %+v after %d searches", rep.Attempts, e.hunt.searches)
	}
	if rep := e.svc.Sweep(ctx); len(rep.Attempts) != 0 || e.hunt.searches != 0 {
		t.Fatalf("the removed download must be settled after one sweep, got %+v", rep.Attempts)
	}

	att, err := e.svc.SearchAgain(ctx, id)
	if err != nil || att.Outcome != OutcomeGrabbed || att.Origin != OriginManual {
		t.Fatalf("asking for another release by hand must still work, got %+v err %v", att, err)
	}
}

func TestSweepLeavesATorrentTheOwnerRemovedAlone(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	ctx := context.Background()
	id := e.fail("Dune.2021.1080p.WEB-DL-REMOVED", time.Hour)
	if err := e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE downloads SET last_error = 'Removed from Vibarr Built-In Torrent' WHERE id = ?", id)
		return err
	}); err != nil {
		t.Fatalf("mark removed: %v", err)
	}
	rep := e.svc.Sweep(ctx)
	if len(rep.Attempts) != 1 || rep.Attempts[0].Outcome != OutcomeSkipped || e.hunt.searches != 0 {
		t.Fatalf("a torrent the owner removed must not be replaced on its own, got %+v", rep.Attempts)
	}
}

func TestSweepReplacesADownloadRemovedAndBlocked(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	e.removeByHand(t, "Dune.2021.1080p.WEB-DL-REMOVED", time.Hour, true)

	rep := e.svc.Sweep(context.Background())
	if len(rep.Attempts) != 1 || rep.Attempts[0].Outcome != OutcomeGrabbed {
		t.Fatalf("removing and blocking a release asks for a different one, got %+v", rep.Attempts)
	}
}

func TestSweepReplacesARemovedAndBlockedDownloadWithAPaddedTitle(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	e.removeByHand(t, "Dune.2021.1080p.WEB-DL-REMOVED ", time.Hour, true)

	rep := e.svc.Sweep(context.Background())
	if len(rep.Attempts) != 1 || rep.Attempts[0].Outcome != OutcomeGrabbed {
		t.Fatalf("the blocklist keeps the trimmed title and must still match, got %+v", rep.Attempts)
	}
}
