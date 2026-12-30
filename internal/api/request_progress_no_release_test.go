package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// After an approved request was searched and nothing usable was found, the requester is told so
// instead of "waiting for release grab", which reads as if a search were still running.
func TestRequestProgressSaysWhenTheSearchFoundNothing(t *testing.T) {
	srv, _, dbm, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	t.Cleanup(srv.WaitTVSyncIdle)
	srv.SetMovieSyncSourceForTest(&reqHuntFakeMovieMeta{})
	ctx := context.Background()

	do := func(c *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := do(memberCookie, http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":10378,"title":"Big Buck Bunny","year":2008}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("member request %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if rec := do(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/approve", created.ID), ""); rec.Code != http.StatusOK {
		t.Fatalf("approve %d %s", rec.Code, rec.Body.String())
	}
	srv.WaitTVSyncIdle()

	detail := func(c *http.Cookie) (int, string, string) {
		rec := do(c, http.MethodGet, "/api/v1/requests/progress", "")
		if rec.Code != http.StatusOK {
			return rec.Code, "", ""
		}
		var out struct {
			Progress map[string]struct {
				Stage  string `json:"stage"`
				Detail string `json:"detail"`
			} `json:"progress"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("progress: %v", err)
		}
		p := out.Progress[fmt.Sprint(created.ID)]
		return rec.Code, p.Stage, p.Detail
	}

	if _, _, d := detail(memberCookie); d != "Approved — waiting for release grab" {
		t.Fatalf("before any search the detail is %q", d)
	}

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE slots SET last_searched_at = ? WHERE title_id = (SELECT id FROM titles WHERE tmdb_id = 10378)", time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*http.Cookie{"owner": ownerCookie, "member": memberCookie} {
		code, stage, d := detail(c)
		if code != http.StatusOK || stage != "searching" || d != "Searched — no release found yet" {
			t.Fatalf("%s sees %d %q %q after a search that found nothing", name, code, stage, d)
		}
	}
	if code, _, d := detail(kidCookie); code == http.StatusOK && d != "" {
		t.Fatalf("kid sees another user's request: %q", d)
	}
	if rec := do(nil, http.MethodGet, "/api/v1/requests/progress", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous progress %d", rec.Code)
	}

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO downloads (title_id, slot_id, release_title, protocol, state, last_error, created_at, updated_at)
			SELECT t.id, s.id, 'Big.Buck.Bunny.2008.1080p.x264', 'usenet', 'failed', 'incomplete Usenet download', ?, ?
			FROM titles t JOIN slots s ON s.title_id = t.id WHERE t.tmdb_id = 10378`,
			time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, d := detail(memberCookie); d != "The last download failed" {
		t.Fatalf("after a failed download the detail is %q", d)
	}
	if rec := do(ownerCookie, http.MethodPatch, "/api/v1/settings", `{"failed_download_auto_retry":true}`); rec.Code != http.StatusOK {
		t.Fatalf("turn on retry %d %s", rec.Code, rec.Body.String())
	}
	if _, _, d := detail(memberCookie); d != "The last download failed — looking for another release" {
		t.Fatalf("after a failed download with retry on the detail is %q", d)
	}
}
