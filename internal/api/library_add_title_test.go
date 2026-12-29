package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Releases are named in English, so a title picked from a translated screen is stored under its English name.
func TestAddedTitleIsStoredUnderTheNameReleasesUse(t *testing.T) {
	names := map[string]string{"movie:238": "The Godfather", "tv:1396": "Breaking Bad"}
	for _, reachable := range []bool{true, false} {
		srv := newInternalTestServer(t)
		srv.SetTVSyncSourceForTest(threeSeasonSource{})
		srv.SetRequestTitleLookup(func(_ context.Context, mediaType string, tmdbID int64) (string, int, bool, error) {
			if !reachable {
				return "", 0, false, errors.New("unreachable")
			}
			if mediaType == "movie" {
				return names["movie:238"], 1972, true, nil
			}
			return names["tv:1396"], 2008, true, nil
		})
		add := func(h http.HandlerFunc, body string) (string, int) {
			t.Helper()
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
			if rec.Code != http.StatusCreated {
				t.Fatalf("add = %d %s", rec.Code, rec.Body.String())
			}
			var out struct {
				Title string `json:"title"`
				Year  int    `json:"year"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out.Title, out.Year
		}
		wantMovie, wantTV := "The Godfather", "Breaking Bad"
		if !reachable {
			wantMovie, wantTV = "El Padrino", "Totál szívás"
		}
		if title, year := add(srv.handleAddMovie, `{"tmdb_id":238,"title":"El Padrino","year":1972}`); title != wantMovie || year != 1972 {
			t.Errorf("reachable %v: movie stored as %q (%d), want %q", reachable, title, year, wantMovie)
		}
		if title, year := add(srv.handleAddTV, `{"tmdb_id":0,"title":"My Own Tapes","year":1999}`); title != "My Own Tapes" || year != 1999 {
			t.Errorf("reachable %v: a hand-typed show was renamed to %q (%d)", reachable, title, year)
		}
		if title, _ := add(srv.handleAddTV, `{"tmdb_id":1396,"title":"Totál szívás","year":2008}`); title != wantTV {
			t.Errorf("reachable %v: show stored as %q, want %q", reachable, title, wantTV)
		}
		srv.WaitTVSyncIdle()
	}
}
