package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestCastLinkEndsWithTheSignInBehindIt(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, "movie.mp4"), []byte("0000ftypisom0000"), 0o600); err != nil {
		t.Fatal(err)
	}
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
	h := srv.Handler()
	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	rawMedia, _ := json.Marshal(mediaDir)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
			string(rawMedia), time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	const home, away = "192.168.1.50:40000", "203.0.113.7:40000"
	mint := func(t *testing.T, apiKey string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9705/api/v1/player/cast-token", bytes.NewReader([]byte(`{"path":"movie.mp4"}`)))
		req.RemoteAddr = home
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("X-Api-Key", apiKey)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out struct {
			StreamURL string `json:"stream_url"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.StreamURL == "" {
			t.Fatalf("make cast link = %d %s", rec.Code, rec.Body.String())
		}
		return out.StreamURL
	}
	play := func(t *testing.T, link, from string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+link, nil)
		req.RemoteAddr = from
		req.Header.Set("Origin", "https://receiver.example.com") // what a cast receiver sends
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("play from %s = %d %s, want %d", from, rec.Code, rec.Body.String(), want)
		}
	}
	signed := func(t *testing.T, method string) string {
		t.Helper()
		tok, err := srv.signCastToken(ctx, castTokenClaims{UserID: owner.ID, Role: "owner", Method: method, Path: "movie.mp4", Exp: time.Now().Add(time.Hour).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		return "/api/v1/player/cast/stream?ct=" + tok
	}

	t.Run("home network", func(t *testing.T) {
		srv.setAuthMode("local_bypass")
		link := mint(t, "")
		play(t, link, home, http.StatusOK)
		play(t, link, away, http.StatusUnauthorized)
		play(t, link, "127.0.0.1:40000", http.StatusUnauthorized) // a forwarder on this machine
		srv.setAuthMode("login")
		play(t, link, home, http.StatusUnauthorized)
	})
	t.Run("no sign-in", func(t *testing.T) {
		srv.setAuthMode("no_auth")
		link := mint(t, "")
		play(t, link, home, http.StatusOK)
		srv.setAuthMode("login")
		play(t, link, home, http.StatusUnauthorized)
	})
	t.Run("API key", func(t *testing.T) {
		srv.setAuthMode("login")
		prefix, key, err := authSvc.CreateAPIKey(ctx, owner.ID, "Player", []string{auth.ScopeRead, auth.ScopeWrite})
		if err != nil {
			t.Fatal(err)
		}
		link := mint(t, key)
		play(t, link, away, http.StatusOK)
		if err := authSvc.RevokeAPIKey(ctx, prefix); err != nil {
			t.Fatal(err)
		}
		play(t, link, away, http.StatusUnauthorized)
	})
	t.Run("proxy", func(t *testing.T) {
		srv.setAuthMode("proxy_auth")
		link := signed(t, "proxy")
		play(t, link, home, http.StatusOK)
		t.Setenv("VIBARR_DISABLE_PROXY_AUTH", "1")
		play(t, link, home, http.StatusUnauthorized)
		t.Setenv("VIBARR_DISABLE_PROXY_AUTH", "")
		srv.setAuthMode("login")
		play(t, link, home, http.StatusUnauthorized)
	})
	t.Run("Cloudflare", func(t *testing.T) {
		link := signed(t, "cloudflare_access")
		play(t, link, home, http.StatusUnauthorized)
		c := srv.cloudflare
		setMap := func(ids []CloudflareIdentity) {
			c.mu.Lock()
			c.cfg.IdentityLogin = true
			c.cfg.IdentityMap = ids
			c.verifier = c.newVerifier("team", "audience")
			c.mu.Unlock()
		}
		setMap([]CloudflareIdentity{{Email: "me@example.com", UserID: owner.ID, Username: "owner"}})
		play(t, link, home, http.StatusOK)
		setMap(nil)
		play(t, link, home, http.StatusUnauthorized)
	})
	t.Run("unknown sign-in", func(t *testing.T) {
		play(t, signed(t, ""), home, http.StatusUnauthorized)
	})
}
