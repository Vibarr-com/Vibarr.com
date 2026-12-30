package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestTransitionRouteRefusesImportedState(t *testing.T) {
	h := newAccountHousehold(t)
	st, body := h.do(h.owner, "POST", "/api/v1/downloads", `{"release_title":"Some.Movie.2020.1080p.WEB-DL-GRP","protocol":"usenet"}`)
	if st != http.StatusCreated {
		t.Fatalf("create download: %d %s", st, body)
	}
	var dl struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal([]byte(body), &dl)
	path := fmt.Sprintf("/api/v1/downloads/%d/transition", dl.ID)

	if st, _ := h.do(nil, "POST", path, `{"next_state":"downloading"}`); st != http.StatusUnauthorized {
		t.Fatalf("anonymous: expected 401, got %d", st)
	}
	for _, name := range []string{"viewer", "kiddo"} {
		if st, _ := h.do(h.login(name, accountUserPassword), "POST", path, `{"next_state":"downloading"}`); st != http.StatusForbidden {
			t.Fatalf("%s: expected 403, got %d", name, st)
		}
	}
	for _, next := range []string{"downloading", "completed", "stable"} {
		if st, body := h.do(h.owner, "POST", path, fmt.Sprintf(`{"next_state":%q}`, next)); st != http.StatusOK {
			t.Fatalf("owner to %s: %d %s", next, st, body)
		}
	}
	if st, body := h.do(h.owner, "POST", path, `{"next_state":"imported"}`); st != http.StatusBadRequest || !strings.Contains(body, "use the import action") {
		t.Fatalf("marking imported without importing: expected 400, got %d %s", st, body)
	}
	if st, body := h.do(h.owner, "POST", path, `{"next_state":"unpacked"}`); st != http.StatusOK || !strings.Contains(body, `"state":"unpacked"`) {
		t.Fatalf("download left in the wrong state by a refused request: %d %s", st, body)
	}
}
