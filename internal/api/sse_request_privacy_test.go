package api_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestSSERequestEventsIsolatedPerMember(t *testing.T) {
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

	authSvc := auth.NewService(dbm, 168)
	bus := events.NewBus(dbm)
	srv := api.NewServer(cfg, dbm, authSvc, bus, jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx := context.Background()
	if _, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!"); err != nil {
		t.Fatal(err)
	}
	aliceRow, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "alice",
		Password: "AlicePassword123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "bob",
		Password: "BobPassword123!",
		Role:     "member",
	}); err != nil {
		t.Fatal(err)
	}
	aliceTok, err := authSvc.CreateSession(ctx, aliceRow.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Publish one request event for Bob, one for Alice, and one public library event before Alice connects.
	seedEv, err := bus.Publish(ctx, "movie.added", map[string]any{"title": "Seed"}, "movie", "0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Publish(ctx, "request.created", map[string]any{"title": "Bob Secret Movie", "by": "bob"}, "request", "101"); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Publish(ctx, "request.approved", map[string]any{"title": "Alice Own Movie", "by": "alice"}, "request", "102"); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.Publish(ctx, "movie.added", map[string]any{"title": "Public Library Film"}, "movie", "103"); err != nil {
		t.Fatal(err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: aliceTok})
	req.Header.Set("Last-Event-ID", strconv.FormatInt(seedEv.ID, 10))

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var collected strings.Builder
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		collected.WriteString(line)
		collected.WriteByte('\n')
		if strings.Contains(line, "Public Library Film") {
			cancel()
			break
		}
	}
	body := collected.String()
	if strings.Contains(body, "Bob Secret Movie") {
		t.Fatalf("SSE leaked another household member's request event to Alice:\n%s", body)
	}
	if !strings.Contains(body, "Alice Own Movie") {
		t.Fatalf("expected Alice to receive her own request.approved event:\n%s", body)
	}
	if !strings.Contains(body, "Public Library Film") {
		t.Fatalf("expected Alice to receive public movie.added event:\n%s", body)
	}
}
