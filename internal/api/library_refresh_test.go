package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestLibraryRefreshEndpointAndStatus(t *testing.T) {
	dbm, ts := newSetupTestServer(t)

	// Setup owner account.
	setupBody, _ := json.Marshal(map[string]any{
		"setup_token": "api-tests-setup-token",
		"username":    "owner",
		"password":    "TestPassword123!",
	})
	resp, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", bytes.NewReader(setupBody))
	if err != nil {
		t.Fatalf("setup account: %v", err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup account status=%d", resp.StatusCode)
	}
	cookies := resp.Cookies()
	resp.Body.Close()

	// Unauthenticated POST /api/v1/library/scan must be rejected.
	unauthResp, err := http.Post(ts.URL+"/api/v1/library/scan", "application/json", bytes.NewReader([]byte("{}")))
	if err != nil {
		t.Fatalf("unauth scan: %v", err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated library scan, got %d", unauthResp.StatusCode)
	}

	// Point media_dir to a temp folder and drop a video for a tracked missing movie + approved request.
	mediaDir := t.TempDir()
	now := "2026-12-18T00:00:00Z"
	mediaJSON, _ := json.Marshal(mediaDir)
	err = dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?) ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`, string(mediaJSON), now); err != nil {
			return err
		}
		_, _ = tx.Exec(`UPDATE library_roots SET path = ? WHERE is_main = 1`, mediaDir)
		res, err := tx.Exec(`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('movie', 155, 'The Dark Knight', 2008, 1, ?, ?)`, now, now)
		if err != nil {
			return err
		}
		tid, _ := res.LastInsertId()
		if _, err := tx.Exec(`INSERT INTO slots (title_id, label, profile, edition, status, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'missing', ?, ?)`, tid, now, now); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO requests (user_id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at, updated_at) VALUES (1, 'owner', 'movie', 155, 'The Dark Knight', 2008, 'approved', '', ?, ?)`, now, now)
		return err
	})
	if err != nil {
		t.Fatalf("seed db: %v", err)
	}

	movieFile := filepath.Join(mediaDir, "Movies", "The Dark Knight (2008)", "The.Dark.Knight.2008.1080p.BluRay.mkv")
	if err := os.MkdirAll(filepath.Dir(movieFile), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(movieFile, make([]byte, 4096), 0o644); err != nil {
		t.Fatalf("write movie: %v", err)
	}

	// Owner triggers POST /api/v1/library/scan.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/library/scan", bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	scanResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/v1/library/scan: %v", err)
	}
	defer scanResp.Body.Close()
	if scanResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from library scan, got %d", scanResp.StatusCode)
	}
	var scanBody struct {
		ScannedRoots      int `json:"scanned_roots"`
		Matched           int `json:"matched"`
		RequestsFulfilled int `json:"requests_fulfilled"`
	}
	if err := json.NewDecoder(scanResp.Body).Decode(&scanBody); err != nil {
		t.Fatalf("decode scan body: %v", err)
	}
	if scanBody.ScannedRoots < 1 || scanBody.Matched != 1 || scanBody.RequestsFulfilled != 1 {
		t.Fatalf("unexpected scan response: %+v", scanBody)
	}

	// Owner reads GET /api/v1/library/scan/status.
	stReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/library/scan/status", nil)
	for _, c := range cookies {
		stReq.AddCookie(c)
	}
	stResp, err := http.DefaultClient.Do(stReq)
	if err != nil {
		t.Fatalf("GET /api/v1/library/scan/status: %v", err)
	}
	defer stResp.Body.Close()
	if stResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from scan status, got %d", stResp.StatusCode)
	}
	var stBody struct {
		Running      bool   `json:"running"`
		LastScanAt   string `json:"last_scan_at"`
		IntervalMins int    `json:"interval_mins"`
	}
	if err := json.NewDecoder(stResp.Body).Decode(&stBody); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if stBody.Running || stBody.LastScanAt == "" || stBody.IntervalMins != 15 {
		t.Fatalf("unexpected scan status: %+v", stBody)
	}
}
