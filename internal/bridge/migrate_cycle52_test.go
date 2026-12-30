package bridge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func newTestBridge(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { dbm.Close() })
	mSvc := movies.NewService(dbm)
	return NewService(mSvc, tv.NewService(dbm), indexers.NewService(dbm, mSvc))
}

func TestConnectionTestTimesOutFastOnStalledUpstream(t *testing.T) {
	release := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer stalled.Close()
	defer close(release)

	svc := newTestBridge(t)
	svc.testTimeout = 300 * time.Millisecond

	start := time.Now()
	rep, err := svc.TestConnection(context.Background(), MigrateInput{App: "radarr", BaseURL: stalled.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("TestConnection returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("connection test should fail fast, took %s", elapsed)
	}
	if rep.OK || !strings.Contains(rep.Detail, "Timed out connecting") {
		t.Fatalf("expected friendly timeout detail, got %+v", rep)
	}
}

func TestConnectionTestReportsUnexpectedJSONShapeClearly(t *testing.T) {
	// Status works, but the list endpoint returns a JSON object (e.g. an error envelope) with HTTP 200.
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/system/status" {
			_, _ = w.Write([]byte(`{"appName":"Prowlarr","version":"1.30.0"}`))
			return
		}
		_, _ = w.Write([]byte(`{"message":"not a list"}`))
	}))
	defer mock.Close()

	svc := newTestBridge(t)
	rep, err := svc.TestConnection(context.Background(), MigrateInput{App: "prowlarr", BaseURL: mock.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK || strings.Contains(rep.Detail, "cannot unmarshal") || !strings.Contains(rep.Detail, "did not return Prowlarr API data") {
		t.Fatalf("expected friendly unexpected-payload detail, got %+v", rep)
	}
}

func TestMigrateHumanizesUpstreamErrorsAndRejectsUnknownApp(t *testing.T) {
	svc := newTestBridge(t)
	ctx := context.Background()

	// Closed port -> connection refused must come back as a plain-English hint, not a raw dial error.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	_, err := svc.Migrate(ctx, MigrateInput{App: "radarr", BaseURL: deadURL, APIKey: "k"})
	if err == nil || strings.Contains(err.Error(), "dial tcp") || !strings.Contains(err.Error(), "Radarr") {
		t.Fatalf("expected humanized refused error mentioning Radarr, got %v", err)
	}

	// Non-JSON 200 body on the movie list.
	garbage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/system/status") {
			_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.16.0"}`))
			return
		}
		_, _ = w.Write([]byte(`OK`))
	}))
	defer garbage.Close()
	_, err = svc.Migrate(ctx, MigrateInput{App: "radarr", BaseURL: garbage.URL, APIKey: "k"})
	if err == nil || !strings.Contains(err.Error(), "did not return Radarr API data") {
		t.Fatalf("expected unexpected-payload hint, got %v", err)
	}

	if _, err := svc.Migrate(ctx, MigrateInput{App: "lidarr", BaseURL: garbage.URL, APIKey: "k"}); err == nil || !strings.Contains(err.Error(), "app must be") {
		t.Fatalf("expected unknown app rejection, got %v", err)
	}
}

func TestHumanizeBridgeErrTLSAndScheme(t *testing.T) {
	base := "https://nas.lan:7878"
	if got := humanizeBridgeErr("radarr", base, errors.New(`Get "https://nas.lan:7878/api/v3/system/status": tls: failed to verify certificate: x509: certificate signed by unknown authority`)); !strings.Contains(got, "TLS certificate error") {
		t.Fatalf("TLS hint missing: %s", got)
	}
	if got := humanizeBridgeErr("radarr", base, errors.New(`Get "https://nas.lan:7878/api/v3/system/status": http: server gave HTTP response to HTTPS client`)); !strings.Contains(got, "plain HTTP") {
		t.Fatalf("scheme hint missing: %s", got)
	}
	if got := humanizeBridgeErr("radarr", "http://geoff.lan:7878", errors.New(`dial tcp: lookup geoff.lan: no such host`)); !strings.Contains(got, "Cannot resolve host") {
		t.Fatalf("DNS hint wrong: %s", got)
	}
}
