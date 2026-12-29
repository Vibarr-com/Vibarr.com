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
	"github.com/vibarr/vibarr/internal/movies"
)

type apiFakeMovieMeta struct {
	hits       map[int64]*movies.MetaHit
	resolveID  int64
	resolveErr error
	lookupErr  error
}

func (f *apiFakeMovieMeta) LookupMovie(_ context.Context, id int64) (*movies.MetaHit, error) {
	if f.lookupErr != nil {
		return nil, f.lookupErr
	}
	if h, ok := f.hits[id]; ok {
		return h, nil
	}
	return nil, movies.ErrNoTMDBMatch
}

func (f *apiFakeMovieMeta) ResolveMovie(_ context.Context, _ string, _ int) (int64, error) {
	if f.resolveErr != nil {
		return 0, f.resolveErr
	}
	if f.resolveID > 0 {
		return f.resolveID, nil
	}
	return 0, movies.ErrNoTMDBMatch
}

func TestMovieSyncRouteRBACCSRFAndErrors(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	fakeMeta := &apiFakeMovieMeta{
		resolveID: 693134,
		hits: map[int64]*movies.MetaHit{
			693134: {
				TMDBID:    693134,
				Title:     "Dune: Part Two",
				Year:      2024,
				Overview:  "Desert saga.",
				PosterURL: "https://image.tmdb.org/t/p/w342/dune2.jpg",
			},
		},
	}
	srv.SetMovieSyncSourceForTest(fakeMeta)

	doReq := func(ck *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	recM1 := doReq(ownerCookie, http.MethodPost, "/api/v1/movies", `{"title":"Dune: Part Two","year":2024}`)
	if recM1.Code != http.StatusCreated {
		t.Fatalf("create movie: %d %s", recM1.Code, recM1.Body.String())
	}
	var m1 struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(recM1.Body.Bytes(), &m1)

	syncPath := fmt.Sprintf("/api/v1/movies/%d/sync", m1.ID)

	// 1. RBAC: unauth 401, member/kid 403
	if rec := doReq(nil, http.MethodPost, syncPath, `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth sync: got %d want 401", rec.Code)
	}
	for _, ck := range []*http.Cookie{memberCookie, kidCookie} {
		if rec := doReq(ck, http.MethodPost, syncPath, `{}`); rec.Code != http.StatusForbidden {
			t.Fatalf("non-owner sync: got %d want 403", rec.Code)
		}
	}

	// 2. CSRF rejected
	csrfReq := httptest.NewRequest(http.MethodPost, syncPath, strings.NewReader(`{}`))
	csrfReq.Host = "127.0.0.1:9705"
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfReq.AddCookie(ownerCookie)
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("CSRF movie sync: got %d want 403", csrfRec.Code)
	}

	// 3. Unknown field -> 400; missing movie -> 404
	if rec := doReq(ownerCookie, http.MethodPost, syncPath, `{"unknown":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: got %d want 400", rec.Code)
	}
	if rec := doReq(ownerCookie, http.MethodPost, "/api/v1/movies/999999/sync", `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing movie: got %d want 404", rec.Code)
	}

	// 4. Success -> 200 & poster populated
	okRec := doReq(ownerCookie, http.MethodPost, syncPath, ``)
	if okRec.Code != http.StatusOK {
		t.Fatalf("owner movie sync: got %d %s", okRec.Code, okRec.Body.String())
	}
	var rep movies.SyncReport
	_ = json.Unmarshal(okRec.Body.Bytes(), &rep)
	if rep.TMDBID != 693134 || !rep.PosterUpdated || !rep.OverviewUpdated {
		t.Fatalf("unexpected movie sync report: %+v", rep)
	}

	// 5. Conflict (409), No Match (422), Offline (503, no api_key)
	recM2 := doReq(ownerCookie, http.MethodPost, "/api/v1/movies", `{"title":"Another Film","year":2025}`)
	var m2 struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(recM2.Body.Bytes(), &m2)
	m2Path := fmt.Sprintf("/api/v1/movies/%d/sync", m2.ID)

	if rec := doReq(ownerCookie, http.MethodPost, m2Path, `{"tmdb_id":693134}`); rec.Code != http.StatusConflict {
		t.Fatalf("conflict movie sync: got %d want 409 (%s)", rec.Code, rec.Body.String())
	}
	srv.SetMovieSyncSourceForTest(&apiFakeMovieMeta{resolveErr: movies.ErrNoTMDBMatch})
	if rec := doReq(ownerCookie, http.MethodPost, m2Path, `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no_match movie sync: got %d want 422", rec.Code)
	}
	srv.SetMovieSyncSourceForTest(&apiFakeMovieMeta{resolveID: 999, lookupErr: metadata.ErrTMDBUnavailable})
	offRec := doReq(ownerCookie, http.MethodPost, m2Path, `{}`)
	if offRec.Code != http.StatusServiceUnavailable || strings.Contains(offRec.Body.String(), "api_key") {
		t.Fatalf("offline movie sync: got %d %s", offRec.Code, offRec.Body.String())
	}
}
