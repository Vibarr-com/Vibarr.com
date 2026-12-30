package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

// A child profile browses the titles a grown-up picked for it. Those titles are rarely in this
// week's trending or popular lists, so Discover, Movies and TV list the allowlist itself.
func TestKidDiscoverListsTheAllowlistedTitles(t *testing.T) {
	srv, authSvc, _, _, _, kidC, ownerID := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()
	kid, err := authSvc.LookupActiveUserByUsername(ctx, "kiddo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.AddKidsAllowlist(ctx, kid.ID, "movie", 10681, "WALL·E", 2008, "https://image.tmdb.org/t/p/w342/walle.jpg", ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.AddKidsAllowlist(ctx, kid.ID, "tv", 82728, "Bluey", 2018, "", ownerID); err != nil {
		t.Fatal(err)
	}
	const addr = "203.0.113.70:5000"
	cases := map[string][]string{
		"/api/v1/discover/trending":        {"movie:10681", "tv:82728"},
		"/api/v1/discover/movies":          {"movie:10681"},
		"/api/v1/discover/tv":              {"tv:82728"},
		"/api/v1/discover/trending?page=2": {},
		"/api/v1/discover/smart-hunt":      {"movie:10681", "tv:82728"},
	}
	for path, want := range cases {
		rr := doAs(h, http.MethodGet, path, "", addr, kidC, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, rr.Code, rr.Body.String())
		}
		var out struct {
			Items []struct {
				TMDBID    int64  `json:"tmdb_id"`
				MediaType string `json:"media_type"`
				Title     string `json:"title"`
				PosterURL string `json:"poster_url"`
			} `json:"items"`
			HasMore bool `json:"has_more"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, it := range out.Items {
			got[it.MediaType+":"+itoa(it.TMDBID)] = true
			if it.TMDBID == 10681 && (it.Title != "WALL·E" || it.PosterURL == "") {
				t.Fatalf("%s: allowlisted movie lost its title or poster: %+v", path, it)
			}
		}
		if len(got) != len(want) || out.HasMore {
			t.Fatalf("%s: items %v has_more=%v, want %v", path, got, out.HasMore, want)
		}
		for _, k := range want {
			if !got[k] {
				t.Fatalf("%s: missing %s in %v", path, k, got)
			}
		}
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
