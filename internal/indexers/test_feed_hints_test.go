package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestTestFeedExplains404And5xxNextSteps(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	svc := NewService(dbm, nil)

	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv404.Close()

	res404, err := svc.TestFeed(context.Background(), "newznab", srv404.URL, "key")
	if err != nil {
		t.Fatalf("TestFeed 404: %v", err)
	}
	if res404.OK || !strings.Contains(strings.ToLower(res404.Detail), "url path") {
		t.Fatalf("404 detail = %q, expected plain URL-path guidance", res404.Detail)
	}

	srv502 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer srv502.Close()

	res502, err := svc.TestFeed(context.Background(), "newznab", srv502.URL, "key")
	if err != nil {
		t.Fatalf("TestFeed 502: %v", err)
	}
	if res502.OK || !strings.Contains(strings.ToLower(res502.Detail), "try again") {
		t.Fatalf("502 detail = %q, expected retry guidance", res502.Detail)
	}
}
