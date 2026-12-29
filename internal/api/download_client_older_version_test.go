package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// An install updated from a version that used SABnzbd keeps that entry. It must not count as a
// working downloader, and testing it must explain what happened (owner only).
func TestDownloadClientFromAnOlderVersionIsExplainedNotCounted(t *testing.T) {
	srv, _, dbm, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var sabID int64
	if err := dbm.Main.QueryRow("INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Home SAB', 'sabnzbd', 'http://sab.example.invalid:8080', 0, ?, ?) RETURNING id", now, now).Scan(&sabID); err != nil {
		t.Fatal(err)
	}
	do := func(ck *http.Cookie, method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	rec := do(ownerCookie, http.MethodGet, "/api/v1/dashboard/summary")
	var sum struct {
		Ops struct {
			DownloadClients int `json:"download_clients"`
		} `json:"ops"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("summary: %d %s", rec.Code, rec.Body.String())
	}
	if sum.Ops.DownloadClients != 0 {
		t.Fatalf("home counts %d downloaders, want 0: an old SABnzbd entry cannot download anything", sum.Ops.DownloadClients)
	}

	testPath := fmt.Sprintf("/api/v1/download-clients/%d/test", sabID)
	rec = do(ownerCookie, http.MethodPost, testPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner test of an old entry = %d %s, want 200 with an explanation", rec.Code, rec.Body.String())
	}
	var res struct {
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.OK || !strings.Contains(res.Detail, "no longer supported") {
		t.Fatalf("owner test result = %+v, want not OK with an explanation", res)
	}
	for name, ck := range map[string]*http.Cookie{"member": memberCookie, "kid": kidCookie} {
		if rec := do(ck, http.MethodPost, testPath); rec.Code != http.StatusForbidden {
			t.Fatalf("%s test = %d, want 403", name, rec.Code)
		}
	}
	if rec := do(nil, http.MethodPost, testPath); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous test = %d, want 401", rec.Code)
	}
}
