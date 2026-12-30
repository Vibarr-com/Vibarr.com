package api

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
)

func failHostingSettingWrites(t *testing.T, s *Server, key string) {
	t.Helper()
	ctx := context.Background()
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TRIGGER hosting_write_fails BEFORE INSERT ON settings WHEN NEW.namespace = 'hosting' AND NEW.key = '"+key+"' BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func hostingSettingSaved(t *testing.T, s *Server, key string) bool {
	t.Helper()
	var n int
	if err := s.db.Main.QueryRow("SELECT COUNT(*) FROM settings WHERE namespace = 'hosting' AND key = ?", key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// One-click apply saves an undo point, the hosting settings and the Cloudflare settings. When any
// of them cannot be saved, nothing may be left applied or saved.
func TestCloudflareApplyIsAllOrNothing(t *testing.T) {
	body := `{"setup":"proxied","public_host":"vibarr.example.com"}`
	hdr := tunnelHeaders("")
	hdr["X-Forwarded-For"] = cfVisitorIP + ", 104.16.0.10"
	for _, failing := range []string{cloudflareSettingsKey, hostingKey} {
		t.Run(failing, func(t *testing.T) {
			f := newCloudflareFixture(t)
			hadHosting := hostingSettingSaved(t, f.s, hostingKey)
			hadCloudflare := hostingSettingSaved(t, f.s, cloudflareSettingsKey)
			failHostingSettingWrites(t, f.s, failing)
			before := len(f.s.hosting.getConfig().TrustedProxies)
			rec := f.do(http.MethodPost, "/api/v1/system/cloudflare/apply", body, cfLANClient, f.owner, hdr)
			if rec.Code == http.StatusOK {
				t.Fatalf("apply reported success although a save failed: %s", rec.Body.String())
			}
			if got := len(f.s.hosting.getConfig().TrustedProxies); got != before {
				t.Errorf("trusted proxies changed from %d to %d by a failed apply", before, got)
			}
			if hostingSettingSaved(t, f.s, cloudflareUndoSettingsKey) {
				t.Errorf("a failed apply left an undo point behind")
			}
			if hostingSettingSaved(t, f.s, hostingKey) != hadHosting || hostingSettingSaved(t, f.s, cloudflareSettingsKey) != hadCloudflare {
				t.Errorf("a failed apply saved part of its settings")
			}
		})
	}
}
