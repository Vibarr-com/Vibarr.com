package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// POST /api/v1/movies/{id}/grab stays owner-only. A release that is lower quality than the file in
// the slot is answered with 409 downgrade_needs_confirmation until the request sets confirm_downgrade.
func TestManualGrabOfLowerQualityReleaseNeedsConfirmation(t *testing.T) {
	srv, _, dbm, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ctx := context.Background()

	feed := startFakeIndexerRSS(t, `
		<item>
			<title>Sintel.2010.720p.WEB-DL.x264-GRP</title>
			<link>https://nzb.local/get?id=1</link>
			<pubDate>Fri, 11 Dec 2026 01:00:00 +0000</pubDate>
			<enclosure length="2147483648" type="application/x-nzb"/>
		</item>
	`)
	do := func(cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do(ownerCookie, http.MethodPost, "/api/v1/indexers",
		fmt.Sprintf(`{"name":"Mock","protocol":"newznab","base_url":%q,"api_key":"k"}`, feed.URL)); rec.Code != http.StatusCreated {
		t.Fatalf("add indexer: %d %s", rec.Code, rec.Body.String())
	}
	movRec := do(ownerCookie, http.MethodPost, "/api/v1/movies", `{"title":"Sintel","year":2010,"slots":[{"label":"main","profile":"any"}]}`)
	if movRec.Code != http.StatusCreated {
		t.Fatalf("add movie: %d %s", movRec.Code, movRec.Body.String())
	}
	var mov struct {
		ID    int64 `json:"id"`
		Slots []struct {
			ID int64 `json:"id"`
		} `json:"slots"`
	}
	_ = json.Unmarshal(movRec.Body.Bytes(), &mov)
	slotID := mov.Slots[0].ID
	const filePath = "Movies/Sintel (2010)/Sintel (2010).mkv"
	if _, err := dbm.Main.ExecContext(ctx,
		`UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = 8000000000, measured_quality = '{"resolution":"1080p","source":"bluray","codec":"h264"}' WHERE id = ?`,
		filePath, slotID); err != nil {
		t.Fatalf("seed slot: %v", err)
	}

	srch := do(ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/search", mov.ID), fmt.Sprintf(`{"slot_id":%d}`, slotID))
	if srch.Code != http.StatusOK {
		t.Fatalf("search: %d %s", srch.Code, srch.Body.String())
	}
	var out struct {
		Candidates []struct {
			ID       string `json:"candidate_id"`
			Accepted bool   `json:"accepted"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal(srch.Body.Bytes(), &out)
	if len(out.Candidates) != 1 {
		t.Fatalf("want 1 candidate, got %s", srch.Body.String())
	}
	cand := out.Candidates[0].ID
	grabPath := fmt.Sprintf("/api/v1/movies/%d/grab", mov.ID)
	plain := fmt.Sprintf(`{"candidate_id":%q,"slot_id":%d,"force":true}`, cand, slotID)
	confirmed := fmt.Sprintf(`{"candidate_id":%q,"slot_id":%d,"force":true,"confirm_downgrade":true}`, cand, slotID)

	downloads := func() int {
		var n int
		if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM downloads").Scan(&n); err != nil {
			t.Fatalf("count downloads: %v", err)
		}
		return n
	}
	slotFile := func() string {
		var p string
		if err := dbm.Main.QueryRowContext(ctx, "SELECT file_path FROM slots WHERE id = ?", slotID).Scan(&p); err != nil {
			t.Fatalf("read slot: %v", err)
		}
		return p
	}

	rec := do(ownerCookie, http.MethodPost, grabPath, plain)
	var ask struct {
		Code      string `json:"code"`
		Current   string `json:"current"`
		Candidate string `json:"candidate"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &ask)
	if rec.Code != http.StatusConflict || ask.Code != "downgrade_needs_confirmation" || ask.Current != "1080p BluRay" || ask.Candidate != "720p WEB" {
		t.Fatalf("grab of a 720p release over a 1080p file: got %d %s, want 409 downgrade_needs_confirmation 1080p BluRay -> 720p WEB", rec.Code, rec.Body.String())
	}
	if n := downloads(); n != 0 {
		t.Fatalf("unconfirmed downgrade queued %d downloads", n)
	}
	if got := slotFile(); got != filePath {
		t.Fatalf("unconfirmed downgrade changed the slot file to %q", got)
	}

	if rec := do(nil, http.MethodPost, grabPath, confirmed); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous confirmed grab: got %d want 401", rec.Code)
	}
	for name, ck := range map[string]*http.Cookie{"member": memberCookie, "kid": kidCookie} {
		if rec := do(ck, http.MethodPost, grabPath, confirmed); rec.Code != http.StatusForbidden {
			t.Fatalf("%s confirmed grab: got %d want 403", name, rec.Code)
		}
	}
	if n := downloads(); n != 0 {
		t.Fatalf("non-owner requests queued %d downloads", n)
	}

	if rec := do(ownerCookie, http.MethodPost, grabPath, confirmed); rec.Code != http.StatusCreated {
		t.Fatalf("confirmed grab: %d %s", rec.Code, rec.Body.String())
	}
	if n := downloads(); n != 1 {
		t.Fatalf("confirmed grab queued %d downloads, want 1", n)
	}
}
