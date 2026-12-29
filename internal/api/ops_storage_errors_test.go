package api_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
)

func breakSettingsWrites(t *testing.T, e opsRoutesTestEnv) {
	t.Helper()
	ctx := context.Background()
	if err := e.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"CREATE TRIGGER settings_write_blocked BEFORE INSERT ON settings "+
				"BEGIN SELECT RAISE(ABORT, 'storage broke'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCinemaPrioritySaveFailureIsNotShownAsBadInput(t *testing.T) {
	e := setupOpsRoutesServer(t)
	rr := e.doReq(t, http.MethodPut, "/api/v1/downloads/cinema-priority", map[string]any{"enabled": false}, e.ownerCookie, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("valid save = %d %s", rr.Code, rr.Body.String())
	}
	rr = e.doReq(t, http.MethodPut, "/api/v1/downloads/cinema-priority", map[string]any{
		"enabled": true, "quiet_hours_enabled": true, "quiet_start_hour": 3, "quiet_end_hour": 3,
	}, e.ownerCookie, "")
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "speed cap") {
		t.Fatalf("invalid config = %d %s, want 400 saying what to change", rr.Code, rr.Body.String())
	}

	breakSettingsWrites(t, e)
	rr = e.doReq(t, http.MethodPut, "/api/v1/downloads/cinema-priority", map[string]any{"enabled": false}, e.ownerCookie, "")
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("failed save = %d %s, want 500", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "storage broke") {
		t.Fatalf("database error reached the answer: %s", rr.Body.String())
	}
}

func TestBackupMirrorSaveFailureIsNotShownAsBadInput(t *testing.T) {
	e := setupOpsRoutesServer(t)
	rr := e.doReq(t, http.MethodPut, "/api/v1/backups/mirror", map[string]any{
		"enabled": true, "target_dir": e.mirrorDir, "keep_last": 3,
	}, e.ownerCookie, "")
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "passphrase") {
		t.Fatalf("enable without passphrase = %d %s, want 400 asking for a passphrase", rr.Code, rr.Body.String())
	}
	rr = e.doReq(t, http.MethodPut, "/api/v1/backups/mirror", map[string]any{
		"enabled": false, "target_dir": "relative/dir", "keep_last": 3,
	}, e.ownerCookie, "")
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "absolute") {
		t.Fatalf("relative target = %d %s, want 400 explaining the path", rr.Code, rr.Body.String())
	}

	breakSettingsWrites(t, e)
	rr = e.doReq(t, http.MethodPut, "/api/v1/backups/mirror", map[string]any{
		"enabled": false, "target_dir": e.mirrorDir, "keep_last": 3,
	}, e.ownerCookie, "")
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("failed save = %d %s, want 500", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "storage broke") {
		t.Fatalf("database error reached the answer: %s", rr.Body.String())
	}
}
