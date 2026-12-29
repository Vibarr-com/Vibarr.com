package recovery

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/movies"
)

type fakeHunter struct {
	dbm        *db.Manager
	candidates []hunt.Candidate
	searches   int
	grabErr    map[string]error
	duringFind func()
}

func (f *fakeHunter) SearchMovie(context.Context, int64, int64) (hunt.SearchOutcome, error) {
	f.searches++
	if f.duringFind != nil {
		f.duringFind()
	}
	return hunt.SearchOutcome{Candidates: f.candidates}, nil
}

func (f *fakeHunter) SearchEpisode(context.Context, int64, int64, string) (hunt.SearchOutcome, error) {
	f.searches++
	return hunt.SearchOutcome{Candidates: f.candidates}, nil
}

func (f *fakeHunter) GrabMovie(ctx context.Context, movieID, slotID int64, candidateID string, _ bool) (hunt.GrabResult, error) {
	for _, c := range f.candidates {
		if c.ID != candidateID {
			continue
		}
		if err := f.grabErr[c.ReleaseTitle]; err != nil {
			return hunt.GrabResult{}, err
		}
		id := insertDownload(ctx, f.dbm, movieID, slotID, c.ReleaseTitle, "grabbed", time.Now().UTC())
		return hunt.GrabResult{Download: downloads.DownloadItem{ID: id, ReleaseTitle: c.ReleaseTitle}}, nil
	}
	return hunt.GrabResult{}, hunt.ErrCandidateExpired
}

func (f *fakeHunter) GrabEpisode(context.Context, int64, int64, string, bool) (hunt.GrabResult, error) {
	return hunt.GrabResult{}, errors.New("not used")
}

func insertDownload(ctx context.Context, dbm *db.Manager, titleID, slotID int64, release, state string, at time.Time) int64 {
	var id int64
	ts := at.UTC().Format(time.RFC3339Nano)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			"INSERT INTO downloads (title_id, slot_id, release_title, protocol, state, created_at, updated_at) VALUES (?, ?, ?, 'usenet', ?, ?, ?) RETURNING id",
			titleID, slotID, release, state, ts, ts).Scan(&id)
	})
	return id
}

type recoveryEnv struct {
	dbm   *db.Manager
	svc   *Service
	hunt  *fakeHunter
	movie movies.Movie
}

func newRecoveryEnv(t *testing.T) *recoveryEnv {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	m, err := movies.NewService(dbm).AddMovie(context.Background(), movies.AddMovieInput{Title: "Dune", Year: 2021})
	if err != nil || len(m.Slots) == 0 {
		t.Fatalf("AddMovie: %v (slots %d)", err, len(m.Slots))
	}
	fh := &fakeHunter{dbm: dbm, grabErr: map[string]error{}, candidates: []hunt.Candidate{
		{ID: "a", ReleaseTitle: "Dune.2021.1080p.WEB-DL-FIRST", Accepted: true},
		{ID: "b", ReleaseTitle: "Dune.2021.1080p.WEB-DL-BLOCKED", Accepted: true, Blocklisted: true},
		{ID: "c", ReleaseTitle: "Dune.2021.720p.CAM-REJECTED", Accepted: false},
		{ID: "d", ReleaseTitle: "Dune.2021.1080p.WEB-DL-SECOND", Accepted: true},
	}}
	svc := NewService(dbm, fh, nil)
	svc.pause = 0
	return &recoveryEnv{dbm: dbm, svc: svc, hunt: fh, movie: m}
}

func (e *recoveryEnv) fail(release string, age time.Duration) int64 {
	return insertDownload(context.Background(), e.dbm, e.movie.ID, e.movie.Slots[0].ID, release, "failed", time.Now().UTC().Add(-age))
}

func (e *recoveryEnv) enableAuto(t *testing.T) {
	t.Helper()
	if err := e.dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, 'true', ?)", AutoRetrySettingKey, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatalf("enable setting: %v", err)
	}
}

func TestSearchAgainSkipsReleasesThatFailedBlocklistedOrRejected(t *testing.T) {
	e := newRecoveryEnv(t)
	ctx := context.Background()
	failed := e.fail("dune.2021.1080p.web-dl-first", time.Hour)

	att, err := e.svc.SearchAgain(ctx, failed)
	if err != nil {
		t.Fatalf("SearchAgain: %v", err)
	}
	if att.Outcome != OutcomeGrabbed || att.Release != "Dune.2021.1080p.WEB-DL-SECOND" || att.NewDownloadID == 0 {
		t.Fatalf("expected the second accepted release to be grabbed, got %+v", att)
	}
	if _, err := e.svc.SearchAgain(ctx, failed); !errors.Is(err, ErrTargetSatisfied) {
		t.Fatalf("a second search while the replacement downloads must be refused, got %v", err)
	}
	if _, err := e.svc.SearchAgain(ctx, att.NewDownloadID); !errors.Is(err, ErrNotFailed) {
		t.Fatalf("a download that has not failed must be refused, got %v", err)
	}
}

