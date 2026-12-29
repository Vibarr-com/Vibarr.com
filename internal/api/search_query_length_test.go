package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// A title search far longer than any real title is refused as a client error before it is sent
// to the metadata provider.
func TestOverlongTitleSearchIsRefusedLocally(t *testing.T) {
	srv, _, _, ownerC, memberC, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	q := strings.Repeat("a", 1000)
	for _, c := range []*http.Cookie{ownerC, memberC} {
		for _, path := range []string{"/api/v1/movies/search?q=" + q, "/api/v1/discover/search?q=" + q} {
			rec := doAs(h, http.MethodGet, path, "", "", c, nil)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "too long") {
				t.Errorf("GET %.40s… = %d %.200s, want 400 search text too long", path, rec.Code, rec.Body.String())
			}
		}
	}
	rec := doAs(h, http.MethodGet, "/api/v1/system/network-ledger", "", "", ownerC, nil)
	if strings.Contains(rec.Body.String(), "themoviedb") {
		t.Fatalf("an overlong search reached the metadata provider: %.300s", rec.Body.String())
	}
}
