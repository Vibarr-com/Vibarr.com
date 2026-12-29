package bridge_test

import (
	"context"
	"fmt"
	"io"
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

func TestBridgeStreamsLargeRadarrLibraryPast32MiB(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	idxSvc := indexers.NewService(dbm, movSvc)
	svc := bridge.NewService(movSvc, tvSvc, idxSvc)

	// Stream a synthetic ~36 MiB Radarr /api/v3/movie response (exceeding the old 32 MiB cap!)
	// using 7,200 movie entries of ~5 KiB each without allocating the full JSON in the test server.
	pad := strings.Repeat("x", 5100)
	const totalMovies = 7200

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/system/status":
			_, _ = io.WriteString(w, `{"appName":"Radarr","version":"6.0.4.10291"}`)
		case "/api/v3/movie":
			_, _ = io.WriteString(w, "[")
			for i := 0; i < totalMovies; i++ {
				if i > 0 {
					_, _ = io.WriteString(w, ",")
				}
				_, _ = fmt.Fprintf(w, `{"title":"Movie %d","year":2024,"tmdbId":%d,"overview":"%s"}`, i, 10000+i, pad)
			}
			_, _ = io.WriteString(w, "]")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	rep, err := svc.TestConnection(context.Background(), bridge.MigrateInput{
		App:     "radarr",
		BaseURL: ts.URL,
		APIKey:  "test-key",
	})
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if !rep.OK || rep.ItemCount != totalMovies || rep.Version != "6.0.4.10291" {
		t.Fatalf("expected OK with %d items, got %+v", totalMovies, rep)
	}
}

func TestBridgeCountDetectsHTMLWithWrongContentType(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	svc := bridge.NewService(movSvc, tv.NewService(dbm), indexers.NewService(dbm, movSvc))

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/system/status" {
			_, _ = io.WriteString(w, `{"appName":"Radarr","version":"6.0.4"}`)
			return
		}
		_, _ = io.WriteString(w, "   <!DOCTYPE html><html><body>Auth proxy login</body></html>")
	}))
	defer ts.Close()

	rep, err := svc.TestConnection(context.Background(), bridge.MigrateInput{
		App: "radarr", BaseURL: ts.URL, APIKey: "k",
	})
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if rep.OK || !strings.Contains(strings.ToLower(rep.Detail), "html login page") {
		t.Fatalf("expected HTML login hint, got %+v", rep)
	}
}