func TestSearchAgainTriesTheNextReleaseWhenAClientRefusesOne(t *testing.T) {
	e := newRecoveryEnv(t)
	e.hunt.grabErr["Dune.2021.1080p.WEB-DL-FIRST"] = errors.New("client refused https://indexer.invalid/get?apikey=SECRETKEY")
	failed := e.fail("Dune.2021.2160p.REMUX-GONE", time.Hour)

	att, err := e.svc.SearchAgain(context.Background(), failed)
	if err != nil || att.Outcome != OutcomeGrabbed || att.Release != "Dune.2021.1080p.WEB-DL-SECOND" {
		t.Fatalf("expected a fall-through to the next release, got %+v err %v", att, err)
	}
}

func TestSearchAgainDoesNotGrabWhenAnotherDownloadStartedDuringTheSearch(t *testing.T) {
	e := newRecoveryEnv(t)
	ctx := context.Background()
	failed := e.fail("Dune.2021.2160p.REMUX-GONE", time.Hour)
	e.hunt.duringFind = func() {
		insertDownload(ctx, e.dbm, e.movie.ID, e.movie.Slots[0].ID, "Dune.2021.1080p.BluRay-OTHER", "downloading", time.Now().UTC())
	}

	att, err := e.svc.SearchAgain(ctx, failed)
	if !errors.Is(err, ErrTargetSatisfied) || att.NewDownloadID != 0 {
		t.Fatalf("a release grabbed elsewhere during the search must stop this grab, got %+v err %v", att, err)
	}
	var active int
	if err := e.dbm.Main.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM downloads WHERE slot_id = ? AND state NOT IN ('imported', 'failed', 'blocked')", e.movie.Slots[0].ID,
	).Scan(&active); err != nil || active != 1 {
		t.Fatalf("only the download started during the search may be active, got %d err %v", active, err)
	}
}

func TestSearchAgainReportsWhenNothingElseIsAcceptable(t *testing.T) {
	e := newRecoveryEnv(t)
	e.fail("Dune.2021.1080p.WEB-DL-SECOND", 2*time.Hour)
	failed := e.fail("Dune.2021.1080p.WEB-DL-FIRST", time.Hour)

	att, err := e.svc.SearchAgain(context.Background(), failed)
	if err != nil || att.Outcome != OutcomeNoRelease {
		t.Fatalf("expected no_release when every accepted release already failed, got %+v err %v", att, err)
	}
}

func TestSweepDoesNothingUntilTheOwnerTurnsItOn(t *testing.T) {
	e := newRecoveryEnv(t)
	e.fail("Dune.2021.2160p.REMUX-GONE", time.Hour)
	if rep := e.svc.Sweep(context.Background()); rep.Enabled || len(rep.Attempts) != 0 || e.hunt.searches != 0 {
		t.Fatalf("the sweep must stay idle by default, got %+v after %d searches", rep, e.hunt.searches)
	}
}

func TestSweepHandlesEachFailedDownloadOnceAfterTheCoolDown(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	ctx := context.Background()
	fresh := e.fail("Dune.2021.2160p.REMUX-JUST-FAILED", time.Minute)
	if rep := e.svc.Sweep(ctx); len(rep.Attempts) != 0 {
		t.Fatalf("a download that failed a minute ago is still cooling down, got %+v", rep.Attempts)
	}
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE downloads SET updated_at = ? WHERE id = ?", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), fresh)
		return err
	})
	rep := e.svc.Sweep(ctx)
	if len(rep.Attempts) != 1 || rep.Attempts[0].Outcome != OutcomeGrabbed || rep.Attempts[0].Origin != OriginAutomatic {
		t.Fatalf("expected one automatic replacement, got %+v", rep.Attempts)
	}
	searches := e.hunt.searches
	if rep := e.svc.Sweep(ctx); len(rep.Attempts) != 0 || e.hunt.searches != searches {
		t.Fatalf("a handled failure must not be searched again, got %+v", rep.Attempts)
	}
}

