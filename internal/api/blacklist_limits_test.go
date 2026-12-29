package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestBlacklistRefusesOversizedTextAndCapsPersonalLists(t *testing.T) {
	srv, _, dbm, _, memberC, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	huge := strings.Repeat("x", 200<<10)
	for _, body := range []string{
		fmt.Sprintf(`{"tmdb_id":1,"title":%q}`, huge),
		fmt.Sprintf(`{"tmdb_id":2,"title":"Fine","reason":%q}`, huge),
	} {
		if rec := doAs(h, http.MethodPost, "/api/v1/blacklist", body, "", memberC, nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("oversized entry = %d, want 400", rec.Code)
		}
	}

	ctx := context.Background()
	tx, err := dbm.Main.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2000; i++ {
		if _, err := tx.ExecContext(ctx, "INSERT INTO media_blacklist (scope, username, tmdb_id, media_type, title, created_at) VALUES ('personal', 'alice', ?, 'movie', 'T', 'now')", i); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if rec := doAs(h, http.MethodPost, "/api/v1/blacklist", `{"tmdb_id":99999,"title":"One more"}`, "", memberC, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("entry past the personal cap = %d, want 400", rec.Code)
	}
	if rec := doAs(h, http.MethodPost, "/api/v1/blacklist", `{"tmdb_id":5,"title":"Renamed"}`, "", memberC, nil); rec.Code != http.StatusCreated {
		t.Fatalf("updating an existing entry at the cap = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
}

func TestPersonalHidesStayOutOfTheSharedActivityLog(t *testing.T) {
	srv, _, dbm, ownerC, memberC, kidC, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	logged := func() (n int) {
		t.Helper()
		if err := dbm.Activity.QueryRow("SELECT COUNT(*) FROM events WHERE type = 'blacklist.added'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, c := range []*http.Cookie{memberC, kidC, ownerC} {
		for i := 0; i < 3; i++ {
			if rec := doAs(h, http.MethodPost, "/api/v1/blacklist", `{"scope":"personal","tmdb_id":5,"title":"Same title"}`, "", c, nil); rec.Code != http.StatusCreated {
				t.Fatalf("personal hide = %d, want 201 (%s)", rec.Code, rec.Body.String())
			}
		}
	}
	if n := logged(); n != 0 {
		t.Fatalf("personal hides wrote %d activity rows, want 0", n)
	}

	if rec := doAs(h, http.MethodPost, "/api/v1/blacklist", `{"scope":"global","tmdb_id":6,"title":"Household block"}`, "", ownerC, nil); rec.Code != http.StatusCreated {
		t.Fatalf("household block = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	if n := logged(); n != 1 {
		t.Fatalf("a household block wrote %d activity rows, want 1", n)
	}
}
