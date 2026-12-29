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

func TestKidPicksAreCapped(t *testing.T) {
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
	var me struct {
		ID int64 `json:"id"`
	}
	if rec := do(http.MethodGet, "/api/v1/auth/me", "", kidCookie); json.Unmarshal(rec.Body.Bytes(), &me) != nil || me.ID <= 0 {
		t.Fatalf("resolve kid id: %d %s", rec.Code, rec.Body.String())
	}
	path := fmt.Sprintf("/api/v1/users/%d/allowlist", me.ID)
	const pick = `{"media_type":"movie","tmdb_id":990001,"title":"One More","year":2020}`

	if rec := do(http.MethodPost, path, pick, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", rec.Code)
	}
	for name, c := range map[string]*http.Cookie{"member": memberCookie, "kid": kidCookie} {
		if rec := do(http.MethodPost, path, pick, c); rec.Code != http.StatusForbidden {
			t.Fatalf("%s = %d, want 403", name, rec.Code)
		}
	}

	const limit = 2000
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		for i := 1; i <= limit; i++ {
			if _, err := tx.Exec(
				"INSERT INTO kids_allowlist (kid_user_id, media_type, tmdb_id, title, year, poster_url, added_by, created_at) VALUES (?, 'movie', ?, ?, 2020, '', 1, '2026-01-01T00:00:00Z')",
				me.ID, i, fmt.Sprintf("Pick %d", i),
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rec := do(http.MethodPost, path, pick, ownerCookie)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "2000 picks") {
		t.Fatalf("pick over the cap = %d %s, want 409 with a plain message", rec.Code, rec.Body.String())
	}
	var n int
	if err := dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM kids_allowlist WHERE kid_user_id = ?", me.ID).Scan(&n); err != nil || n != limit {
		t.Fatalf("picks stored = %d (%v), want %d", n, err, limit)
	}
	// A title that is already picked can still be saved again, and a freed place can be used.
	if rec := do(http.MethodPost, path, `{"media_type":"movie","tmdb_id":5,"title":"Pick 5 renamed","year":2020}`, ownerCookie); rec.Code != http.StatusCreated {
		t.Fatalf("saving an existing pick at the cap = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM kids_allowlist WHERE kid_user_id = ? AND tmdb_id = 7", me.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rec := do(http.MethodPost, path, pick, ownerCookie); rec.Code != http.StatusCreated {
		t.Fatalf("pick after freeing a place = %d %s, want 201", rec.Code, rec.Body.String())
	}
}
