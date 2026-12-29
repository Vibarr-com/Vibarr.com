package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestGetMovieDetailAccess(t *testing.T) {
	e := newRootsEnv(t)
	addMovie := func(title string) int64 {
		t.Helper()
		code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/movies", map[string]any{
			"title": title, "year": 2010, "overview": title + " overview text",
			"slots": []map[string]any{{"label": "Best Available", "profile": "any", "edition": "Standard"}},
		})
		if code != http.StatusCreated {
			t.Fatalf("add %s: %d %s", title, code, raw)
		}
		var m struct {
			ID int64 `json:"id"`
		}
		_ = json.Unmarshal(raw, &m)
		return m.ID
	}
	allowedID := addMovie("Allowed Film")
	hiddenID := addMovie("Hidden Film")
	if code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/users/"+e.kidID+"/title-allowlist", map[string]any{"title_id": allowedID}); code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("allowlist: %d %s", code, raw)
	}

	get := func(who string, id int64) (int, map[string]any) {
		t.Helper()
		cookie := map[string]*http.Cookie{"owner": e.owner, "member": e.member, "kid": e.kid, "anon": nil}[who]
		code, raw := e.do(t, cookie, "", http.MethodGet, fmt.Sprintf("/api/v1/movies/%d", id), nil)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		return code, body
	}

	for _, who := range []string{"owner", "member", "kid"} {
		code, body := get(who, allowedID)
		if code != http.StatusOK {
			t.Fatalf("%s: got %d, want 200", who, code)
		}
		if body["overview"] != "Allowed Film overview text" {
			t.Fatalf("%s: overview = %v", who, body["overview"])
		}
		if slots, _ := body["slots"].([]any); len(slots) != 1 {
			t.Fatalf("%s: slots = %v", who, body["slots"])
		}
	}
	if code, _ := get("member", hiddenID); code != http.StatusOK {
		t.Fatalf("member hidden film: got %d, want 200", code)
	}
	if code, _ := get("kid", hiddenID); code != http.StatusNotFound {
		t.Fatalf("kid outside allowlist: got %d, want 404", code)
	}
	if code, _ := get("anon", allowedID); code != http.StatusUnauthorized {
		t.Fatalf("anonymous: got %d, want 401", code)
	}
	if code, _ := get("owner", 999999); code != http.StatusNotFound {
		t.Fatalf("missing movie: got %d, want 404", code)
	}
	if code, _ := e.do(t, e.owner, "", http.MethodGet, "/api/v1/movies/abc", nil); code != http.StatusBadRequest {
		t.Fatalf("bad id: got %d, want 400", code)
	}
}
