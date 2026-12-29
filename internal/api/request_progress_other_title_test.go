package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/requests"
)

// A request never shows the progress of a different film whose name only starts the same.
func TestRequestProgressIgnoresLongerTitledDownload(t *testing.T) {
	ctx := context.Background()
	srv := newInternalTestServer(t)
	HoldBuiltInUsenetForTest(t, srv.downloads, "Usenet")
	QueueHeldNZBForTest(t, srv.downloads, "Alien.Romulus.2024.1080p", downloads.DownloadTarget{})
	QueueHeldNZBForTest(t, srv.downloads, "Arrival.2016.1080p.BluRay", downloads.DownloadTarget{})

	owner, err := srv.auth.CreateOwner(ctx, "admin", "SuperSecret123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := srv.auth.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(title string, year int) string {
		t.Helper()
		rq, err := srv.requests.Create(ctx, "admin", requests.CreateInput{MediaType: "movie", Title: title, Year: year})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.requests.Approve(ctx, rq.ID); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(rq.ID, 10)
	}
	alien, arrival := ask("Alien", 1979), ask("Arrival", 2016)

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/requests/progress", nil)
	r.AddCookie(&http.Cookie{Name: "vibarr_session", Value: tok})
	srv.Handler().ServeHTTP(rec, r)
	var body struct {
		Progress map[string]RequestProgress `json:"progress"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got := body.Progress
	if got[alien].Stage != "searching" {
		t.Errorf("Alien (1979) shows another film's download: %+v", got[alien])
	}
	if got[arrival].Stage != "paused" && got[arrival].Stage != "queued" {
		t.Errorf("Arrival (2016) lost its own download: %+v", got[arrival])
	}
}

func TestClientDownloadNamesRequest(t *testing.T) {
	for _, c := range []struct {
		media, title string
		year         int
		cand         string
		want         bool
	}{
		{"movie", "Alien", 1979, "Alien.1979.1080p.BluRay", true},
		{"movie", "Alien", 1979, "Alien (1979)", true},
		{"movie", "Alien", 1979, "Alien", true},
		{"movie", "Alien", 1979, "Alien.1980.1080p", true},
		{"movie", "Alien", 1979, "Alien.1080p.BluRay", true},
		{"movie", "Alien", 1979, "Alien.Romulus.2024.1080p", false},
		{"movie", "Frozen", 2013, "Frozen.Ground.2013.1080p", false},
		{"movie", "The Lion King", 1994, "The.Lion.King.2019.1080p", false},
		{"movie", "Blade Runner 2049", 2017, "Blade.Runner.2049.2017.2160p", true},
		{"movie", "Blade Runner", 1982, "Blade.Runner.2049.2017.2160p", false},
		{"movie", "Alien", 0, "Alien.1979.1080p.BluRay", true},
		{"movie", "Alien", 0, "Alien.1080p.BluRay", true},
		{"movie", "Alien", 0, "Alien.Romulus.2024.1080p", false},
		{"movie", "Blade Runner", 0, "Blade.Runner.2049.2017.2160p", false},
		{"tv", "Fargo", 0, "Fargo.S01E01.1080p", true},
		{"tv", "Justice League", 2001, "Justice League - S01E02 - Secret Origins", true},
		{"tv", "Fargo", 2014, "Fargo.2014.S01E01.1080p", true},
		{"tv", "Fargo", 2014, "Fargo.Season.1.1080p", true},
		{"tv", "Fargo", 2014, "Fargo.1x02.720p", true},
		{"tv", "Evening News", 2009, "Evening.News.2026.12.28.720p", true},
		{"tv", "Fargo", 2014, "Fargo.Tales.S01E01.1080p", false},
		{"tv", "Ghosts", 2021, "Ghosts.2019.S01E01.1080p", false},
	} {
		if got := clientDownloadNamesRequest(c.media, c.title, c.year, c.cand); got != c.want {
			t.Errorf("%s %q (%d) against %q = %v, want %v", c.media, c.title, c.year, c.cand, got, c.want)
		}
	}
}

func TestRequestCardIgnoresALongerTitle(t *testing.T) {
	appQueue := func(title, release string, year int) []apps.AppQueueItem {
		return []apps.AppQueueItem{{AppType: "radarr", MediaTitle: title, Title: release, Year: year, Status: "downloading", ProgressPct: 40}}
	}
	for _, c := range []struct {
		name   string
		year   int
		app    []apps.AppQueueItem
		client string
		want   bool
	}{
		{"another film in the downloader", 2021, nil, "Dune.Part.Two.2024.2160p.WEB-DL", false},
		{"another film, no year asked for", 0, nil, "Dune.Part.Two.2024.2160p.WEB-DL", false},
		{"the film itself", 2021, nil, "Dune.2021.2160p.WEB-DL", true},
		{"another film in a connected app", 2021, appQueue("Dune: Part Two", "Dune.Part.Two.2024.2160p.WEB-DL", 2024), "", false},
		{"the film itself in a connected app", 2021, appQueue("Dune", "Dune.2021.2160p.WEB-DL", 2021), "", true},
	} {
		var live []downloads.LiveQueueItem
		if c.client != "" {
			live = append(live, downloads.LiveQueueItem{Title: c.client, State: "downloading", ProgressPct: 40})
		}
		rq := requests.MediaRequest{MediaType: "movie", Title: "Dune", Year: c.year}
		if _, reason, got := matchLiveRequestTransfer(rq, 0, c.app, live, nil, nil); got != c.want {
			t.Errorf("%s: shows a download = %v (%q), want %v", c.name, got, reason, c.want)
		}
	}
}

func TestRequestCardFollowsAShowListedWithItsCountry(t *testing.T) {
	for _, c := range []struct {
		listed    string
		year      int
		requested int
		want      bool
	}{
		{"The Office (US)", 2005, 2005, true},
		{"The Office (US)", 2005, 0, true},
		{"The Office (US)", 2005, 2001, false},
		{"The Office Party", 2005, 2005, false},
	} {
		queue := []apps.AppQueueItem{{AppType: "sonarr", MediaTitle: c.listed, Title: "The.Office.US.S05E01.1080p.WEB-DL", Year: c.year, Status: "downloading"}}
		rq := requests.MediaRequest{MediaType: "tv", TMDBID: 2316, Title: "The Office", Year: c.requested}
		if _, _, got := matchLiveRequestTransfer(rq, 0, queue, nil, nil, nil); got != c.want {
			t.Errorf("%s (%d) for a request of %d: shows a download = %v, want %v", c.listed, c.year, c.requested, got, c.want)
		}
	}
}
