package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/logring"
)

func newLogsStreamTestServer(t *testing.T) (*Server, *auth.User, string) {
	t.Helper()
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
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	srv.logs = logring.New(32)

	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	return srv, owner, tok
}

func TestSystemLogsStreamFlushesConnectedBannerImmediately(t *testing.T) {
	srv, _, ownerTok := newLogsStreamTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	reqCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/api/v1/system/logs/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("logs stream failed to flush initial headers/banner: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	sc := bufio.NewScanner(resp.Body)
	var lines []string
	for sc.Scan() {
		line := sc.Text()
		lines = append(lines, line)
		if strings.HasPrefix(line, ": connected") {
			cancel()
			break
		}
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "retry: 5000") || !strings.Contains(joined, ": connected") {
		t.Fatalf("expected immediate retry/connected SSE banner on empty log ring, got %q", joined)
	}
}

func TestSystemLogsStreamEnforcesPerUserStreamCap(t *testing.T) {
	srv, owner, ownerTok := newLogsStreamTestServer(t)

	releases := make([]func(), 0, maxEventStreamsPerUser)
	for i := 0; i < maxEventStreamsPerUser; i++ {
		rel, ok := srv.claimEventStream(owner.ID)
		if !ok {
			t.Fatalf("expected claimEventStream slot %d to succeed", i)
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			rel()
		}
	}()

	reqCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/logs/stream", nil).WithContext(reqCtx)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: ownerTok})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when stream cap reached, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429 response")
	}
}
