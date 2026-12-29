package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestKidRequestRequiresAllowlist(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	// Resolve kid user ID via /api/v1/auth/me.
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.AddCookie(kidCookie)
	meRec := httptest.NewRecorder()
	h.ServeHTTP(meRec, meReq)
	var me struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(meRec.Body.Bytes(), &me); err != nil || me.ID <= 0 {
		t.Fatalf("resolve kid id: %d %s", meRec.Code, meRec.Body.String())
	}

	// Anonymous user is rejected with 401.
	anonReq := httptest.NewRequest(http.MethodPost, "/api/v1/requests",
		strings.NewReader(`{"media_type":"movie","tmdb_id":550,"title":"Fight Club","year":1999}`))
	anonRec := httptest.NewRecorder()
	h.ServeHTTP(anonRec, anonReq)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous POST /api/v1/requests = %d, want 401", anonRec.Code)
	}

	// Kid cannot request a title outside their allowlist.
	unlisted := httptest.NewRequest(http.MethodPost, "/api/v1/requests",
		strings.NewReader(`{"media_type":"movie","tmdb_id":550,"title":"Fight Club","year":1999}`))
	unlisted.AddCookie(kidCookie)
	unlistedRec := httptest.NewRecorder()
	h.ServeHTTP(unlistedRec, unlisted)
	if unlistedRec.Code != http.StatusForbidden {
		t.Fatalf("kid unallowlisted request = %d %s, want 403", unlistedRec.Code, unlistedRec.Body.String())
	}

	// Kid cannot bypass the allowlist by omitting tmdb_id.
	noID := httptest.NewRequest(http.MethodPost, "/api/v1/requests",
		strings.NewReader(`{"media_type":"movie","title":"Unlisted Movie","year":2025}`))
	noID.AddCookie(kidCookie)
	noIDRec := httptest.NewRecorder()
	h.ServeHTTP(noIDRec, noID)
	if noIDRec.Code != http.StatusForbidden {
		t.Fatalf("kid request without tmdb_id = %d %s, want 403", noIDRec.Code, noIDRec.Body.String())
	}

	// Owner adds movie:862 (Toy Story) to the kid's allowlist.
	allowReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/users/%d/allowlist", me.ID),
		strings.NewReader(`{"media_type":"movie","tmdb_id":862,"title":"Toy Story","year":1995}`))
	allowReq.AddCookie(ownerCookie)
	allowRec := httptest.NewRecorder()
	h.ServeHTTP(allowRec, allowReq)
	if allowRec.Code != http.StatusCreated {
		t.Fatalf("add kid allowlist = %d %s, want 201", allowRec.Code, allowRec.Body.String())
	}

	// Kid can now request the allowlisted title, and it stays pending.
	listed := httptest.NewRequest(http.MethodPost, "/api/v1/requests",
		strings.NewReader(`{"media_type":"movie","tmdb_id":862,"title":"Toy Story","year":1995}`))
	listed.AddCookie(kidCookie)
	listedRec := httptest.NewRecorder()
	h.ServeHTTP(listedRec, listed)
	if listedRec.Code != http.StatusCreated || !strings.Contains(listedRec.Body.String(), `"status":"pending"`) {
		t.Fatalf("kid allowlisted request = %d %s, want 201 pending", listedRec.Code, listedRec.Body.String())
	}

	// Member and owner can still request non-allowlisted titles normally.
	memReq := httptest.NewRequest(http.MethodPost, "/api/v1/requests",
		strings.NewReader(`{"media_type":"movie","tmdb_id":329865,"title":"Arrival","year":2016}`))
	memReq.AddCookie(memberCookie)
	memRec := httptest.NewRecorder()
	h.ServeHTTP(memRec, memReq)
	if memRec.Code != http.StatusCreated {
		t.Fatalf("member request = %d %s, want 201", memRec.Code, memRec.Body.String())
	}

	ownReq := httptest.NewRequest(http.MethodPost, "/api/v1/requests",
		strings.NewReader(`{"media_type":"movie","tmdb_id":438631,"title":"Dune","year":2021}`))
	ownReq.AddCookie(ownerCookie)
	ownRec := httptest.NewRecorder()
	h.ServeHTTP(ownRec, ownReq)
	if ownRec.Code != http.StatusCreated {
		t.Fatalf("owner request = %d %s, want 201", ownRec.Code, ownRec.Body.String())
	}
}
