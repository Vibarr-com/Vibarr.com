package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func TestDailyLimitSentAsHTTP429BacksOffForAnHour(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><error code="500" description="Request limit reached"/>`))
	}))
	defer srv.Close()

	svc := NewService(dbm, nil)
	svc.client = srv.Client()
	ctx := context.Background()

	cooldownLeft := func(id int64) time.Duration {
		t.Helper()
		list, err := svc.List(ctx)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		for _, ix := range list {
			if ix.ID == id {
				if ix.CooldownUntil == nil {
					t.Fatalf("no cooldown recorded: %+v", ix)
				}
				until, err := time.Parse(indexerTimeFormat, *ix.CooldownUntil)
				if err != nil {
					t.Fatalf("cooldown_until %q: %v", *ix.CooldownUntil, err)
				}
				return time.Until(until)
			}
		}
		t.Fatalf("indexer %d not listed", id)
		return 0
	}

	ix, err := svc.Add(ctx, AddIndexerInput{Name: "DailyLimit", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, _, err := svc.SearchAll(ctx, "anything", ""); err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if left := cooldownLeft(ix.ID); left < 50*time.Minute {
		t.Fatalf("search: daily limit backed off for only %s, want about an hour", left.Round(time.Second))
	}
	before := hits
	if _, _, err := svc.SearchAll(ctx, "again", ""); err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if hits != before {
		t.Fatalf("indexer was asked again during its back-off (%d extra requests)", hits-before)
	}

	if _, err := dbm.Main.ExecContext(ctx, "UPDATE indexers SET cooldown_until = NULL, health_status = 'unknown' WHERE id = ?", ix.ID); err != nil {
		t.Fatalf("reset cooldown: %v", err)
	}
	if _, err := svc.Test(ctx, ix.ID); err != nil {
		t.Fatalf("Test: %v", err)
	}
	if left := cooldownLeft(ix.ID); left < 50*time.Minute {
		t.Fatalf("test button: daily limit backed off for only %s, want about an hour", left.Round(time.Second))
	}
}

func TestPlainHTTP429WithoutLimitBodyKeepsShortBackOff(t *testing.T) {
	if wait, _ := rateLimitWait("", []byte("slow down")); wait != 2*time.Minute {
		t.Fatalf("plain 429 wait = %s, want 2m", wait)
	}
	if wait, _ := rateLimitWait("300", []byte(`<error code="500" description="Request limit reached"/>`)); wait != 5*time.Minute {
		t.Fatalf("Retry-After must win over the body: got %s, want 5m", wait)
	}
	if wait, desc := rateLimitWait("", []byte(`<error code="501" description="Download limit reached"/>`)); wait != time.Hour || desc != "Download limit reached" {
		t.Fatalf("download limit: wait=%s desc=%q", wait, desc)
	}
}

func TestShortRateLimitAnswerDoesNotShortenARunningBackOff(t *testing.T) {
	plain429 := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if plain429 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<error code="500" description="Request limit reached"/>`))
	}))
	defer srv.Close()

	svc := newKeyCheckService(t)
	svc.client = srv.Client()
	ctx := context.Background()
	ix, err := svc.Add(ctx, AddIndexerInput{Name: "Limited", Protocol: "newznab", BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, _, err := svc.SearchAll(ctx, "anything", ""); err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	left := func() time.Duration {
		t.Helper()
		got, _, err := svc.getWithKey(ctx, ix.ID)
		if err != nil || got.CooldownUntil == nil {
			t.Fatalf("no cooldown: %+v err=%v", got, err)
		}
		until, err := time.Parse(indexerTimeFormat, *got.CooldownUntil)
		if err != nil {
			t.Fatalf("cooldown_until %q: %v", *got.CooldownUntil, err)
		}
		return time.Until(until)
	}
	if l := left(); l < 50*time.Minute {
		t.Fatalf("limit backed off for %s, want about an hour", l.Round(time.Second))
	}

	plain429 = true
	if _, err := svc.Test(ctx, ix.ID); err != nil {
		t.Fatalf("Test: %v", err)
	}
	if l := left(); l < 50*time.Minute {
		t.Fatalf("a 2-minute answer cut the hour-long back-off down to %s", l.Round(time.Second))
	}
}
