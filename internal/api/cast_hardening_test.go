package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestCastSubtitleRejectsUnsafeSidecarAndOutOfRangeEmbedded(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, "movie.mkv"), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, "secret.txt"), []byte("secret"), 0o600); err != nil {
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

	bus := events.NewBus(dbm)
	queue := jobs.NewQueue(dbm)
	authSvc := auth.NewService(dbm, 168)
	srv := NewServer(cfg, dbm, authSvc, bus, queue)

	ctx := context.Background()
	u, err := authSvc.CreateOwner(ctx, "castowner", "CastPass123!")
	if err != nil {
		t.Fatal(err)
	}
	_, rawKey, err := authSvc.CreateAPIKey(ctx, u.ID, "cast", []string{"read"})
	if err != nil {
		t.Fatal(err)
	}
	keyUser, err := authSvc.VerifyAPIKey(ctx, rawKey)
	if err != nil {
		t.Fatal(err)
	}
	keyID := keyUser.APIKeyID
	rawMedia, _ := json.Marshal(mediaDir)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			string(rawMedia), now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		claims castTokenClaims
	}{
		{
			name: "non-subtitle sidecar extension rejected",
			claims: castTokenClaims{
				UserID:   u.ID,
				Role:     u.Role,
				Method:   "api_key",
				APIKeyID: keyID,
				Path:     "movie.mkv",
				Subtitle: "secret.txt",
				Exp:      time.Now().UTC().Add(time.Hour).Unix(),
			},
		},
		{
			name: "out-of-range embedded subtitle index rejected",
			claims: castTokenClaims{
				UserID:   u.ID,
				Role:     u.Role,
				Method:   "api_key",
				APIKeyID: keyID,
				Path:     "movie.mkv",
				Subtitle: "embedded:999",
				Exp:      time.Now().UTC().Add(time.Hour).Unix(),
			},
		},
		{
			name: "non-video path for embedded subtitle rejected",
			claims: castTokenClaims{
				UserID:   u.ID,
				Role:     u.Role,
				Method:   "api_key",
				APIKeyID: keyID,
				Path:     "secret.txt",
				Subtitle: "embedded:0",
				Exp:      time.Now().UTC().Add(time.Hour).Unix(),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok, err := srv.signCastToken(ctx, tc.claims)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/player/cast/subtitle?ct="+url.QueryEscape(tok), nil)
			rec := httptest.NewRecorder()
			srv.handleCastSubtitle(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
			}
		})
	}
}
