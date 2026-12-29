package sports_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/sports"
)

func TestSportsSearchEnforcesWorkspaceProtocolPolicyAndSortsRanked(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	// Configure Workspace Mode = usenet (torrents disabled).
	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (namespace, key, value_json, updated_at) VALUES
			('general', 'download_mode', '"usenet"', '2026-12-13T00:00:00Z'),
			('general', 'stack_mode', '"vibarr"', '2026-12-13T00:00:00Z')
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	torSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel>
			<item>
				<title>Formula1.2026.07.05.British.Grand.Prix.1080p.WEB-DL.H264-SPORT</title>
				<link>magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567</link>
				<enclosure url="magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" length="4294967296" type="application/x-bittorrent"/>
			</item>
		</channel></rss>`))
	}))
	defer torSrv.Close()

	nzbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel>
			<item>
				<title>Formula1.2026.07.05.British.Grand.Prix.720p.HDTV.x264-LOW</title>
				<link>http://example.invalid/low.nzb</link>
				<enclosure url="http://example.invalid/low.nzb" length="1073741824" type="application/x-nzb"/>
			</item>
			<item>
				<title>Formula1.2026.07.05.British.Grand.Prix.1080p.WEB-DL.x265-TOP</title>
				<link>http://example.invalid/top.nzb</link>
				<enclosure url="http://example.invalid/top.nzb" length="3221225472" type="application/x-nzb"/>
			</item>
		</channel></rss>`))
	}))
	defer nzbSrv.Close()

	idxSvc := indexers.NewService(dbm, nil)
	if _, err := idxSvc.Add(ctx, indexers.AddIndexerInput{Name: "TorIdx", Protocol: "torznab", BaseURL: torSrv.URL, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := idxSvc.Add(ctx, indexers.AddIndexerInput{Name: "NzbIdx", Protocol: "newznab", BaseURL: nzbSrv.URL, APIKey: "k2"}); err != nil {
		t.Fatal(err)
	}
	dlSvc := downloads.NewService(dbm)
	spSvc := sports.NewService(dbm, idxSvc, dlSvc)

	ev, err := spSvc.Create(ctx, sports.CreateInput{
		Sport:      "f1",
		League:     "Formula 1",
		EventDate:  "2026-07-05",
		RoundLabel: "British Grand Prix",
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := spSvc.Search(ctx, ev.ID)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(out.Candidates) != 3 {
		t.Fatalf("expected 3 candidates, got %d: %+v", len(out.Candidates), out.Candidates)
	}
	// Highest-scoring accepted usenet candidate (1080p WEB-DL x265) must be ranked #1,
	// 720p HDTV accepted #2, and the torrent candidate rejected #3!
	if !strings.Contains(out.Candidates[0].ReleaseTitle, "1080p.WEB-DL.x265-TOP") || out.Candidates[0].RejectedReason != "" {
		t.Fatalf("expected 1080p WEB-DL x265 accepted at index 0, got %+v", out.Candidates[0])
	}
	if out.Candidates[1].RejectedReason != "" || out.Candidates[0].Score < out.Candidates[1].Score {
		t.Fatalf("expected accepted candidates sorted by score DESC, got [0]=%+v [1]=%+v", out.Candidates[0], out.Candidates[1])
	}
	if out.Candidates[2].RejectedReason == "" || !strings.Contains(out.Candidates[2].ReleaseTitle, "-SPORT") {
		t.Fatalf("expected torrent candidate rejected at index 2 under usenet-only mode, got %+v", out.Candidates[2])
	}
}
