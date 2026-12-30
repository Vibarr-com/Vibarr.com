package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPatchMovieSlotUpdatesProfileAndEnforcesRBAC(t *testing.T) {
	srv, _, dbm, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	doReq := func(ck *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Create a movie with two slots and mark slot 1 available with a file path.
	addRec := doReq(ownerCookie, http.MethodPost, "/api/v1/movies", `{
		"title":"Blade Runner",
		"year":1982,
		"slots":[
			{"label":"Main","profile":"1080p-direct","edition":"Standard"},
			{"label":"4K","profile":"2160p-dv-remux","edition":"Final Cut"}
		]
	}`)
	if addRec.Code != http.StatusCreated {
		t.Fatalf("add movie: %d %s", addRec.Code, addRec.Body.String())
	}
	var mov struct {
		ID    int64 `json:"id"`
		Slots []struct {
			ID      int64  `json:"id"`
			Label   string `json:"label"`
			Profile string `json:"profile"`
			Edition string `json:"edition"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(addRec.Body.Bytes(), &mov); err != nil || len(mov.Slots) != 2 {
		t.Fatalf("decode movie: %v %s", err, addRec.Body.String())
	}
	slot1ID := mov.Slots[0].ID
	if _, err := dbm.Main.Exec(`UPDATE slots SET status = 'available', file_path = '/media/Movies/Blade Runner (1982)/Blade Runner.mkv' WHERE id = ?`, slot1ID); err != nil {
		t.Fatalf("seed slot file: %v", err)
	}

	patchPath := fmt.Sprintf("/api/v1/movies/%d/slots/%d", mov.ID, slot1ID)

	// RBAC: anonymous 401, member 403, kid 403.
	if rec := doReq(nil, http.MethodPatch, patchPath, `{"profile":"2160p-dv-remux"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon PATCH slot = %d, want 401", rec.Code)
	}
	if rec := doReq(memberCookie, http.MethodPatch, patchPath, `{"profile":"2160p-dv-remux"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("member PATCH slot = %d, want 403", rec.Code)
	}
	if rec := doReq(kidCookie, http.MethodPatch, patchPath, `{"profile":"2160p-dv-remux"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("kid PATCH slot = %d, want 403", rec.Code)
	}

	// Validation: unknown profile -> 400, duplicate label -> 409, unknown slot -> 404.
	if rec := doReq(ownerCookie, http.MethodPatch, patchPath, `{"profile":"no-such-profile"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown profile PATCH = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := doReq(ownerCookie, http.MethodPatch, patchPath, `{"label":"4K"}`); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate label PATCH = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if rec := doReq(ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/movies/%d/slots/999999", mov.ID), `{"profile":"2160p-dv-remux"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing slot PATCH = %d %s, want 404", rec.Code, rec.Body.String())
	}

	// Owner update succeeds and preserves existing file_path and status.
	okRec := doReq(ownerCookie, http.MethodPatch, patchPath, `{"profile":"2160p-dv-remux","edition":"Director's Cut","label":"Main DC"}`)
	if okRec.Code != http.StatusOK {
		t.Fatalf("owner PATCH slot = %d %s, want 200", okRec.Code, okRec.Body.String())
	}
	var updated struct {
		ID       int64  `json:"id"`
		Label    string `json:"label"`
		Profile  string `json:"profile"`
		Edition  string `json:"edition"`
		Status   string `json:"status"`
		FilePath string `json:"file_path"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated slot: %v", err)
	}
	if updated.Profile != "2160p-dv-remux" || updated.Edition != "Director's Cut" || updated.Label != "Main DC" {
		t.Fatalf("unexpected updated slot fields: %+v", updated)
	}
	if updated.Status != "available" || updated.FilePath != "/media/Movies/Blade Runner (1982)/Blade Runner.mkv" {
		t.Fatalf("PATCH slot clobbered file/status: %+v", updated)
	}
}
