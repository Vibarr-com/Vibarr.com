package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/requests"
)

func TestRequestProgressTMDBExactNoSequelCollisionAndImportingState(t *testing.T) {
	srv := newInternalTestServer(t)
	ctx := context.Background()

	// The Up release sits paused in the built-in Usenet engine while Radarr reports it import-pending.
	HoldBuiltInUsenetForTest(t, srv.downloads, "Usenet")
	upID := QueueHeldNZBForTest(t, srv.downloads, "Up.2009.2160p.REMUX", downloads.DownloadTarget{})

	radarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/queue":
			_, _ = w.Write([]byte(`{
				"totalRecords": 2,
				"records": [
					{
						"id": 1,
						"downloadId": "vibarr_nzb_dune2",
						"title": "Dune.Part.Two.2024.2160p.WEB-DL",
						"protocol": "usenet",
						"downloadClient": "Vibarr",
						"status": "downloading",
						"trackedDownloadStatus": "ok",
						"trackedDownloadState": "downloading",
						"size": 10000000000,
						"sizeleft": 5000000000,
						"movie": {"title": "Dune: Part Two", "year": 2024, "tmdbId": 693134}
					},
					{
						"id": 2,
						"downloadId": "` + upID + `",
						"title": "Up.2009.2160p.REMUX",
						"protocol": "usenet",
						"downloadClient": "Vibarr",
						"status": "completed",
						"trackedDownloadStatus": "ok",
						"trackedDownloadState": "importPending",
						"size": 20000000000,
						"sizeleft": 0,
						"movie": {"title": "Up", "year": 2009, "tmdbId": 14160}
					}
				]
			}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer radarrSrv.Close()

	if _, err := srv.apps.Create(ctx, apps.CreateInput{AppType: "radarr", Name: "Radarr", BaseURL: radarrSrv.URL, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}

	owner, err := srv.auth.CreateOwner(ctx, "admin", "SuperSecret123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := srv.auth.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	reqDune1, err := srv.requests.Create(ctx, "admin", requests.CreateInput{MediaType: "movie", TMDBID: 438631, Title: "Dune", Year: 2021})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, reqDune1.ID); err != nil {
		t.Fatal(err)
	}
	reqUp, err := srv.requests.Create(ctx, "admin", requests.CreateInput{MediaType: "movie", TMDBID: 14160, Title: "Up", Year: 2009})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.requests.Approve(ctx, reqUp.ID); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	httpReq := httptest.NewRequest(http.MethodGet, "/api/v1/requests/progress", nil)
	httpReq.AddCookie(&http.Cookie{Name: "vibarr_session", Value: tok})
	srv.Handler().ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/requests/progress = %d: %s", rec.Code, rec.Body.String())
	}

	var body struct {
		Progress map[string]RequestProgress `json:"progress"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}

	duneProg := body.Progress[fmt.Sprintf("%d", reqDune1.ID)]
	if duneProg.Stage != "searching" {
		t.Fatalf("Dune (tmdb 438631) must NOT collide with Dune: Part Two (tmdb 693134), got %+v", duneProg)
	}
	upProg := body.Progress[fmt.Sprintf("%d", reqUp.ID)]
	if upProg.Stage != "importing" {
		t.Fatalf("Up (tmdb 14160) in Radarr importPending must report stage=importing even when client slot is paused/100%%, got %+v", upProg)
	}
}
