package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAddMovieRejectsUnknownProfile(t *testing.T) {
	srv, _, _, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.AddCookie(ownerCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("/api/v1/movies", `{"title":"Dune","year":2021,"slots":[{"label":"4K","profile":"no-such-profile"}]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("add movie with unknown profile: status %d, body %s", rec.Code, rec.Body.String())
	}
	rec := post("/api/v1/movies", `{"title":"Dune","year":2021,"slots":[{"label":"1080p","profile":"1080p-direct"}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add movie with built-in profile: status %d, body %s", rec.Code, rec.Body.String())
	}
	var id string
	if i := strings.Index(rec.Body.String(), `"id":`); i >= 0 {
		rest := rec.Body.String()[i+5:]
		id = rest[:strings.IndexAny(rest, ",}")]
	}
	if rec := post("/api/v1/movies/"+id+"/slots", `{"label":"4K","profile":"no-such-profile"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("add slot with unknown profile: status %d, body %s", rec.Code, rec.Body.String())
	}
	if rec := post("/api/v1/movies/"+id+"/slots", `{"label":"4K","profile":"2160p-dv-remux"}`); rec.Code != http.StatusCreated {
		t.Fatalf("add slot with built-in profile: status %d, body %s", rec.Code, rec.Body.String())
	}
}
