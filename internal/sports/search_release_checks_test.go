package sports_test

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
	"github.com/vibarr/vibarr/internal/sports"
)

// A sports search must show program-file names, releases without a usable link and
// dead torrents as rejected, the same way movie and TV searches do.
func TestSportsSearchRejectsProgramFilesBadLinksAndDeadTorrents(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	const magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>
			<item>
				<title>Formula1.2026.07.05.British.Grand.Prix.1080p.WEB-DL.H264-GOOD</title>
				<link>` + magnet + `</link>
				<enclosure url="` + magnet + `" length="4294967296" type="application/x-bittorrent"/>
				<torznab:attr name="seeders" value="12"/>
			</item>
			<item>
				<title>Formula1.2026.07.05.British.Grand.Prix.1080p.WEB-DL.H264-FAKE.exe</title>
				<link>` + magnet + `</link>
				<enclosure url="` + magnet + `" length="4294967296" type="application/x-bittorrent"/>
				<torznab:attr name="seeders" value="12"/>
			</item>
			<item>
				<title>Formula1.2026.07.05.British.Grand.Prix.1080p.WEB-DL.H264-NOLINK</title>
				<link>magnet:?xt=urn:btih:nothex</link>
				<enclosure url="magnet:?xt=urn:btih:nothex" length="4294967296" type="application/x-bittorrent"/>
				<torznab:attr name="seeders" value="12"/>
			</item>
			<item>
				<title>Formula1.2026.07.05.British.Grand.Prix.1080p.WEB-DL.H264-DEAD</title>
				<link>` + magnet + `</link>
				<enclosure url="` + magnet + `" length="4294967296" type="application/x-bittorrent"/>
				<torznab:attr name="seeders" value="0"/>
			</item>
		</channel></rss>`))
	}))
	defer srv.Close()

	idxSvc := indexers.NewService(dbm, nil)
	if _, err := idxSvc.Add(ctx, indexers.AddIndexerInput{Name: "TorIdx", Protocol: "torznab", BaseURL: srv.URL, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	spSvc := sports.NewService(dbm, idxSvc, downloads.NewService(dbm))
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
	if len(out.Candidates) != 4 {
		t.Fatalf("expected 4 candidates, got %d: %+v", len(out.Candidates), out.Candidates)
	}
	want := map[string]string{
		"-GOOD":     "",
		"-FAKE.exe": "program file",
		"-NOLINK":   "no usable download link",
		"-DEAD":     "dead torrent",
	}
	for _, c := range out.Candidates {
		matched := false
		for suffix, reason := range want {
			if !strings.HasSuffix(c.ReleaseTitle, suffix) {
				continue
			}
			matched = true
			if reason == "" && c.RejectedReason != "" {
				t.Errorf("%s: a healthy release must stay accepted, got %q", c.ReleaseTitle, c.RejectedReason)
			}
			if reason != "" && !strings.Contains(c.RejectedReason, reason) {
				t.Errorf("%s: expected a rejection mentioning %q, got %q (score %d)", c.ReleaseTitle, reason, c.RejectedReason, c.Score)
			}
		}
		if !matched {
			t.Errorf("unexpected candidate %q", c.ReleaseTitle)
		}
	}
	if !strings.HasSuffix(out.Candidates[0].ReleaseTitle, "-GOOD") {
		t.Errorf("the accepted release must be listed first, got %q", out.Candidates[0].ReleaseTitle)
	}
}
