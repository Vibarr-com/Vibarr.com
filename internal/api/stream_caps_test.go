package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func newCapTestServer(t *testing.T) (*Server, *httptest.Server, *http.Cookie, string) {
	t.Helper()
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	if _, err := authSvc.CreateOwner(context.Background(), "owner", "StrongPassword!1"); err != nil {
		t.Fatalf("CreateOwner: %v", err)
	}
	member, err := authSvc.CreateHouseholdUser(context.Background(), auth.CreateUserInput{
		Username: "member1", Password: "MemberPass!1", Role: "member",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	tok, err := authSvc.CreateSession(context.Background(), member.ID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := srv.writeGeneralSettings(context.Background(), map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatalf("set media_dir: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, &http.Cookie{Name: auth.SessionCookieName, Value: tok}, mediaDir
}

func TestDecisionEvaluateRejectsExcessiveCandidateCount(t *testing.T) {
	_, ts, memberCookie, _ := newCapTestServer(t)

	cands := make([]map[string]any, 300)
	for i := range cands {
		cands[i] = map[string]any{"title": fmt.Sprintf("Movie.2026.1080p.WEB-DL-%d", i), "size_bytes": 1000000}
	}
	raw, _ := json.Marshal(map[string]any{
		"profile_id": "1080p-direct",
		"candidates": cands,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/decision/evaluate", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(memberCookie)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST decision/evaluate: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("decision/evaluate with 300 candidates = %d, want 400", resp.StatusCode)
	}
}

func TestPlayerStreamEnforcesPerUserConcurrencyCap(t *testing.T) {
	_, ts, memberCookie, mediaDir := newCapTestServer(t)

	// Write an 8 MiB file so unread HTTP streaming responses stay active inside handlePlayerStream
	// rather than finishing into the kernel socket buffer immediately.
	videoPath := filepath.Join(mediaDir, "movie.mp4")
	f, err := os.Create(videoPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(8 << 20); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	var open []*http.Response
	defer func() {
		for _, r := range open {
			_ = r.Body.Close()
		}
	}()

	got429 := false
	for i := 0; i < 12; i++ {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/player/stream?path=movie.mp4", nil)
		req.AddCookie(memberCookie)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("stream request %d: %v", i, err)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			if strings.TrimSpace(resp.Header.Get("Retry-After")) == "" {
				t.Errorf("429 stream response missing Retry-After header")
			}
			_ = resp.Body.Close()
			got429 = true
			break
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			t.Fatalf("unexpected stream status %d on request %d", resp.StatusCode, i)
		}
		open = append(open, resp)
	}
	if !got429 {
		t.Fatalf("opened %d concurrent streams as a member without hitting a 429 concurrency cap", len(open))
	}
}

func TestPlayerSubtitleEnforcesConcurrencyCapAndReleasesSlot(t *testing.T) {
	srv, ts, memberCookie, mediaDir := newCapTestServer(t)

	subPath := filepath.Join(mediaDir, "movie.srt")
	if err := os.WriteFile(subPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Fill every subtitle slot to deterministically simulate peak concurrent subtitle rendering.
	for i := 0; i < cap(srv.subtitleSem); i++ {
		srv.subtitleSem <- struct{}{}
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/player/subtitle?path=movie.srt", nil)
	req.AddCookie(memberCookie)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("saturated subtitle request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("subtitle request while saturated = %d, want 429", resp.StatusCode)
	}
	if strings.TrimSpace(resp.Header.Get("Retry-After")) == "" {
		t.Errorf("429 subtitle response missing Retry-After header")
	}

	// Release one slot and confirm the next subtitle request succeeds and returns its slot cleanly.
	<-srv.subtitleSem
	req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/player/subtitle?path=movie.srt", nil)
	req2.AddCookie(memberCookie)
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatalf("subtitle request after release: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("subtitle request after slot release = %d, want 200", resp2.StatusCode)
	}
	// Drain remaining test-held tokens and confirm zero leaked slots.
	for i := 0; i < cap(srv.subtitleSem)-1; i++ {
		<-srv.subtitleSem
	}
	if len(srv.subtitleSem) != 0 {
		t.Fatalf("subtitleSem leaked %d slot(s)", len(srv.subtitleSem))
	}
}
