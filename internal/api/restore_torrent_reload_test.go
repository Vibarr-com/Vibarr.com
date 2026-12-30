package api

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
)

func TestRestoreAppliesTheRestoredTorrentSettings(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        string
		limit       int
		wantEnabled bool
	}{
		{"Usenet only", "usenet", 100, false},
		{"another speed limit", "both", 100, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newInternalTestServer(t)
			s.SetBackupKDF(backup.KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1, ChunkSize: 64 * 1024})
			dl := s.downloads
			dl.SetBuiltInTorrentVPNCheck(func(context.Context) (bool, string) { return false, "test VPN is down" })
			t.Cleanup(func() { dl.CloseWithTimeout(10 * time.Second) })
			ctx := context.Background()
			owner, err := s.auth.CreateOwner(ctx, "owner1", "StrongPass123!")
			if err != nil {
				t.Fatal(err)
			}
			tok, err := s.auth.CreateSession(ctx, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			h := s.Handler()
			post := func(path, contentType string, body io.Reader) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequest(http.MethodPost, path, body)
				req.Header.Set("Content-Type", contentType)
				req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
				}
				return rec
			}
			save := func(mode string, limit int) {
				t.Helper()
				if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'download_mode', ?, '2026-01-01T00:00:00Z')
						ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`, `"`+mode+`"`)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				cfg := dl.TorrentSettings(ctx)
				cfg.Enabled, cfg.ListenPort, cfg.DownloadLimitKBps = true, 0, limit
				if _, err := dl.SaveTorrentSettings(ctx, cfg); err != nil {
					t.Fatal(err)
				}
			}

			save(tc.mode, tc.limit)
			const pass = "Restore-Passphrase-2026!"
			archive := post("/api/v1/system/backups/export", "application/json",
				bytes.NewBufferString(`{"passphrase":"`+pass+`","passphrase_confirm":"`+pass+`"}`)).Body.Bytes()

			save("both", 900)
			if cfg := dl.BuiltInTorrent(ctx).Config(); !cfg.Enabled || cfg.DownloadLimitKBps != 900 {
				t.Fatalf("before the restore: enabled=%v limit=%d", cfg.Enabled, cfg.DownloadLimitKBps)
			}

			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			_ = mw.WriteField("passphrase", pass)
			_ = mw.WriteField("confirm", "RESTORE")
			fw, err := mw.CreateFormFile("file", "backup.vbrbak")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fw.Write(archive)
			_ = mw.Close()
			post("/api/v1/system/backups/restore", mw.FormDataContentType(), &body)

			cfg := dl.BuiltInTorrent(ctx).Config()
			if cfg.Enabled != tc.wantEnabled || cfg.DownloadLimitKBps != tc.limit {
				t.Fatalf("after the restore: enabled=%v limit=%d, want %v and %d", cfg.Enabled, cfg.DownloadLimitKBps, tc.wantEnabled, tc.limit)
			}
		})
	}
}
