package api

import (
	"context"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/requests"
)

// A request title only matches a download whose name starts with that title as whole words.
func TestRequestTitleMatchNeedsWholeWords(t *testing.T) {
	for _, c := range []struct{ req, cand string }{
		{"Her", "Brotherhood.2019.1080p.BluRay.x264"},
		{"Cars", "The.Oscars.2024.720p.WEB"},
		{"Heat", "National.Theatre.Live.2020.1080p"},
		{"Saw", "Warsaw.44.2014.1080p"},
		{"Her", "Hercules.1997.1080p.BluRay"},
	} {
		if matchesRequestTitleWithYear(c.req, 2013, c.cand) {
			t.Errorf("request %q is treated as the download %q", c.req, c.cand)
		}
	}
	for _, c := range []struct {
		req  string
		year int
		cand string
	}{
		{"Her", 2013, "Her.2013.1080p.BluRay.x264"},
		{"Her", 2013, "Her"},
		{"Arrival", 2016, "Arrival (2016)"},
		{"Dune: Part Two", 2024, "Dune.Part.Two.2024.2160p.WEB-DL"},
		{"Schindler's List", 1993, "Schindlers.List.1993.1080p"},
		{"Spider-Man", 2002, "SpiderMan.2002.720p"},
		{"Justice League", 2001, "Justice League - S01E02 - Secret Origins"},
		{"Up", 2009, "Up.2009.1080p.BluRay"},
	} {
		if !matchesRequestTitleWithYear(c.req, c.year, c.cand) {
			t.Errorf("request %q (%d) should match the download %q", c.req, c.year, c.cand)
		}
	}
}

// A request that names a film by TMDB id and year is not reported as ready because another film
// with the same name is in the library.
func TestRequestLibraryProgressIgnoresSameNamedOtherFilm(t *testing.T) {
	ctx := context.Background()
	srv := newInternalTestServer(t)
	now := time.Now().UTC().Format(time.RFC3339)
	var remakeID int64
	if err := srv.db.Main.QueryRowContext(ctx,
		"INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('movie', 420818, 'The Lion King', 2019, ?, ?) RETURNING id",
		now, now).Scan(&remakeID); err != nil {
		t.Fatal(err)
	}
	if tid, _, _ := srv.lookupLibraryProgress(ctx, requests.MediaRequest{MediaType: "movie", TMDBID: 8587, Title: "The Lion King", Year: 1994, Status: "approved"}); tid != 0 {
		t.Fatalf("1994 request resolved to the 2019 film (title_id=%d)", tid)
	}
	if tid, _, _ := srv.lookupLibraryProgress(ctx, requests.MediaRequest{MediaType: "movie", Title: "The Lion King", Year: 1994, Status: "approved"}); tid != 0 {
		t.Fatalf("1994 request without an id resolved to the 2019 film (title_id=%d)", tid)
	}
	// Still found by id, by name and year, and by name alone when the request has no year.
	if tid, _, _ := srv.lookupLibraryProgress(ctx, requests.MediaRequest{MediaType: "movie", TMDBID: 420818, Title: "Lion King", Year: 2019}); tid != remakeID {
		t.Fatalf("id match = %d, want %d", tid, remakeID)
	}
	if tid, _, _ := srv.lookupLibraryProgress(ctx, requests.MediaRequest{MediaType: "movie", Title: "the lion king", Year: 2019}); tid != remakeID {
		t.Fatalf("name and year match = %d, want %d", tid, remakeID)
	}
	if tid, _, _ := srv.lookupLibraryProgress(ctx, requests.MediaRequest{MediaType: "movie", Title: "The Lion King"}); tid != remakeID {
		t.Fatalf("name-only match = %d, want %d", tid, remakeID)
	}
	// A library title without an id can still satisfy a request that has one.
	var manualID int64
	if err := srv.db.Main.QueryRowContext(ctx,
		"INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Sintel', 2010, ?, ?) RETURNING id",
		now, now).Scan(&manualID); err != nil {
		t.Fatal(err)
	}
	if tid, _, _ := srv.lookupLibraryProgress(ctx, requests.MediaRequest{MediaType: "movie", TMDBID: 45745, Title: "Sintel", Year: 2010}); tid != manualID {
		t.Fatalf("title without id = %d, want %d", tid, manualID)
	}
}
