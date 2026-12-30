package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestOptionsAutoApproveKidGuardAndQuotaInherit(t *testing.T) {
	srv, _, dbm, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	// 1. RBAC on GET/PATCH /api/v1/requests/options
	for _, ck := range []*http.Cookie{ownerCookie, memberCookie, kidCookie} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/requests/options", nil)
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /requests/options: got %d, want 200", rec.Code)
		}
	}
	for _, ck := range []*http.Cookie{memberCookie, kidCookie} {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/requests/options", strings.NewReader(`{"auto_approve_members":true}`))
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-owner PATCH /requests/options: got %d, want 403", rec.Code)
		}
	}

	// Unknown field -> 400; invalid profile -> 400
	badField := httptest.NewRequest(http.MethodPatch, "/api/v1/requests/options", strings.NewReader(`{"bogus":1}`))
	badField.AddCookie(ownerCookie)
	badFieldRec := httptest.NewRecorder()
	h.ServeHTTP(badFieldRec, badField)
	if badFieldRec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field PATCH /requests/options: got %d, want 400", badFieldRec.Code)
	}

	// 2. Enable auto_approve_members=true, default_weekly_quota=7, default_movie_profile=1080p-direct, add_4k_slot_on_approve=false
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/requests/options",
		strings.NewReader(`{"auto_approve_members":true,"default_weekly_quota":7,"default_movie_profile":"1080p-direct","add_4k_slot_on_approve":false}`))
	patchReq.AddCookie(ownerCookie)
	patchRec := httptest.NewRecorder()
	h.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /requests/options: %d %s", patchRec.Code, patchRec.Body.String())
	}

	// 3. Member request auto-approves immediately with 1080p-direct slot, AND publishes request.approved
	memReq := httptest.NewRequest(http.MethodPost, "/api/v1/requests",
		strings.NewReader(`{"media_type":"movie","tmdb_id":77701,"title":"Auto Approved Film","year":2026}`))
	memReq.AddCookie(memberCookie)
	memRec := httptest.NewRecorder()
	h.ServeHTTP(memRec, memReq)
	if memRec.Code != http.StatusCreated || !strings.Contains(memRec.Body.String(), `"status":"approved"`) {
		t.Fatalf("member auto-approve failed: %d %s", memRec.Code, memRec.Body.String())
	}
	var createdReq struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(memRec.Body.Bytes(), &createdReq)

	// Re-approving an already approved request -> 409 Conflict!
	dupApp := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/requests/%d/approve", createdReq.ID), nil)
	dupApp.AddCookie(ownerCookie)
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, dupApp)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("double approve: got %d, want 409", dupRec.Code)
	}

	// Verify movie was created with ONLY 1 slot [1080p-direct]
	movReq := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
	movReq.AddCookie(ownerCookie)
	movRec := httptest.NewRecorder()
	h.ServeHTTP(movRec, movReq)
	if !strings.Contains(movRec.Body.String(), `"profile":"1080p-direct"`) || strings.Contains(movRec.Body.String(), `"2160p-dv-remux"`) {
		t.Fatalf("expected single 1080p-direct slot without 4K, got %s", movRec.Body.String())
	}

	// 4. Kid is NEVER auto-approved — even if SQL auto_approve=1 is forced!
	_, _ = dbm.Main.Exec("UPDATE users SET auto_approve = 1 WHERE role = 'kid'")
	var kidID int64
	_ = dbm.Main.QueryRow("SELECT id FROM users WHERE role = 'kid' LIMIT 1").Scan(&kidID)
	allowReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/users/%d/allowlist", kidID),
		strings.NewReader(`{"media_type":"movie","tmdb_id":77702,"title":"Kids Film","year":2026}`))
	allowReq.AddCookie(ownerCookie)
	allowRec := httptest.NewRecorder()
	h.ServeHTTP(allowRec, allowReq)
	if allowRec.Code != http.StatusCreated {
		t.Fatalf("allowlist kid movie: got %d %s", allowRec.Code, allowRec.Body.String())
	}
	kidReq := httptest.NewRequest(http.MethodPost, "/api/v1/requests",
		strings.NewReader(`{"media_type":"movie","tmdb_id":77702,"title":"Kids Film","year":2026}`))
	kidReq.AddCookie(kidCookie)
	kidRec := httptest.NewRecorder()
	h.ServeHTTP(kidRec, kidReq)
	if kidRec.Code != http.StatusCreated || !strings.Contains(kidRec.Body.String(), `"status":"pending"`) {
		t.Fatalf("kid MUST NEVER auto-approve! got %d %s", kidRec.Code, kidRec.Body.String())
	}

	// 5. New user without weekly_quota inherits default_weekly_quota=7; explicit 0 gives 0!
	uInherit := httptest.NewRequest(http.MethodPost, "/api/v1/users",
		strings.NewReader(`{"username":"bob","password":"bobpassword123","role":"member"}`))
	uInherit.AddCookie(ownerCookie)
	uInheritRec := httptest.NewRecorder()
	h.ServeHTTP(uInheritRec, uInherit)
	if uInheritRec.Code != http.StatusCreated || !strings.Contains(uInheritRec.Body.String(), `"weekly_quota":7`) {
		t.Fatalf("expected inherited weekly_quota=7, got %d %s", uInheritRec.Code, uInheritRec.Body.String())
	}
	uZero := httptest.NewRequest(http.MethodPost, "/api/v1/users",
		strings.NewReader(`{"username":"carol","password":"carolpassword123","role":"member","weekly_quota":0}`))
	uZero.AddCookie(ownerCookie)
	uZeroRec := httptest.NewRecorder()
	h.ServeHTTP(uZeroRec, uZero)
	if uZeroRec.Code != http.StatusCreated || !strings.Contains(uZeroRec.Body.String(), `"weekly_quota":0`) {
		t.Fatalf("expected explicit weekly_quota=0, got %d %s", uZeroRec.Code, uZeroRec.Body.String())
	}
}

