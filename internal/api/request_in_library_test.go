package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestForTitleInLibraryIsRefused(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	do := func(method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	var me struct {
		ID int64 `json:"id"`
	}
	if rec := do(http.MethodGet, "/api/v1/auth/me", "", kidCookie); json.Unmarshal(rec.Body.Bytes(), &me) != nil || me.ID <= 0 {
		t.Fatalf("resolve kid id: %d %s", rec.Code, rec.Body.String())
	}
	const movie = `{"media_type":"movie","tmdb_id":862,"title":"Toy Story","year":1995}`
	if rec := do(http.MethodPost, "/api/v1/movies", movie, ownerCookie); rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("add movie = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, fmt.Sprintf("/api/v1/users/%d/allowlist", me.ID), movie, ownerCookie); rec.Code != http.StatusCreated {
		t.Fatalf("allow the kid = %d %s", rec.Code, rec.Body.String())
	}

	if rec := do(http.MethodPost, "/api/v1/requests", movie, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", rec.Code)
	}
	for name, c := range map[string]*http.Cookie{"owner": ownerCookie, "member": memberCookie, "kid": kidCookie} {
		rec := do(http.MethodPost, "/api/v1/requests", movie, c)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already in the library") {
			t.Fatalf("%s request for a title in the library = %d %s, want 409", name, rec.Code, rec.Body.String())
		}
	}
	list := do(http.MethodGet, "/api/v1/requests", "", ownerCookie)
	if strings.Contains(list.Body.String(), "Toy Story") {
		t.Fatalf("a refused request was stored: %s", list.Body.String())
	}
	// A title that is not in the library is still accepted.
	if rec := do(http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":329865,"title":"Arrival","year":2016}`, memberCookie); rec.Code != http.StatusCreated {
		t.Fatalf("member request for a new title = %d %s", rec.Code, rec.Body.String())
	}
}
