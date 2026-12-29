package apps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestTestConnectionResetsPollBackoffWhenConnected(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/system/status" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"appName":"Sonarr","version":"4.0.9"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	svc := NewService(dbm)
	ctx := context.Background()
	inst, err := svc.Create(ctx, CreateInput{
		AppType: "sonarr",
		Name:    "Main Sonarr",
		BaseURL: srv.URL,
		APIKey:  "secret-key",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Simulate a prior queue poll failure putting this app into cooldown backoff.
	svc.recordPollFailure(inst.ID, "connection refused")
	if rem, _, active := svc.checkBackoff(inst.ID); !active || rem <= 0 {
		t.Fatalf("expected active poll backoff after recordPollFailure, got active=%v rem=%v", active, rem)
	}

	// Successful TestConnection must clear the poll backoff immediately.
	tested, err := svc.TestConnection(ctx, inst.ID)
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if tested.Status != "connected" {
		t.Fatalf("tested.Status = %q, want connected", tested.Status)
	}
	if rem, _, active := svc.checkBackoff(inst.ID); active || rem != 0 {
		t.Fatalf("expected poll backoff cleared after successful TestConnection, got active=%v rem=%v", active, rem)
	}
}
