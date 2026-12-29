package ondemand

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/nntp"
)

// outageFetcher answers STAT and BODY with fixed errors; nil means the article is there.
type outageFetcher struct {
	statErr error
	bodyErr error
	body    []byte
}

func (f *outageFetcher) Stat(context.Context, string) (bool, error) {
	return f.statErr == nil, f.statErr
}

func (f *outageFetcher) FetchBody(context.Context, string) ([]byte, error) {
	if f.bodyErr != nil {
		return nil, f.bodyErr
	}
	return f.body, nil
}

const outageTestNZB = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="a" date="1" subject="&quot;movie.mkv&quot; (1/1)">
    <segments>
      <segment bytes="100" number="1">seg1@example</segment>
    </segments>
  </file>
</nzb>`

func TestProbeKeepsSourcePlayableAfterProviderOutage(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	ctx := context.Background()
	var titleID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at)
			 VALUES ('movie', 777, 'Outage Test', 2026, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`,
		).Scan(&titleID)
	}); err != nil {
		t.Fatal(err)
	}

	fetcher := &outageFetcher{}
	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
		FetchRemoteBlob: func(context.Context, string, string) ([]byte, string, error) {
			return []byte(outageTestNZB), "", nil
		},
		UsenetFetcher: func(context.Context) (ArticleFetcher, error) { return fetcher, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)

	unreachable := fmt.Errorf("%w: dial failed", nntp.ErrServerUnreachable)
	busy := fmt.Errorf("%w (502)", nntp.ErrTooManyConns)
	cases := []struct {
		name       string
		statErr    error
		bodyErr    error
		wantStatus string
		wantPlay   bool
	}{
		{"server unreachable", unreachable, unreachable, "degraded", true},
		{"connection limit", busy, busy, "degraded", true},
		{"connection lost on the first article", nil, unreachable, "degraded", true},
		{"article gone", nntp.ErrArticleNotFound, nntp.ErrArticleNotFound, "dead", false},
		{"first article gone", nil, nntp.ErrArticleNotFound, "dead", false},
		{"first article too large", nil, nntp.ErrTooLarge, "dead", false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src, err := mgr.Store().UpsertSource(ctx, StreamSource{
				MediaType:           "movie",
				TitleID:             titleID,
				Protocol:            "usenet",
				ReleaseTitle:        fmt.Sprintf("Outage.Test.2026.1080p-%d", i),
				SourceURI:           fmt.Sprintf("https://indexer.example/get/%d", i),
				StreamableContainer: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			fetcher.statErr, fetcher.bodyErr = tc.statErr, tc.bodyErr
			if _, err := mgr.ProbeSource(ctx, src); err != nil {
				t.Fatal(err)
			}
			got, err := mgr.Store().GetSource(ctx, src.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.HealthStatus != tc.wantStatus || got.StreamableContainer != tc.wantPlay {
				t.Fatalf("saved source: status %q streamable %v (%s), want %q %v",
					got.HealthStatus, got.StreamableContainer, got.HealthSummary, tc.wantStatus, tc.wantPlay)
			}
			// The server still does not answer, so Play itself must fail instead of opening an empty stream.
			if sess, err := mgr.OpenSession(ctx, StartParams{UserID: 1, IsOwner: true, Source: got}); err == nil {
				_ = mgr.StopSession(sess.ID, 1, true)
				t.Fatal("a stream opened although its first article could not be read")
			}
		})
	}

	t.Run("out of time saves nothing", func(t *testing.T) {
		src, err := mgr.Store().UpsertSource(ctx, StreamSource{
			MediaType:           "movie",
			TitleID:             titleID,
			Protocol:            "usenet",
			ReleaseTitle:        "Outage.Test.2026.2160p",
			SourceURI:           "https://indexer.example/get/late",
			StreamableContainer: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		fetcher.statErr, fetcher.bodyErr = context.Canceled, context.Canceled
		late, cancel := context.WithCancel(ctx)
		cancel()
		if rep, _ := mgr.ProbeSource(late, src); rep.Streamable {
			t.Fatalf("a check cut short must not be offered for playback, got %+v", rep)
		}
		got, err := mgr.Store().GetSource(ctx, src.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.HealthStatus != "unknown" || !got.StreamableContainer {
			t.Fatalf("saved source changed: status %q streamable %v", got.HealthStatus, got.StreamableContainer)
		}
	})
}
