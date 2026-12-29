package ondemand

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestProbeKeepsSourceWhenTheIndexerHasAShortProblem(t *testing.T) {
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
			 VALUES ('movie', 778, 'Fetch Test', 2026, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`,
		).Scan(&titleID)
	}); err != nil {
		t.Fatal(err)
	}
	var fetchErr error
	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
		FetchRemoteBlob: func(context.Context, string, string) ([]byte, string, error) {
			return nil, "", fetchErr
		},
		UsenetFetcher: func(context.Context) (ArticleFetcher, error) { return &outageFetcher{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)

	for _, tc := range []struct {
		name string
		err  string
		dead bool
	}{
		{"rate limit", "release rejected by policy: indexer rate limited release download (HTTP 429, Retry-After: 404)", false},
		{"quota", "release rejected by policy: indexer rejected release download (HTTP 403 — check API key or download quota)", false},
		{"limit sent as XML", "release rejected by policy: indexer returned error 429: Request limit reached", false},
		{"server error", "upstream returned HTTP 503", false},
		{"refused", "connect: connection refused", false},
		{"not found", "release rejected by policy: release no longer exists on indexer (HTTP 404)", true},
		{"removed", "release rejected by policy: release removed from indexer (HTTP 410)", true},
		{"not an NZB", "release rejected by policy: downloaded file is not a valid .nzb XML document", true},
		{"not a torrent", "release rejected by policy: downloaded file is not a valid bencoded .torrent", true},
	} {
		for _, protocol := range []string{"usenet", "torrent"} {
			t.Run(tc.name+" "+protocol, func(t *testing.T) {
				src, err := mgr.Store().UpsertSource(ctx, StreamSource{
					MediaType:           "movie",
					TitleID:             titleID,
					Protocol:            protocol,
					ReleaseTitle:        tc.name + " " + protocol,
					SourceURI:           "https://indexer.example/" + tc.name + protocol,
					HealthStatus:        "unknown",
					StreamableContainer: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				fetchErr = errors.New(tc.err)
				rep, err := mgr.ProbeSource(ctx, src)
				if err != nil {
					t.Fatal(err)
				}
				if rep.Streamable || rep.Summary == "" {
					t.Fatalf("this attempt must fail with a reason, got %+v", rep)
				}
				got, err := mgr.Store().GetSource(ctx, src.ID)
				if err != nil {
					t.Fatal(err)
				}
				if dead := got.HealthStatus == "dead"; dead != tc.dead || got.StreamableContainer == tc.dead {
					t.Fatalf("saved source: status %q streamable %v, want dead %v", got.HealthStatus, got.StreamableContainer, tc.dead)
				}
			})
		}
	}
}
