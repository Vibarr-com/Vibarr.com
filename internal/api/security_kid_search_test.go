package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// The metadata title search is open to every signed-in account. A Kid profile is allowlist-first,
// so with nothing allowlisted it must get an empty list (without any upstream lookup), exactly
// like the Discover search.
func TestKidMovieMetadataSearchIsAllowlistFirst(t *testing.T) {
	srv, _, _, _, _, kidC, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	for _, path := range []string{"/api/v1/movies/search?q=Dune", "/api/v1/discover/search?q=Dune"} {
		rec := doAs(h, http.MethodGet, path, "", "", kidC, nil)
		body := strings.TrimSpace(rec.Body.String())
		if rec.Code != http.StatusOK || (body != "[]" && body != `{"items":[]}`) {
			t.Errorf("kid GET %s = %d %.200s, want 200 with an empty list", path, rec.Code, body)
		}
	}
}

// The MCP title search follows the same rule: a Kid profile with nothing allowlisted gets no
// catalogue results.
func TestKidMCPDiscoverSearchIsAllowlistFirst(t *testing.T) {
	srv, _, _, _, _, kidC, _ := setupMCPRBACServer(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"discover_search","arguments":{"query":"Dune"}}}`
	rec := doMCP(srv.Handler(), body, kidC, "")
	if got := rec.Body.String(); !strings.Contains(got, `"isError":false`) || !strings.Contains(got, `"count":0`) || strings.Contains(got, "tmdb_id") {
		t.Fatalf("kid MCP discover_search must return an empty result, got %.300s", got)
	}
}
