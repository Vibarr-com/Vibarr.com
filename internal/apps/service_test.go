package apps_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/db"
)

func TestExternalAppsCreateAndTestConnection(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/system/status" && r.Header.Get("X-Api-Key") == "secret123" {
			_ = json.NewEncoder(w).Encode(map[string]string{"appName": "Radarr", "version": "5.14.0"})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer mock.Close()

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := apps.NewService(dbm)
	ctx := context.Background()
	inst, err := svc.Create(ctx, apps.CreateInput{AppType: "radarr", Name: "4K Radarr", BaseURL: mock.URL, APIKey: "secret123"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	tested, err := svc.TestConnection(ctx, inst.ID)
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if tested.Status != "connected" || tested.VersionDetected != "5.14.0" {
		t.Fatalf("expected connected 5.14.0, got %+v", tested)
	}
}