func TestSweepCapsSearchesPerRunAndPerTitle(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	e.hunt.candidates = nil
	ctx := context.Background()
	for i := 0; i < maxPerSweep+2; i++ {
		e.fail("Dune.2021.FAILED."+strings.Repeat("x", i+1), time.Duration(i+1)*time.Hour)
	}
	first := e.svc.Sweep(ctx)
	if len(first.Attempts) != maxPerSweep || e.hunt.searches != maxPerSweep {
		t.Fatalf("one sweep must stop at %d downloads, handled %d with %d searches", maxPerSweep, len(first.Attempts), e.hunt.searches)
	}
	second := e.svc.Sweep(ctx)
	if e.hunt.searches != maxTargetAttempts {
		t.Fatalf("one movie version gets at most %d automatic searches a day, got %d", maxTargetAttempts, e.hunt.searches)
	}
	for _, a := range second.Attempts {
		if a.Outcome != OutcomeSkipped {
			t.Fatalf("attempts past the daily cap must be skipped, got %+v", a)
		}
	}
}

func TestSweepLeavesUnmonitoredAndOldFailuresAlone(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	ctx := context.Background()
	e.fail("Dune.2021.FAILED.LAST.WEEK", 7*24*time.Hour)
	if rep := e.svc.Sweep(ctx); len(rep.Attempts) != 0 {
		t.Fatalf("a failure older than the look-back window must be left alone, got %+v", rep.Attempts)
	}
	e.fail("Dune.2021.FAILED.TODAY", time.Hour)
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE titles SET monitored = 0 WHERE id = ?", e.movie.ID)
		return err
	})
	rep := e.svc.Sweep(ctx)
	if len(rep.Attempts) != 1 || rep.Attempts[0].Outcome != OutcomeSkipped || e.hunt.searches != 0 {
		t.Fatalf("an unmonitored title must be skipped without a search, got %+v", rep.Attempts)
	}
}

func TestAttemptRowsGoWithTheirDownloadAndLookupsUseIndexes(t *testing.T) {
	e := newRecoveryEnv(t)
	ctx := context.Background()
	failed := e.fail("Dune.2021.2160p.REMUX-GONE", time.Hour)
	if _, err := e.svc.SearchAgain(ctx, failed); err != nil {
		t.Fatalf("SearchAgain: %v", err)
	}
	count := func() (n int) {
		_ = e.dbm.Main.QueryRow("SELECT COUNT(*) FROM download_recovery_attempts").Scan(&n)
		return n
	}
	if count() != 1 {
		t.Fatalf("expected one recorded attempt, got %d", count())
	}
	_ = e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM downloads WHERE id = ?", failed)
		return err
	})
	if count() != 0 {
		t.Fatalf("pruning a download must remove its attempt row, %d left", count())
	}
	for _, q := range []string{
		"SELECT 1 FROM download_recovery_attempts a WHERE a.download_id = 5",
		"SELECT COUNT(*) FROM download_recovery_attempts WHERE target_kind = 'movie_slot' AND target_id = 5 AND origin = 'automatic' AND outcome != 'skipped' AND created_at >= '2026'",
	} {
		var id, parent, unused int
		var detail string
		if err := e.dbm.Main.QueryRow("EXPLAIN QUERY PLAN "+q).Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatalf("explain: %v", err)
		}
		if !strings.Contains(detail, "SEARCH") {
			t.Fatalf("query must use an index, plan was %q for %s", detail, q)
		}
	}
}

func TestSkipReasonReturnsErrorOnCancelledContextWithoutPermanentSkip(t *testing.T) {
	e := newRecoveryEnv(t)
	e.enableAuto(t)
	failed := e.fail("Dune.2021.2160p.FAILED-TEMP", time.Hour)

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := failedDownload{id: failed, titleID: e.movie.ID, slotID: e.movie.Slots[0].ID, release: "Dune.2021.2160p.FAILED-TEMP", state: "failed"}
	reason, err := e.svc.skipReason(cctx, f, e.svc.now())
	if err == nil {
		t.Fatalf("expected transient error on cancelled context, got reason=%q err=nil", reason)
	}
	if reason != "" {
		t.Fatalf("expected empty skip reason on transient error, got %q", reason)
	}

	// Verify no permanent skip row was recorded and a normal sweep recovers it cleanly.
	var count int
	if err := e.dbm.Main.QueryRow("SELECT COUNT(*) FROM download_recovery_attempts WHERE download_id = ?", failed).Scan(&count); err != nil {
		t.Fatalf("count attempts: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 attempt rows after transient error, got %d", count)
	}
	rep := e.svc.Sweep(context.Background())
	if len(rep.Attempts) != 1 || rep.Attempts[0].Outcome != OutcomeGrabbed {
		t.Fatalf("expected subsequent healthy sweep to grab replacement, got %+v", rep.Attempts)
	}
}
