package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
)

type reqHuntFakeMovieMeta struct {
	hits map[int64]*movies.MetaHit
}

func (f *reqHuntFakeMovieMeta) LookupMovie(_ context.Context, tmdbID int64) (*movies.MetaHit, error) {
	if h, ok := f.hits[tmdbID]; ok {
		return h, nil
	}
	return nil, movies.ErrNoTMDBMatch
}

func (f *reqHuntFakeMovieMeta) ResolveMovie(_ context.Context, _ string, _ int) (int64, error) {
	return 0, movies.ErrNoTMDBMatch
}

func TestApprovedRequestAutoHuntsMovieAndTVWithoutMissingHunt(t *testing.T) {
	srv, _, _, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	t.Cleanup(srv.WaitTVSyncIdle)

	fakeSrc := &apiFakeSyncSource{
		details: map[int64]*metadata.TVDetails{
			259909: {
				TMDBID: 259909,
				Name:   "Resurrection",
				Seasons: []metadata.TVSeasonStub{
					{SeasonNumber: 1, EpisodeCount: 3},
					{SeasonNumber: 2, EpisodeCount: 2},
				},
			},
		},
		seasons: map[int]*metadata.TVSeason{
			1: {
				SeasonNumber: 1,
				Episodes: []metadata.TVEpisode{
					{SeasonNumber: 1, EpisodeNumber: 1, Name: "Pilot", AirDate: "2025-07-13"},
					{SeasonNumber: 1, EpisodeNumber: 2, Name: "Second", AirDate: "2025-07-20"},
					{SeasonNumber: 1, EpisodeNumber: 3, Name: "Third", AirDate: "2025-07-27"},
				},
			},
			2: {
				SeasonNumber: 2,
				Episodes: []metadata.TVEpisode{
					{SeasonNumber: 2, EpisodeNumber: 1, Name: "Episode 1", AirDate: ""},
					{SeasonNumber: 2, EpisodeNumber: 2, Name: "Episode 2", AirDate: ""},
				},
			},
		},
	}
	srv.SetTVSyncSourceForTest(fakeSrc)
	srv.SetRequestTitleLookup(func(_ context.Context, mediaType string, _ int64) (string, int, bool, error) {
		if mediaType == "tv" {
			return "Resurrection", 2025, true, nil
		}
		return "Arrival", 2016, true, nil
	})
	srv.SetMovieSyncSourceForTest(&reqHuntFakeMovieMeta{
		hits: map[int64]*movies.MetaHit{
			329865: {
				TMDBID:    329865,
				Title:     "Arrival",
				Year:      2016,
				Overview:  "Linguist communicates with visitors.",
				PosterURL: "https://image.tmdb.org/t/p/w342/arrival.jpg",
			},
		},
	})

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
		if strings.Contains(q, "arrival") || r.URL.Query().Get("tmdbid") == "329865" {
			_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><item><title>Arrival.2016.1080p.WEB-DL.H265.HEVC-GRP</title><link>%s/dl/arrival.nzb</link><enclosure url="%s/dl/arrival.nzb" length="4500000000" type="application/x-nzb"/></item></channel></rss>`, base, base)
			return
		}
		_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><item><title>Resurrection.S01.1080p.WEB-DL.H265.HEVC-PACK</title><link>%s/dl/resurrection-s01.nzb</link><enclosure url="%s/dl/resurrection-s01.nzb" length="8500000000" type="application/x-nzb"/></item></channel></rss>`, base, base)
	}))
	defer idxSrv.Close()

	doOwner := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(ownerCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Configure a healthy Newznab indexer and a held built-in Usenet provider.
	rec := doOwner(http.MethodPost, "/api/v1/indexers", fmt.Sprintf(`{"name":"LocalGeek","protocol":"newznab","base_url":%q,"api_key":"testkey","enabled":true}`, idxSrv.URL))
	if rec.Code != http.StatusCreated {
		t.Fatalf("add indexer status=%d body=%s", rec.Code, rec.Body.String())
	}
	api.HoldBuiltInUsenetForTest(t, srv.Downloads(), "LocalUsenet")

	// Request a TV show as owner (auto-approved): should sync TMDB and grab Season 1 pack immediately.
	rec = doOwner(http.MethodPost, "/api/v1/requests", `{"media_type":"tv","tmdb_id":259909,"title":"Resurrection","year":2025}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create tv request status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.WaitTVSyncIdle()

	// Request a Movie as owner (auto-approved): should grab movie slot immediately.
	rec = doOwner(http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":329865,"title":"Arrival","year":2016}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create movie request status=%d body=%s", rec.Code, rec.Body.String())
	}
	srv.WaitTVSyncIdle()

	// Verify both downloads were automatically queued in the downloads table.
	rec = doOwner(http.MethodGet, "/api/v1/downloads", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list downloads status=%d body=%s", rec.Code, rec.Body.String())
	}
	var dls []struct {
		ReleaseTitle string `json:"release_title"`
		State        string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dls); err != nil {
		t.Fatalf("unmarshal downloads: %v", err)
	}
	if len(dls) != 2 {
		t.Fatalf("expected 2 auto-hunted downloads (1 TV pack + 1 movie), got %d: %+v", len(dls), dls)
	}

	// Verify Season 1 episodes are grabbed and unannounced Season 2 episodes remain missing.
	rec = doOwner(http.MethodGet, "/api/v1/tv", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list tv status=%d body=%s", rec.Code, rec.Body.String())
	}
	var series []struct {
		Title        string `json:"title"`
		MetaSyncedAt string `json:"meta_synced_at"`
		Episodes     []struct {
			SeasonNumber int    `json:"season_number"`
			Status       string `json:"status"`
		} `json:"episodes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &series); err != nil {
		t.Fatalf("unmarshal tv: %v", err)
	}
	if len(series) != 1 || series[0].MetaSyncedAt == "" {
		t.Fatalf("expected 1 synced TV series, got %+v", series)
	}
	s1Grabbed, s2Missing := 0, 0
	for _, ep := range series[0].Episodes {
		if ep.SeasonNumber == 1 && ep.Status == "grabbed" {
			s1Grabbed++
		}
		if ep.SeasonNumber == 2 && ep.Status == "missing" {
			s2Missing++
		}
	}
	if s1Grabbed != 3 || s2Missing != 2 {
		t.Fatalf("expected s1Grabbed=3 s2Missing=2, got s1Grabbed=%d s2Missing=%d", s1Grabbed, s2Missing)
	}

	// Verify requested movie also synced its TMDB poster automatically.
	rec = doOwner(http.MethodGet, "/api/v1/movies", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list movies status=%d body=%s", rec.Code, rec.Body.String())
	}
	var movs []struct {
		Title     string `json:"title"`
		PosterURL string `json:"poster_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &movs); err != nil {
		t.Fatalf("unmarshal movies: %v", err)
	}
	if len(movs) != 1 || movs[0].PosterURL == "" {
		t.Fatalf("expected requested movie to auto-sync poster, got %+v", movs)
	}
}
