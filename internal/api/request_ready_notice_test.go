package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequesterGetsReadyNoticeOnce(t *testing.T) {
	srv, _, dbm, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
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
	created := func(rec *httptest.ResponseRecorder) int64 {
		t.Helper()
		var out struct {
			ID int64 `json:"id"`
		}
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.ID <= 0 {
			t.Fatalf("create request = %d %s", rec.Code, rec.Body.String())
		}
		return out.ID
	}
	// The library refresh marks a request fulfilled once its files are in place.
	fulfil := func(id int64) {
		t.Helper()
		if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE requests SET status = 'fulfilled', updated_at = '2026-12-21T10:00:00Z' WHERE id = ?", id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	dismiss := func(id int64, c *http.Cookie) int {
		return do(http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/ready/dismiss", id), "", c).Code
	}
	ready := func(c *http.Cookie) string {
		t.Helper()
		rec := do(http.MethodGet, "/api/v1/requests/ready", "", c)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET ready = %d %s", rec.Code, rec.Body.String())
		}
		return strings.TrimSpace(rec.Body.String())
	}

	var kid struct {
		ID int64 `json:"id"`
	}
	if rec := do(http.MethodGet, "/api/v1/auth/me", "", kidCookie); json.Unmarshal(rec.Body.Bytes(), &kid) != nil || kid.ID <= 0 {
		t.Fatalf("resolve kid id: %d %s", rec.Code, rec.Body.String())
	}
	const kidMovie = `{"media_type":"movie","tmdb_id":862,"title":"Toy Story","year":1995}`
	if rec := do(http.MethodPost, fmt.Sprintf("/api/v1/users/%d/allowlist", kid.ID), kidMovie, ownerCookie); rec.Code != http.StatusCreated {
		t.Fatalf("allow the kid = %d %s", rec.Code, rec.Body.String())
	}

	memberReq := created(do(http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":329865,"title":"Arrival","year":2016}`, memberCookie))
	kidReq := created(do(http.MethodPost, "/api/v1/requests", kidMovie, kidCookie))
	ownerReq := created(do(http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":438631,"title":"Dune","year":2021}`, ownerCookie))
	waiting := created(do(http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":27205,"title":"Inception","year":2010}`, memberCookie))

	// Nothing is ready yet, and a notice cannot be dismissed before it exists.
	for name, c := range map[string]*http.Cookie{"owner": ownerCookie, "member": memberCookie, "kid": kidCookie} {
		if got := ready(c); got != "[]" {
			t.Fatalf("%s notices before anything is ready = %s", name, got)
		}
	}
	if code := dismiss(waiting, memberCookie); code != http.StatusNotFound {
		t.Fatalf("dismiss a request that is not ready = %d, want 404", code)
	}

	fulfil(memberReq)
	fulfil(kidReq)
	fulfil(ownerReq)

	if rec := do(http.MethodGet, "/api/v1/requests/ready", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET ready = %d, want 401", rec.Code)
	}
	if code := dismiss(memberReq, nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous dismiss = %d, want 401", code)
	}

	// Each account sees only its own notice.
	for name, want := range map[string]struct {
		c            *http.Cookie
		mine, others []string
	}{
		"owner":  {ownerCookie, []string{"Dune"}, []string{"Arrival", "Toy Story"}},
		"member": {memberCookie, []string{"Arrival"}, []string{"Dune", "Toy Story", "Inception"}},
		"kid":    {kidCookie, []string{"Toy Story"}, []string{"Dune", "Arrival"}},
	} {
		got := ready(want.c)
		for _, title := range want.mine {
			if !strings.Contains(got, title) {
				t.Fatalf("%s notices = %s, want %q", name, got, title)
			}
		}
		for _, title := range want.others {
			if strings.Contains(got, title) {
				t.Fatalf("%s sees another account's notice %q: %s", name, title, got)
			}
		}
	}

	// Nobody can dismiss another account's notice, the owner included.
	for name, c := range map[string]*http.Cookie{"owner": ownerCookie, "kid": kidCookie} {
		if code := dismiss(memberReq, c); code != http.StatusNotFound {
			t.Fatalf("%s dismissing the member's notice = %d, want 404", name, code)
		}
	}
	if code := dismiss(kidReq, memberCookie); code != http.StatusNotFound {
		t.Fatalf("member dismissing the kid's notice = %d, want 404", code)
	}
	if got := ready(memberCookie); !strings.Contains(got, "Arrival") {
		t.Fatalf("member notice lost after others tried to dismiss it: %s", got)
	}

	// Dismissed means gone for good, and dismissing twice is harmless.
	for name, tc := range map[string]struct {
		c  *http.Cookie
		id int64
	}{"owner": {ownerCookie, ownerReq}, "member": {memberCookie, memberReq}, "kid": {kidCookie, kidReq}} {
		if code := dismiss(tc.id, tc.c); code != http.StatusOK {
			t.Fatalf("%s dismiss own notice = %d, want 200", name, code)
		}
		if code := dismiss(tc.id, tc.c); code != http.StatusOK {
			t.Fatalf("%s dismiss again = %d, want 200", name, code)
		}
		if got := ready(tc.c); got != "[]" {
			t.Fatalf("%s notices after dismiss = %s, want none", name, got)
		}
	}
	if code := dismiss(999999, memberCookie); code != http.StatusNotFound {
		t.Fatalf("dismiss a missing request = %d, want 404", code)
	}
	if code := do(http.MethodPost, "/api/v1/requests/abc/ready/dismiss", "", memberCookie).Code; code != http.StatusBadRequest {
		t.Fatalf("dismiss with a bad id = %d, want 400", code)
	}
}
