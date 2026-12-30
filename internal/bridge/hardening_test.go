package bridge_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestBridgeIgnoresEnvProxy(t *testing.T) {
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxySrv.Close()

	t.Setenv("HTTP_PROXY", proxySrv.URL)
	t.Setenv("http_proxy", proxySrv.URL)
	t.Setenv("HTTPS_PROXY", proxySrv.URL)
	t.Setenv("https_proxy", proxySrv.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.16.0"}`))
		case "/api/v3/movie":
			_, _ = w.Write([]byte(`[]`))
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
	bSvc := bridge.NewService(mSvc, tv.NewService(dbm), indexers.NewService(dbm, mSvc))

	rep, err := bSvc.TestConnection(context.Background(), bridge.MigrateInput{
		App:     "radarr",
		BaseURL: mock.URL,
		APIKey:  "secret-arr-key",
	})
	if err != nil || !rep.OK {
		t.Fatalf("TestConnection failed: rep=%+v err=%v", rep, err)
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("bridge HTTP transport used env proxy (%d hits); expected direct dial only", proxyHits.Load())
	}
}

func TestBridgeMigrationCapsOversizedArray(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/system/status":
			_, _ = w.Write([]byte(`{"appName":"Prowlarr","version":"1.25.0"}`))
		case "/api/v1/indexer":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("["))
			for i := 0; i < 2005; i++ {
				if i > 0 {
					_, _ = w.Write([]byte(","))
				}
				_, _ = fmt.Fprintf(w, `{"id":%d,"name":"Idx%d","protocol":"torrent","enable":false}`, i+1, i+1)
			}
			_, _ = w.Write([]byte("]"))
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
	bSvc := bridge.NewService(mSvc, tv.NewService(dbm), indexers.NewService(dbm, mSvc))

	_, err = bSvc.Migrate(context.Background(), bridge.MigrateInput{
		App:     "prowlarr",
		BaseURL: mock.URL,
		APIKey:  "prowlarr-key",
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "exceeds maximum supported size") {
		t.Fatalf("expected item-cap rejection error, got %v", err)
	}
}
