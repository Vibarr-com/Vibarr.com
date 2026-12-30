package api_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

// If the global blacklist cannot be read, creating a request must be refused (500), never let through.
func TestCycle61CreateRequestFailsClosedWhenBlacklistUnreadable(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", bytes.NewBufferString(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup: err=%v", err)
	}
	cookies := resp.Cookies()
	resp.Body.Close()

	// Simulate a broken blacklist store: the lookup query now errors.
	if _, err := dbm.Main.Exec("ALTER TABLE media_blacklist RENAME TO media_blacklist_gone"); err != nil {
		t.Fatalf("break blacklist table: %v", err)
	}

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/requests",
		strings.NewReader(`{"tmdb_id":603,"media_type":"movie","title":"Some Film","year":1999}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	out, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Body.Close()
	if out.StatusCode != http.StatusInternalServerError {
		t.Fatalf("blacklist DB failure must refuse the request with 500, got %d", out.StatusCode)
	}
}
