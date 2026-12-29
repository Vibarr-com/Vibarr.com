package sports

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestSportsSearchSealsCandidateLinkInVaultAndGrabDecrypts(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	const secretKey = "SUPER_SECRET_INDEXER_KEY_999"
	idxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		if r.URL.Query().Get("t") == "caps" {
			_, _ = w.Write([]byte(`<?xml version="1.0"?><caps><searching><search available="yes"/></searching></caps>`))
			return
		}
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/">
  <channel>
    <item>
      <title>Formula1.2026.Monaco.GP.Race.1080p.WEB-DL.H264-GRP</title>
      <link>https://indexer.example.invalid/api?t=get&amp;id=42&amp;apikey=` + secretKey + `</link>
      <enclosure url="https://indexer.example.invalid/api?t=get&amp;id=42&amp;apikey=` + secretKey + `" length="2147483648" type="application/x-nzb"/>
    </item>
  </channel>
</rss>`))
	}))
	defer idxSrv.Close()

	ctx := context.Background()
	idxSvc := indexers.NewService(dbm, movies.NewService(dbm))
	if _, err := idxSvc.Add(ctx, indexers.AddIndexerInput{
		Name:     "TestNZB",
		Protocol: "newznab",
		BaseURL:  idxSrv.URL,
		APIKey:   secretKey,
	}); err != nil {
		t.Fatalf("add indexer: %v", err)
	}

	dlSvc := downloads.NewService(dbm)
	defer dlSvc.Close()
	svc := NewService(dbm, idxSvc, dlSvc)

	ev, err := svc.Create(ctx, CreateInput{
		Sport:        "f1",
		League:       "Formula1",
		EventDate:    "2026-05-24",
		Participants: "Monaco GP",
		RoundLabel:   "Race",
	})
	if err != nil {
		t.Fatalf("create sports event: %v", err)
	}
	out, err := svc.Search(ctx, ev.ID)
	if err != nil {
		t.Fatalf("search sports event: %v", err)
	}
	if len(out.Candidates) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(out.Candidates))
	}

	var storedLink string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT link FROM sports_event_candidates WHERE id = ?", out.Candidates[0].ID).Scan(&storedLink); err != nil {
		t.Fatalf("query stored link: %v", err)
	}
	if strings.Contains(storedLink, secretKey) || !strings.HasPrefix(storedLink, "v1:") {
		t.Fatalf("sports_event_candidates.link must be sealed at rest (v1:...) without plaintext API key, got %q", storedLink)
	}

	// GrabCandidate must decrypt the stored link before handing it to downloads.Grab.
	dl, _, err := svc.GrabCandidate(ctx, ev.ID, out.Candidates[0].ID)
	if err != nil {
		t.Fatalf("GrabCandidate: %v", err)
	}
	if dl.ReleaseTitle != "Formula1.2026.Monaco.GP.Race.1080p.WEB-DL.H264-GRP" {
		t.Fatalf("unexpected release title %q", dl.ReleaseTitle)
	}
}
