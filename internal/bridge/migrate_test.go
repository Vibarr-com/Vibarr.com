package bridge_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestOneClickRadarrAndSonarrMigration(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "arr-key-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v3/movie":
			_, _ = w.Write([]byte(`[{"title":"Interstellar","year":2014,"tmdbId":157336,"overview":"Space."}]`))
		case "/api/v3/series":
			_, _ = w.Write([]byte(`[{"title":"Severance","year":2022,"tvdbId":371980}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	mSvc := movies.NewService(dbm)
	tSvc := tv.NewService(dbm)
	iSvc := indexers.NewService(dbm, mSvc)
	bSvc := bridge.NewService(mSvc, tSvc, iSvc)
	ctx := context.Background()

	radRep, err := bSvc.Migrate(ctx, bridge.MigrateInput{App: "radarr", BaseURL: mock.URL, APIKey: "arr-key-123"})
	if err != nil || radRep.Imported != 1 {
		t.Fatalf("radarr migrate failed: %+v err=%v", radRep, err)
	}
	sonRep, err := bSvc.Migrate(ctx, bridge.MigrateInput{App: "sonarr", BaseURL: mock.URL, APIKey: "arr-key-123"})
	if err != nil || sonRep.Imported != 1 {
		t.Fatalf("sonarr migrate failed: %+v err=%v", sonRep, err)
	}
}

func TestBridgeNormalizeHTMLLoginRedirectAndHonestTest(t *testing.T) {
	if got := bridge.NormalizeBridgeURL("http://127.0.0.1:7878/radarr/api/v3/"); got != "http://127.0.0.1:7878/radarr" {
		t.Fatalf("NormalizeBridgeURL subpath = %q", got)
	}
	if got := bridge.NormalizeBridgeURL("http://127.0.0.1:9696/api/v1/system/status"); got != "http://127.0.0.1:9696" {
		t.Fatalf("NormalizeBridgeURL prowlarr = %q", got)
	}

	// HTML login page returned with HTTP 200 must fail with clear hint.
	htmlMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><body>Sign in</body></html>"))
	}))
	defer htmlMock.Close()

	// Partial failure: status succeeds, but /api/v3/movie fails with 500 -> TestConnection must report OK=false!
	partialMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/system/status" {
			_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.16.0"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer partialMock.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	mSvc := movies.NewService(dbm)
	bSvc := bridge.NewService(mSvc, tv.NewService(dbm), indexers.NewService(dbm, mSvc))
	ctx := context.Background()

	rHTML, err := bSvc.TestConnection(ctx, bridge.MigrateInput{App: "radarr", BaseURL: htmlMock.URL + "/api/v3", APIKey: "k"})
	if err != nil || rHTML.OK || !strings.Contains(strings.ToLower(rHTML.Detail), "html login page") {
		t.Fatalf("expected HTML login page failure, got %+v err=%v", rHTML, err)
	}

	rPart, err := bSvc.TestConnection(ctx, bridge.MigrateInput{App: "radarr", BaseURL: partialMock.URL, APIKey: "k"})
	if err != nil || rPart.OK {
		t.Fatalf("expected TestConnection to fail honestly when item count fails, got %+v err=%v", rPart, err)
	}
}
