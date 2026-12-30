package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestForwardRequestSonarrRadarrAndPollQueues_Cycle119(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := NewService(dbm)

	var sonarrAdded atomic.Int32
	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/tv"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":2,"name":"HD-1080p"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/series/lookup":
			_, _ = w.Write([]byte(`[{"title":"Severance","year":2022,"tvdbId":371980,"tmdbId":95396,"titleSlug":"severance","seriesType":"standard","seasons":[{"seasonNumber":1,"monitored":true},{"seasonNumber":2,"monitored":true}]}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/series":
			if sonarrAdded.Add(1) > 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`[{"errorCode":"SeriesExistsValidator","errorMessage":"This series has already been added"}]`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":42,"title":"Severance"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
			_, _ = w.Write([]byte(`{"totalRecords":1,"records":[{"id":99,"downloadId":"SABnzbd_nzo_abc123","title":"Severance.S02E01.1080p.WEB-DL","protocol":"usenet","downloadClient":"SABnzbd","status":"downloading","trackedDownloadStatus":"ok","trackedDownloadState":"downloading","size":2097152000,"sizeleft":1048576000,"timeleft":"00:05:00","seasonNumber":2,"series":{"title":"Severance"},"episode":{"seasonNumber":2,"episodeNumber":1}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer sonarrSrv.Close()

	var radarrAdded atomic.Int32
	radarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":1,"path":"/movies"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":1,"name":"Any"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie/lookup/tmdb":
			_, _ = w.Write([]byte(`{"title":"Dune","year":2021,"tmdbId":438631,"titleSlug":"dune-438631"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/movie":
			radarrAdded.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":7,"title":"Dune"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/queue":
			_, _ = w.Write([]byte(`{"totalRecords":1,"records":[{"id":101,"downloadId":"hashdeadbeef","title":"Dune.2021.2160p.REMUX","protocol":"torrent","downloadClient":"qBittorrent","status":"warning","trackedDownloadStatus":"warning","trackedDownloadState":"importPending","size":104857600,"sizeleft":0,"movie":{"title":"Dune"},"statusMessages":[{"title":"Import warning","messages":["Manual import required"]}]}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer radarrSrv.Close()

	if _, err := svc.Create(ctx, CreateInput{AppType: "sonarr", Name: "My Sonarr", BaseURL: sonarrSrv.URL, APIKey: "sk"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, CreateInput{AppType: "radarr", Name: "My Radarr", BaseURL: radarrSrv.URL, APIKey: "rk"}); err != nil {
		t.Fatal(err)
	}

	// 1. Forward TV request -> added on first call, already_exists on second call.
	resTV1 := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "tv", Title: "Severance", Year: 2022, TMDBID: 95396})
	if len(resTV1) != 1 || !resTV1[0].OK || resTV1[0].Status != "added" || resTV1[0].ExternalID != 42 {
		t.Fatalf("expected Sonarr added id=42, got %+v", resTV1)
	}
	resTV2 := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "tv", Title: "Severance", Year: 2022, TMDBID: 95396})
	if len(resTV2) != 1 || !resTV2[0].OK || resTV2[0].Status != "already_exists" {
		t.Fatalf("expected Sonarr already_exists on repeat, got %+v", resTV2)
	}

	// 2. Forward Movie request -> added in Radarr.
	resMov := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "movie", Title: "Dune", Year: 2021, TMDBID: 438631})
	if len(resMov) != 1 || !resMov[0].OK || resMov[0].Status != "added" || radarrAdded.Load() != 1 {
		t.Fatalf("expected Radarr added, got %+v", resMov)
	}

	// 3. PollQueues returns normalized items for both Sonarr & Radarr with downloadId, progress, and warnings.
	items, errs := svc.PollQueues(ctx)
	if len(errs) != 0 || len(items) != 2 {
		t.Fatalf("expected 2 queue items with 0 errors, got items=%+v errs=%v", items, errs)
	}
	rawJSON, _ := json.Marshal(items)
	if !strings.Contains(string(rawJSON), "SABnzbd_nzo_abc123") || !strings.Contains(string(rawJSON), "Manual import required") {
		t.Fatalf("unexpected PollQueues output: %s", string(rawJSON))
	}
}
