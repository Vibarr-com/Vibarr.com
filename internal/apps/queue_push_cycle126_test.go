package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCycle126PollQueuesPaginationAndTMDBFields(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	pagesHit := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pagesHit++
		page := r.URL.Query().Get("page")
		type rec struct {
			ID         int64  `json:"id"`
			DownloadID string `json:"downloadId"`
			Title      string `json:"title"`
			Status     string `json:"status"`
			Size       int64  `json:"size"`
			SizeLeft   int64  `json:"sizeleft"`
			Movie      struct {
				Title  string `json:"title"`
				Year   int    `json:"year"`
				TMDBID int64  `json:"tmdbId"`
			} `json:"movie"`
		}
		var recs []rec
		if page == "1" {
			for i := 1; i <= 100; i++ {
				var x rec
				x.ID = int64(i)
				x.DownloadID = fmt.Sprintf("dl_%d", i)
				x.Title = fmt.Sprintf("Movie.%d.2025.1080p", i)
				x.Status = "downloading"
				x.Size = 1000
				x.SizeLeft = 500
				x.Movie.Title = fmt.Sprintf("Movie %d", i)
				x.Movie.Year = 2025
				x.Movie.TMDBID = int64(1000 + i)
				recs = append(recs, x)
			}
		} else if page == "2" {
			var x rec
			x.ID = 101
			x.DownloadID = "dl_101"
			x.Title = "Up.2009.2160p.REMUX"
			x.Status = "downloading"
			x.Size = 2000
			x.SizeLeft = 400
			x.Movie.Title = "Up"
			x.Movie.Year = 2009
			x.Movie.TMDBID = 14160
			recs = append(recs, x)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"totalRecords": 101,
			"records":      recs,
		})
	}))
	defer srv.Close()

	svc := NewService(dbm)
	ctx := context.Background()
	if _, err := svc.Create(ctx, CreateInput{AppType: "radarr", Name: "RadarrBig", BaseURL: srv.URL, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}

	items, errs := svc.PollQueues(ctx)
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if pagesHit != 2 || len(items) != 101 {
		t.Fatalf("expected 2 pages and 101 items, got pages=%d len=%d", pagesHit, len(items))
	}
	last := items[100]
	if last.TMDBID != 14160 || last.Year != 2009 || last.MediaTitle != "Up" {
		t.Fatalf("expected TMDBID=14160 Year=2009 MediaTitle=Up, got %+v", last)
	}
}

func TestCycle126ArrDefaultsSkipsInaccessibleRootFolder(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	var postedRoot string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[
				{"path":"/mnt/offline-usb","accessible":false,"freeSpace":0},
				{"path":"/data/movies","accessible":true,"freeSpace":500000000000}
			]`))
		case "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":4,"name":"HD-1080p"}]`))
		case "/api/v3/movie/lookup/tmdb":
			_, _ = w.Write([]byte(`{"tmdbId":14160,"title":"Up","year":2009,"titleSlug":"up-14160"}`))
		case "/api/v3/movie":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			postedRoot, _ = body["rootFolderPath"].(string)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":55,"title":"Up"}`))
		}
	}))
	defer srv.Close()

	svc := NewService(dbm)
	ctx := context.Background()
	if _, err := svc.Create(ctx, CreateInput{AppType: "radarr", Name: "RadarrMultiRoot", BaseURL: srv.URL, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	res := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "movie", Title: "Up", Year: 2009, TMDBID: 14160})
	if len(res) != 1 || !res[0].OK || postedRoot != "/data/movies" {
		t.Fatalf("expected accessible /data/movies chosen (skipping offline folder), got root=%q res=%+v", postedRoot, res)
	}
}
