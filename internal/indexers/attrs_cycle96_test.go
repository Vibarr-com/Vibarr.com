package indexers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestQueryOneSkipsPasswordedNZBsSynthesizesInfoHashMagnetAndHandlesCode200TMDB(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tmdbid") != "" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><error code="200" description="Missing parameter"/>`)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Dune.2021.2160p.PASSWORDED-BAD</title>
      <link>https://idx.local/get/1</link>
      <newznab:attr name="size" value="5368709120"/>
      <newznab:attr name="password" value="1"/>
    </item>
    <item>
      <title>Dune.2021.1080p.WEB-DL.H265-GOOD</title>
      <torznab:attr name="size" value="4294967296"/>
      <torznab:attr name="seeders" value="42"/>
      <torznab:attr name="infohash" value="ABCDEF0123456789ABCDEF0123456789ABCDEF01"/>
      <newznab:attr name="password" value="0"/>
    </item>
    <item>
      <title>Dune.2021.1080p.WEB-DL.H265-DEADZERO</title>
      <link>magnet:?xt=urn:btih:1111111111111111111111111111111111111111</link>
      <torznab:attr name="size" value="4294967296"/>
      <torznab:attr name="seeders" value="0"/>
    </item>
  </channel>
</rss>`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm, nil)
	ix, err := svc.Add(context.Background(), AddIndexerInput{
		Name:     "TestIdx",
		Protocol: "torznab",
		BaseURL:  srv.URL,
		APIKey:   "key123",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Code 200 on optional tmdbid search must gracefully return 0 results without error/cooldown.
	resTMDB, cd, err := svc.queryOne(context.Background(), ix.ID, ix.Name, ix.Protocol, ix.BaseURL, "key123", map[string]string{"t": "movie", "tmdbid": "438631"}, []int{2000})
	if err != nil || cd != 0 || len(resTMDB) != 0 {
		t.Fatalf("code 200 on tmdbid should return empty without error, got res=%v cd=%v err=%v", resTMDB, cd, err)
	}

	// 2. Text search must skip password="1" NZB, parse seeders=42, and synthesize magnet from infohash.
	res, _, err := svc.queryOne(context.Background(), ix.ID, ix.Name, ix.Protocol, ix.BaseURL, "key123", map[string]string{"t": "search", "q": "Dune 2021"}, []int{2000})
	if err != nil {
		t.Fatalf("queryOne text search: %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("expected 2 results (passworded item filtered out), got %d: %+v", len(res), res)
	}
	if res[0].Title != "Dune.2021.1080p.WEB-DL.H265-GOOD" {
		t.Fatalf("unexpected title: %q", res[0].Title)
	}
	if res[0].Seeders != 42 || !res[0].SeedersKnown {
		t.Fatalf("Seeders = (%d, known=%v), want (42, true)", res[0].Seeders, res[0].SeedersKnown)
	}
	if !strings.HasPrefix(res[0].Link, "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01") {
		t.Fatalf("expected synthesized magnet link from infohash, got %q", res[0].Link)
	}
	if res[1].Seeders != 0 || !res[1].SeedersKnown {
		t.Fatalf("zero-seeder item should preserve Seeders=0, SeedersKnown=true, got %+v", res[1])
	}
}
