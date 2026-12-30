package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// Kid profiles must not read the names of titles the household blocked for everyone, nor the
// blocklisted release names (the same data /downloads already hides from them).
func TestKidCannotReadGlobalBlacklistOrReleaseBlocklist(t *testing.T) {
	srv, _, _, ownerC, memberC, kidC, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	if rec := doAs(h, http.MethodPost, "/api/v1/blacklist", `{"scope":"global","tmdb_id":990003,"media_type":"movie","title":"Hidden Grown-Up Title"}`, "", ownerC, nil); rec.Code != http.StatusCreated {
		t.Fatalf("owner global blacklist: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAs(h, http.MethodPost, "/api/v1/blocklist", `{"release_title":"Hidden.Grown.Up.Release.1080p","reason":"bad"}`, "", ownerC, nil); rec.Code != http.StatusCreated {
		t.Fatalf("owner blocklist: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAs(h, http.MethodPost, "/api/v1/blacklist", `{"scope":"personal","tmdb_id":990004,"media_type":"movie","title":"Kid Own Hidden"}`, "", kidC, nil); rec.Code != http.StatusCreated {
		t.Fatalf("kid personal blacklist: %d %s", rec.Code, rec.Body.String())
	}

	for _, q := range []string{"", "?scope=global", "?scope=personal", "?scope=GLOBAL"} {
		rec := doAs(h, http.MethodGet, "/api/v1/blacklist"+q, "", "", kidC, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("kid GET /blacklist%s = %d", q, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "Hidden Grown-Up Title") {
			t.Errorf("kid GET /blacklist%s exposes the global blacklist: %s", q, rec.Body.String())
		}
	}
	if rec := doAs(h, http.MethodGet, "/api/v1/blacklist", "", "", kidC, nil); !strings.Contains(rec.Body.String(), "Kid Own Hidden") {
		t.Errorf("kid must still see their own personal blacklist: %s", rec.Body.String())
	}
	if rec := doAs(h, http.MethodGet, "/api/v1/blocklist", "", "", kidC, nil); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "Hidden.Grown.Up") {
		t.Errorf("kid GET /blocklist = %d %s, want 403", rec.Code, rec.Body.String())
	}
	// Members and owners keep their current view.
	if rec := doAs(h, http.MethodGet, "/api/v1/blacklist", "", "", memberC, nil); !strings.Contains(rec.Body.String(), "Hidden Grown-Up Title") {
		t.Errorf("member view of the global blacklist changed: %s", rec.Body.String())
	}
	if rec := doAs(h, http.MethodGet, "/api/v1/blocklist", "", "", memberC, nil); rec.Code != http.StatusOK {
		t.Errorf("member GET /blocklist = %d, want 200", rec.Code)
	}
}
