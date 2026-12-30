package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDashboardExcludesUnairedEpisodesFromMissingCount(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	resp, err := client.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"dashowner","password":"OwnerPassword1!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	ownerCookie := resp.Cookies()[0]
	resp.Body.Close()

	do := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(ownerCookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, b
	}

	st, b := do("POST", "/api/v1/tv", `{"title":"Future Show","year":2026,"initial_seasons":1,"eps_per_season":3}`)
	if st != http.StatusCreated {
		t.Fatalf("add series: %d %s", st, b)
	}
	var added struct {
		ID       int64 `json:"id"`
		Episodes []struct {
			ID            int64 `json:"id"`
			EpisodeNumber int   `json:"episode_number"`
		} `json:"episodes"`
	}
	if err := json.Unmarshal(b, &added); err != nil {
		t.Fatalf("decode series: %v", err)
	}
	if len(added.Episodes) != 3 {
		t.Fatalf("expected 3 episodes, got %d", len(added.Episodes))
	}

	// E01 aired in the past, E02 airs in the distant future (unaired), E03 has no air date yet.
	if st, b := do("PATCH", fmt.Sprintf("/api/v1/tv/%d/episodes/%d", added.ID, added.Episodes[0].ID), `{"air_date":"2020-01-01"}`); st != http.StatusOK {
		t.Fatalf("patch ep1: %d %s", st, b)
	}
	if st, b := do("PATCH", fmt.Sprintf("/api/v1/tv/%d/episodes/%d", added.ID, added.Episodes[1].ID), `{"air_date":"2099-12-31"}`); st != http.StatusOK {
		t.Fatalf("patch ep2: %d %s", st, b)
	}

	st, b = do("GET", "/api/v1/dashboard/summary", "")
	if st != http.StatusOK {
		t.Fatalf("dashboard: %d %s", st, b)
	}
	var dash struct {
		Library struct {
			Episodes        int `json:"episodes"`
			EpisodesMissing int `json:"episodes_missing"`
		} `json:"library"`
	}
	if err := json.Unmarshal(b, &dash); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if dash.Library.Episodes != 3 {
		t.Fatalf("episodes = %d, want 3", dash.Library.Episodes)
	}
	if dash.Library.EpisodesMissing != 2 {
		t.Fatalf("episodes_missing = %d, want 2 (unaired future episode must not count as missing)", dash.Library.EpisodesMissing)
	}
}
