package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/tv"
)

type apiFakeSyncSource struct {
	details    map[int64]*metadata.TVDetails
	seasons    map[int]*metadata.TVSeason
	resolveID  int64
	resolveErr error
	detailErr  error
}

func (f *apiFakeSyncSource) TVDetails(_ context.Context, id int64) (*metadata.TVDetails, error) {
	if f.detailErr != nil {
		return nil, f.detailErr
	}
	if d, ok := f.details[id]; ok {
		return d, nil
	}
	return nil, metadata.ErrTMDBNotFound
}

func (f *apiFakeSyncSource) TVSeason(_ context.Context, _ int64, season int) (*metadata.TVSeason, error) {
	if s, ok := f.seasons[season]; ok {
		return s, nil
	}
	return nil, metadata.ErrTMDBNotFound
}

func (f *apiFakeSyncSource) FindTVByTVDB(_ context.Context, _ int64) (int64, error) {
	return 0, metadata.ErrTMDBNotFound
}

func (f *apiFakeSyncSource) ResolveTVID(_ context.Context, _ string, _ int) (int64, error) {
	if f.resolveErr != nil {
		return 0, f.resolveErr
	}
	if f.resolveID > 0 {
		return f.resolveID, nil
	}
	return 0, metadata.ErrTMDBNotFound
}

func TestTVSyncRoutesRBACCSRFErrorMappingAndDuplicate409(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	fakeSrc := &apiFakeSyncSource{
		resolveID: 95396,
		details: map[int64]*metadata.TVDetails{
			95396: {
				TMDBID:    95396,
				Name:      "Severance",
				Overview:  "Office thriller.",
				PosterURL: "https://image.tmdb.org/t/p/w342/sev.jpg",
				Seasons:   []metadata.TVSeasonStub{{SeasonNumber: 1, EpisodeCount: 2}},
			},
		},
		seasons: map[int]*metadata.TVSeason{
			1: {
				SeasonNumber: 1,
				Episodes: []metadata.TVEpisode{
					{SeasonNumber: 1, EpisodeNumber: 1, Name: "Good News About Hell", AirDate: "2022-02-18"},
					{SeasonNumber: 1, EpisodeNumber: 2, Name: "Half Loop", AirDate: "2022-02-18"},
				},
			},
		},
	}
	srv.SetTVSyncSourceForTest(fakeSrc)
	t.Cleanup(srv.WaitTVSyncIdle)

	doReq := func(ck *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Add TV with tmdb_id + duplicate -> 409 without SQLite text
	rec1 := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"tmdb_id":95396,"title":"Severance","year":2022,"initial_seasons":1,"eps_per_season":3}`)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("create tv: %d %s", rec1.Code, rec1.Body.String())
	}
	srv.WaitTVSyncIdle()
	var created struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &created)

	dupRec := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"tmdb_id":95396,"title":"Severance","year":2022}`)
	if dupRec.Code != http.StatusConflict || strings.Contains(dupRec.Body.String(), "UNIQUE") {
		t.Fatalf("duplicate tv: got %d %s", dupRec.Code, dupRec.Body.String())
	}

	// 2. RBAC on /tv/{id}/sync & /tv/sync-unsynced
	for _, p := range []string{fmt.Sprintf("/api/v1/tv/%d/sync", created.ID), "/api/v1/tv/sync-unsynced"} {
		if rec := doReq(nil, http.MethodPost, p, `{}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauth: got %d want 401", p, rec.Code)
		}
		for _, ck := range []*http.Cookie{memberCookie, kidCookie} {
			if rec := doReq(ck, http.MethodPost, p, `{}`); rec.Code != http.StatusForbidden {
				t.Fatalf("%s non-owner: got %d want 403", p, rec.Code)
			}
		}
	}

	// 3. Cross-origin CSRF rejected on POST /tv/{id}/sync
	csrfReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/sync", created.ID), strings.NewReader(`{}`))
	csrfReq.Host = "127.0.0.1:9705"
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfReq.AddCookie(ownerCookie)
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("CSRF on sync: got %d want 403", csrfRec.Code)
	}

	// 4. Validation & error mapping
	if rec := doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/sync", created.ID), `{"unknown":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: got %d want 400", rec.Code)
	}
	if rec := doReq(ownerCookie, http.MethodPost, "/api/v1/tv/999999/sync", `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing series: got %d want 404", rec.Code)
	}

	// Create second series with no tmdb_id for error-mapping tests
	rec2 := doReq(ownerCookie, http.MethodPost, "/api/v1/tv", `{"title":"Mystery Show","year":2025,"initial_seasons":1,"eps_per_season":2}`)
	var s2 struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &s2)

	// Offline -> 503 with safe message
	srv.SetTVSyncSourceForTest(&apiFakeSyncSource{resolveID: 555, detailErr: metadata.ErrTMDBUnavailable})
	offRec := doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/sync", s2.ID), `{}`)
	if offRec.Code != http.StatusServiceUnavailable || !strings.Contains(offRec.Body.String(), "were not changed") {
		t.Fatalf("offline sync: got %d %s", offRec.Code, offRec.Body.String())
	}

	// Auth failure -> 502
	srv.SetTVSyncSourceForTest(&apiFakeSyncSource{resolveID: 555, detailErr: metadata.ErrTMDBAuth})
	if rec := doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/sync", s2.ID), `{}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("auth failure sync: got %d want 502", rec.Code)
	}

	// No match -> 422
	srv.SetTVSyncSourceForTest(&apiFakeSyncSource{resolveErr: metadata.ErrTMDBNotFound})
	if rec := doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/sync", s2.ID), `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no match sync: got %d want 422", rec.Code)
	}

	// Conflict -> 409 when s2 tries to claim s1's TMDBID 95396
	srv.SetTVSyncSourceForTest(fakeSrc)
	if rec := doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/sync", s2.ID), `{"tmdb_id":95396}`); rec.Code != http.StatusConflict {
		t.Fatalf("conflict sync: got %d want 409 (%s)", rec.Code, rec.Body.String())
	}

	// Successful sync of s1 returns 200 SyncReport
	okRec := doReq(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/sync", created.ID), ``)
	if okRec.Code != http.StatusOK {
		t.Fatalf("owner sync: got %d %s", okRec.Code, okRec.Body.String())
	}
	var rep tv.SyncReport
	_ = json.Unmarshal(okRec.Body.Bytes(), &rep)
	if rep.TMDBID != 95396 || rep.SeasonsFetched != 1 {
		t.Fatalf("unexpected sync report: %+v", rep)
	}
}
