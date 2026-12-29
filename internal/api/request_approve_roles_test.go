package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestApproveAndDenyRolesAndRaces(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	srv.SetRequestTitleLookup(func(_ context.Context, _ string, tmdbID int64) (string, int, bool, error) {
		titles := map[int64]string{9101: "First", 9102: "Second", 9103: "Third", 9104: "Too Late"}
		if title, ok := titles[tmdbID]; ok {
			return title, 2020, true, nil
		}
		return "", 0, false, nil
	})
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
	ask := func(tmdbID int, title string) int64 {
		t.Helper()
		rec := do(http.MethodPost, "/api/v1/requests", fmt.Sprintf(`{"media_type":"movie","tmdb_id":%d,"title":%q,"year":2020}`, tmdbID, title), memberCookie)
		var out struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		}
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Status != "pending" {
			t.Fatalf("member request = %d %s, want 201 pending", rec.Code, rec.Body.String())
		}
		return out.ID
	}
	first, second, third := ask(9101, "First"), ask(9102, "Second"), ask(9103, "Third")

	for _, action := range []string{"approve", "deny"} {
		path := fmt.Sprintf("/api/v1/requests/%d/%s", first, action)
		if rec := do(http.MethodPost, path, "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s = %d, want 401", action, rec.Code)
		}
		for name, c := range map[string]*http.Cookie{"member": memberCookie, "kid": kidCookie} {
			if rec := do(http.MethodPost, path, "", c); rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s = %d, want 403", name, action, rec.Code)
			}
		}
		if rec := do(http.MethodPost, fmt.Sprintf("/api/v1/requests/999999/%s", action), "", ownerCookie); rec.Code != http.StatusNotFound {
			t.Fatalf("owner %s of a missing request = %d, want 404", action, rec.Code)
		}
	}

	// Two approvals at the same moment: one wins, the other is told it was already handled.
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = do(http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/approve", first), "", ownerCookie).Code
		}(i)
	}
	wg.Wait()
	if !(codes[0] == http.StatusOK && codes[1] == http.StatusConflict) && !(codes[0] == http.StatusConflict && codes[1] == http.StatusOK) {
		t.Fatalf("two approvals at once = %v, want one 200 and one 409", codes)
	}
	movies := do(http.MethodGet, "/api/v1/movies", "", ownerCookie).Body.String()
	if n := strings.Count(movies, `"title":"First"`); n != 1 {
		t.Fatalf("library holds %d copies of the approved title, want 1", n)
	}
	if rec := do(http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/deny", first), "", ownerCookie); rec.Code != http.StatusConflict {
		t.Fatalf("deny after approve = %d, want 409", rec.Code)
	}

	// With requests switched off, members cannot ask, and the owner can still settle what is waiting.
	if rec := do(http.MethodPatch, "/api/v1/settings", `{"requests_for_members":false}`, ownerCookie); rec.Code != http.StatusOK {
		t.Fatalf("switch requests off = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":9104,"title":"Too Late","year":2020}`, memberCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("member request while requests are off = %d, want 403", rec.Code)
	}
	if rec := do(http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/deny", second), "", ownerCookie); rec.Code != http.StatusOK {
		t.Fatalf("owner deny while requests are off = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/approve", third), "", ownerCookie); rec.Code != http.StatusOK {
		t.Fatalf("owner approve while requests are off = %d %s", rec.Code, rec.Body.String())
	}
}
