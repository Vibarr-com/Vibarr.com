package importlists

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"testing"
	"time"
)

type slowResolver struct{ *stubTMDBResolver }

func (s *slowResolver) LookupByTMDBID(ctx context.Context, _ string, _ int64) (*ResolvedMedia, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestSyncThatRunsOutOfTimeWaitsForItsInterval(t *testing.T) {
	svc, _, _ := openTestImportListsEnv(t, &slowResolver{twoMovieResolver()})
	list := newFeedList(t, svc, twoMovieFeed)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := svc.SyncList(ctx, list.ID); err == nil {
		t.Fatal("SyncList succeeded, want a timeout")
	}
	got, err := svc.Get(context.Background(), list.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.LastError == "" {
		t.Error("the timeout is not shown on the list")
	}
	now := time.Now().UTC()
	if isListDue(got, now.Add(DefaultPollEvery)) {
		t.Error("list is due again at the next poll")
	}
	if !isListDue(got, now.Add(time.Duration(got.SyncIntervalMin)*time.Minute)) {
		t.Error("list is not due after its own interval")
	}
}

func TestOutcomeThatCannotBeSavedIsLogged(t *testing.T) {
	svc, _, dbm := openTestImportListsEnv(t, twoMovieResolver())
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, e := tx.Exec(`CREATE TRIGGER refuse_save BEFORE UPDATE ON import_lists BEGIN SELECT RAISE(ABORT, 'save refused'); END`)
		return e
	}); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)

	for name, body := range map[string]string{
		"clean sync":  twoMovieFeed,
		"failed sync": "not a feed",
	} {
		t.Run(name, func(t *testing.T) {
			list := newFeedList(t, svc, body)
			logs.Reset()
			_, _ = svc.SyncList(context.Background(), list.ID)
			if !strings.Contains(logs.String(), "save refused") {
				t.Fatalf("failed save left no trace in the log: %q", logs.String())
			}
		})
	}
}
