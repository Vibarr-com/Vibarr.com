package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The owner picks titles for a child on the Users page. Once such a title is in the library the
// child must be able to open it, whether it was already there or arrives later, and removing the
// pick takes the access away again.
func TestKidPicksOpenMatchingLibraryTitles(t *testing.T) {
	srv, authSvc, dbm, ownerC, _, kidC, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()
	kid, err := authSvc.LookupActiveUserByUsername(ctx, "kiddo")
	if err != nil {
		t.Fatal(err)
	}
	const addr = "203.0.113.71:5000"
	jsonHdr := map[string]string{"Content-Type": "application/json"}
	now := time.Now().UTC().Format(time.RFC3339)
	addTitle := func(mediaType string, tmdbID int64, title string) int64 {
		var id int64
		if err := dbm.Main.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES (?, ?, ?, 2008, ?, ?) RETURNING id",
			mediaType, tmdbID, title, now, now).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	canOpen := func(id int64) bool {
		rr := doAs(h, http.MethodGet, fmt.Sprintf("/api/v1/movies/%d", id), "", addr, kidC, nil)
		return rr.Code == http.StatusOK
	}

	inLibrary := addTitle("movie", 10378, "Big Buck Bunny")
	other := addTitle("movie", 550, "Not Picked")

	pick := doAs(h, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/allowlist", kid.ID),
		`{"media_type":"movie","tmdb_id":10378,"title":"Big Buck Bunny","year":2008}`, addr, ownerC, jsonHdr)
	if pick.Code != http.StatusCreated {
		t.Fatalf("pick = %d %s", pick.Code, pick.Body.String())
	}
	if !canOpen(inLibrary) {
		t.Fatal("a title picked for the child is in the library but the child cannot open it")
	}
	if canOpen(other) {
		t.Fatal("the child can open a title nobody picked")
	}
	if rr := doAs(h, http.MethodGet, fmt.Sprintf("/api/v1/player/title-showcase?title_id=%d", other), "", addr, kidC, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("Watch showcase of an unpicked title = %d, want 403", rr.Code)
	}
	for _, path := range []string{"/api/v1/discover/trending", "/api/v1/discover/tv", "/api/v1/discover/smart-hunt", "/api/v1/dashboard/summary"} {
		if rr := doAs(h, http.MethodGet, path, "", addr, kidC, nil); strings.Contains(rr.Body.String(), "Not Picked") {
			t.Fatalf("%s shows the child a title nobody picked: %s", path, rr.Body.String())
		}
	}
	var page struct {
		Items []struct {
			TMDBID        int64  `json:"tmdb_id"`
			RequestStatus string `json:"request_status"`
		} `json:"items"`
	}
	disc := doAs(h, http.MethodGet, "/api/v1/discover/movies", "", addr, kidC, nil)
	if err := json.Unmarshal(disc.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0].RequestStatus != "in_library" {
		t.Fatalf("a picked title already in the library is offered for request instead of marked in the library: %s", disc.Body.String())
	}

	if rr := doAs(h, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/allowlist", kid.ID),
		`{"media_type":"movie","tmdb_id":45745,"title":"Sintel","year":2010}`, addr, ownerC, jsonHdr); rr.Code != http.StatusCreated {
		t.Fatalf("second pick = %d", rr.Code)
	}
	later := addTitle("movie", 45745, "Sintel")
	if !canOpen(later) {
		t.Fatal("a picked title added to the library later stays closed to the child")
	}

	var entry struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(pick.Body.Bytes(), &entry)
	if rr := doAs(h, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d/allowlist/%d", kid.ID, entry.ID), "", addr, ownerC, nil); rr.Code != http.StatusOK {
		t.Fatalf("remove pick = %d %s", rr.Code, rr.Body.String())
	}
	if canOpen(inLibrary) {
		t.Fatal("the child can still open a title after the owner removed it from the picks")
	}
	if !canOpen(later) {
		t.Fatal("removing one pick closed another")
	}
}

func TestRemovingKidTitleAllowlistRevokesMatchingPick(t *testing.T) {
	srv, authSvc, dbm, ownerC, _, kidC, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()
	kid, err := authSvc.LookupActiveUserByUsername(ctx, "kiddo")
	if err != nil {
		t.Fatal(err)
	}
	const addr = "203.0.113.72:5000"
	jsonHdr := map[string]string{"Content-Type": "application/json"}
	now := time.Now().UTC().Format(time.RFC3339)

	var titleID int64
	if err := dbm.Main.QueryRowContext(ctx,
		"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 10378, 'Big Buck Bunny', 2008, ?, ?) RETURNING id",
		now, now).Scan(&titleID); err != nil {
		t.Fatal(err)
	}

	if rr := doAs(h, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/allowlist", kid.ID),
		`{"media_type":"movie","tmdb_id":10378,"title":"Big Buck Bunny","year":2008}`, addr, ownerC, jsonHdr); rr.Code != http.StatusCreated {
		t.Fatalf("pick = %d %s", rr.Code, rr.Body.String())
	}
	if rr := doAs(h, http.MethodGet, fmt.Sprintf("/api/v1/movies/%d", titleID), "", addr, kidC, nil); rr.Code != http.StatusOK {
		t.Fatalf("child could not open picked title: %d %s", rr.Code, rr.Body.String())
	}

	// Revoke via the library title-allowlist endpoint; the matching pick must also be removed so
	// subsequent kid requests do not re-sync and restore access.
	if rr := doAs(h, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d/title-allowlist/%d", kid.ID, titleID), "", addr, ownerC, nil); rr.Code != http.StatusOK {
		t.Fatalf("delete title-allowlist = %d %s", rr.Code, rr.Body.String())
	}
	if rr := doAs(h, http.MethodGet, fmt.Sprintf("/api/v1/movies/%d", titleID), "", addr, kidC, nil); rr.Code != http.StatusNotFound {
		t.Fatalf("child still opened revoked title on next load: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doAs(h, http.MethodGet, fmt.Sprintf("/api/v1/player/title-showcase?title_id=%d", titleID), "", addr, kidC, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("Watch showcase of revoked title = %d, want 403", rr.Code)
	}
	if rr := doAs(h, http.MethodGet, fmt.Sprintf("/api/v1/users/%d/allowlist", kid.ID), "", addr, ownerC, nil); rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "10378") {
		t.Fatalf("matching kid pick remained after title revocation: %d %s", rr.Code, rr.Body.String())
	}

	// Revoking a title with NULL tmdb_id (such as a sports event title) must succeed cleanly.
	var sportsID int64
	if err := dbm.Main.QueryRowContext(ctx,
		"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('sports', NULL, 'Match Night', 2026, ?, ?) RETURNING id",
		now, now).Scan(&sportsID); err != nil {
		t.Fatal(err)
	}
	if rr := doAs(h, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/title-allowlist", kid.ID),
		fmt.Sprintf(`{"title_id":%d}`, sportsID), addr, ownerC, jsonHdr); rr.Code != http.StatusCreated {
		t.Fatalf("add sports title-allowlist = %d %s", rr.Code, rr.Body.String())
	}
	if rr := doAs(h, http.MethodDelete, fmt.Sprintf("/api/v1/users/%d/title-allowlist/%d", kid.ID, sportsID), "", addr, ownerC, nil); rr.Code != http.StatusOK {
		t.Fatalf("delete NULL-tmdb_id title-allowlist = %d %s", rr.Code, rr.Body.String())
	}
}