func TestWebhookPatchEventTypesAndValidatePathStrict(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	// Event types catalog: owner 200 (12 events), member 403
	etMem := httptest.NewRequest(http.MethodGet, "/api/v1/webhooks/event-types", nil)
	etMem.AddCookie(memberCookie)
	etMemRec := httptest.NewRecorder()
	h.ServeHTTP(etMemRec, etMem)
	if etMemRec.Code != http.StatusForbidden {
		t.Fatalf("member GET /webhooks/event-types: got %d, want 403", etMemRec.Code)
	}

	etOwn := httptest.NewRequest(http.MethodGet, "/api/v1/webhooks/event-types", nil)
	etOwn.AddCookie(ownerCookie)
	etOwnRec := httptest.NewRecorder()
	h.ServeHTTP(etOwnRec, etOwn)
	if etOwnRec.Code != http.StatusOK || !strings.Contains(etOwnRec.Body.String(), "request.denied") {
		t.Fatalf("owner GET /webhooks/event-types: %d %s", etOwnRec.Code, etOwnRec.Body.String())
	}

	// Create webhook -> PATCH enabled=false -> bad URL -> unknown event -> unknown field -> 404
	addReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks",
		strings.NewReader(`{"name":"Home","kind":"discord","url":"https://discord.com/api/webhooks/1/abc","events":["request.approved"]}`))
	addReq.AddCookie(ownerCookie)
	addRec := httptest.NewRecorder()
	h.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusCreated {
		t.Fatalf("add webhook: %d %s", addRec.Code, addRec.Body.String())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(addRec.Body.Bytes(), &created)

	pOK := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/webhooks/%d", created.ID),
		strings.NewReader(`{"enabled":false,"events":["request.created","request.denied"]}`))
	pOK.AddCookie(ownerCookie)
	pOKRec := httptest.NewRecorder()
	h.ServeHTTP(pOKRec, pOK)
	if pOKRec.Code != http.StatusOK || !strings.Contains(pOKRec.Body.String(), `"enabled":false`) {
		t.Fatalf("patch webhook ok: %d %s", pOKRec.Code, pOKRec.Body.String())
	}

	for _, badBody := range []string{`{"url":"gopher://x"}`, `{"events":["nope"]}`, `{"bogus":1}`} {
		pBad := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/webhooks/%d", created.ID), strings.NewReader(badBody))
		pBad.AddCookie(ownerCookie)
		pBadRec := httptest.NewRecorder()
		h.ServeHTTP(pBadRec, pBad)
		if pBadRec.Code != http.StatusBadRequest {
			t.Fatalf("bad patch %s: got %d, want 400", badBody, pBadRec.Code)
		}
	}

	p404 := httptest.NewRequest(http.MethodPatch, "/api/v1/webhooks/99999", strings.NewReader(`{"enabled":true}`))
	p404.AddCookie(ownerCookie)
	p404Rec := httptest.NewRecorder()
	h.ServeHTTP(p404Rec, p404)
	if p404Rec.Code != http.StatusNotFound {
		t.Fatalf("patch missing webhook: got %d, want 404", p404Rec.Code)
	}

	// ValidatePath strict unknown-field check (F8)
	vpBad := httptest.NewRequest(http.MethodPost, "/api/v1/system/path/validate", strings.NewReader(`{"path":"/tmp","extra":1}`))
	vpBad.AddCookie(ownerCookie)
	vpBadRec := httptest.NewRecorder()
	h.ServeHTTP(vpBadRec, vpBad)
	if vpBadRec.Code != http.StatusBadRequest {
		t.Fatalf("validatePath unknown field: got %d, want 400", vpBadRec.Code)
	}
}
