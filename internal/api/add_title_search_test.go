package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/metadata"
)

// Adding a title from Discover with "search" starts looking for it right away, the same way an
// approved request does; the automatic missing hunt is off until the owner turns it on.
func TestAddTitleWithSearchStartsLookingRightAway(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	t.Cleanup(srv.WaitTVSyncIdle)

	srv.SetTVSyncSourceForTest(&apiFakeSyncSource{
		details: map[int64]*metadata.TVDetails{
			1930: {TMDBID: 1930, Name: "The Beverly Hillbillies", Seasons: []metadata.TVSeasonStub{{SeasonNumber: 1, EpisodeCount: 2}}},
		},
		seasons: map[int]*metadata.TVSeason{
			1: {SeasonNumber: 1, Episodes: []metadata.TVEpisode{
				{SeasonNumber: 1, EpisodeNumber: 1, Name: "The Clampetts Strike Oil", AirDate: "1962-09-26"},
				{SeasonNumber: 1, EpisodeNumber: 2, Name: "Getting Settled", AirDate: "1962-10-03"},
			}},
		},
	})
	srv.SetMovieSyncSourceForTest(&reqHuntFakeMovieMeta{})

	idxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			w.Header().Set("Content-Type", "application/x-nzb")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="test.mkv" date="1700000000" poster="a@b"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1024" number="1">seg1@example</segment></segments></file></nzb>`)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		if r.URL.Query().Get("t") == "caps" {
			_, _ = io.WriteString(w, `<?xml version="1.0"?><caps><searching><search available="yes"/><tv-search available="yes"/><movie-search available="yes"/></searching></caps>`)
			return
		}
		base := "http://" + r.Host
		q := strings.ToLower(r.URL.Query().Get("q"))
		switch {
		case strings.Contains(q, "nosferatu"):
			_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><item><title>Nosferatu.1922.1080p.BluRay.x264-GRP</title><link>%s/dl/n.nzb</link><enclosure url="%s/dl/n.nzb" length="3500000000" type="application/x-nzb"/></item></channel></rss>`, base, base)
		case strings.Contains(q, "hillbillies"):
			_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><item><title>The.Beverly.Hillbillies.S01.1080p.WEB-DL.AAC2.0.H.264-GRP</title><link>%s/dl/bh.nzb</link><enclosure url="%s/dl/bh.nzb" length="900000000" type="application/x-nzb"/></item></channel></rss>`, base, base)
		default:
			_, _ = io.WriteString(w, `<?xml version="1.0"?><rss version="2.0"><channel></channel></rss>`)
		}
	}))
	defer idxSrv.Close()

	do := func(cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	countDownloads := func() int {
		rec := do(ownerCookie, http.MethodGet, "/api/v1/downloads", "")
		var dls []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &dls); err != nil {
			t.Fatalf("downloads: %v %s", err, rec.Body.String())
		}
		return len(dls)
	}

	if rec := do(ownerCookie, http.MethodPost, "/api/v1/indexers", fmt.Sprintf(`{"name":"Idx","protocol":"newznab","base_url":%q,"api_key":"testkey","enabled":true}`, idxSrv.URL)); rec.Code != http.StatusCreated {
		t.Fatalf("add indexer %d %s", rec.Code, rec.Body.String())
	}
	api.HoldBuiltInUsenetForTest(t, srv.Downloads(), "LocalUsenet")

	movie := `{"tmdb_id":653,"title":"Nosferatu","year":1922,"search":true,"slots":[{"label":"Best Available","profile":"any","edition":"Standard"}]}`
	for name, c := range map[string]*http.Cookie{"member": memberCookie, "kid": kidCookie, "anonymous": nil} {
		rec := do(c, http.MethodPost, "/api/v1/movies", movie)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s adding a movie with search: %d %s", name, rec.Code, rec.Body.String())
		}
		rec = do(c, http.MethodPost, "/api/v1/tv", `{"tmdb_id":1930,"title":"The Beverly Hillbillies","year":1962,"search":true}`)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s adding a series with search: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	srv.WaitTVSyncIdle()
	if n := countDownloads(); n != 0 {
		t.Fatalf("%d downloads after refused adds", n)
	}

	if rec := do(ownerCookie, http.MethodPost, "/api/v1/movies", `{"tmdb_id":0,"title":"Plain Add","year":1950}`); rec.Code != http.StatusCreated {
		t.Fatalf("plain add %d %s", rec.Code, rec.Body.String())
	}
	srv.WaitTVSyncIdle()
	if n := countDownloads(); n != 0 {
		t.Fatalf("an add without search queued %d downloads", n)
	}

	if rec := do(ownerCookie, http.MethodPost, "/api/v1/movies", movie); rec.Code != http.StatusCreated {
		t.Fatalf("owner add movie %d %s", rec.Code, rec.Body.String())
	}
	srv.WaitTVSyncIdle()
	if n := countDownloads(); n != 1 {
		t.Fatalf("owner add with search queued %d downloads, want 1", n)
	}

	if rec := do(ownerCookie, http.MethodPost, "/api/v1/tv", `{"tmdb_id":1930,"title":"The Beverly Hillbillies","year":1962,"search":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("owner add series %d %s", rec.Code, rec.Body.String())
	}
	srv.WaitTVSyncIdle()
	if n := countDownloads(); n != 2 {
		t.Fatalf("owner add series with search: %d downloads, want 2", n)
	}
}
