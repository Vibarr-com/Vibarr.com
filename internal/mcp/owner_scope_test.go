package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/mcp"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

func callMCPAs(t *testing.T, h *mcp.Handler, u *auth.User, method string, params any) map[string]any {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithUser(req.Context(), u))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("MCP %s HTTP %d: %s", method, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode MCP response: %v (%s)", err, rec.Body.String())
	}
	return out
}

func TestMCPOwnerAPIKeysRequireAdminScopeForOwnerToolsAndPrivileges(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	movSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	reqSvc := requests.NewService(dbm, movSvc, tvSvc)
	h := mcp.NewHandler(mcp.Deps{
		DB:       dbm,
		Requests: reqSvc,
		Movies:   movSvc,
		MediaDir: func(context.Context) string { return "/secret/media/root" },
	})

	ownerROKey := &auth.User{ID: 1, Username: "owner", Role: "owner", AuthMethod: "api_key", Scopes: []string{auth.ScopeRead}}
	ownerWriteKey := &auth.User{ID: 1, Username: "owner", Role: "owner", AuthMethod: "api_key", Scopes: []string{auth.ScopeMCPWrite}}
	ownerAdminKey := &auth.User{ID: 1, Username: "owner", Role: "owner", AuthMethod: "api_key", Scopes: []string{auth.ScopeAdmin}}
	ownerSession := &auth.User{ID: 1, Username: "owner", Role: "owner", AuthMethod: "session", Scopes: []string{auth.ScopeAdmin}}
	localBypassOwner := &auth.User{ID: 1, Username: "owner", Role: "owner", AuthMethod: "local_bypass", Scopes: []string{auth.ScopeAdmin}}
	pinSessionOwner := &auth.User{ID: 1, Username: "owner", Role: "owner", AuthMethod: "pin_session", Scopes: []string{auth.ScopeAdmin}}

	// 1. Read-only and write-only owner API keys (and local_bypass / pin_session) must NOT see or invoke OwnerOnly tools.
	for label, u := range map[string]*auth.User{
		"read_key":     ownerROKey,
		"write_key":    ownerWriteKey,
		"local_bypass": localBypassOwner,
		"pin_session":  pinSessionOwner,
	} {
		listRes := callMCPAs(t, h, u, "tools/list", nil)
		tools := listRes["result"].(map[string]any)["tools"].([]any)
		for _, raw := range tools {
			tl := raw.(map[string]any)
			if tl["x-vibarr-owner-only"] == true {
				t.Fatalf("%s must not see owner-only tool %v", label, tl["name"])
			}
		}
		for _, restricted := range []string{"vibarr_network_ledger", "vibarr_list_indexers", "vibarr_list_jobs", "system_doctor", "backup_create"} {
			callRes := callMCPAs(t, h, u, "tools/call", map[string]any{"name": restricted, "arguments": map[string]any{}})
			if callRes["error"] == nil {
				t.Fatalf("%s must be denied calling %s, got %+v", label, restricted, callRes)
			}
		}
	}

	// 2. system_status must hide media_dir from read-only owner API key, but include it for admin key and session.
	roStatus := callMCPAs(t, h, ownerROKey, "tools/call", map[string]any{"name": "system_status", "arguments": map[string]any{}})
	roText := roStatus["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var roPayload map[string]any
	if err := json.Unmarshal([]byte(roText), &roPayload); err != nil {
		t.Fatal(err)
	}
	if _, leaked := roPayload["media_dir"]; leaked {
		t.Fatalf("read-only owner API key received owner-only media_dir: %+v", roPayload)
	}

	for label, u := range map[string]*auth.User{"admin_key": ownerAdminKey, "session": ownerSession} {
		stRes := callMCPAs(t, h, u, "tools/call", map[string]any{"name": "system_status", "arguments": map[string]any{}})
		stText := stRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		var stPayload map[string]any
		if err := json.Unmarshal([]byte(stText), &stPayload); err != nil {
			t.Fatal(err)
		}
		if stPayload["media_dir"] != "/secret/media/root" {
			t.Fatalf("%s expected media_dir, got %+v", label, stPayload)
		}
	}

	// 3. A write-only (non-admin) owner API key calling requests_create must NOT auto-approve.
	reqRes := callMCPAs(t, h, ownerWriteKey, "tools/call", map[string]any{
		"name":      "requests_create",
		"arguments": map[string]any{"title": "Arrival", "media_type": "movie", "year": 2016},
	})
	reqText := reqRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var reqPayload map[string]any
	if err := json.Unmarshal([]byte(reqText), &reqPayload); err != nil {
		t.Fatal(err)
	}
	if reqPayload["auto_approved"] == true {
		t.Fatalf("write-only owner API key must not auto-approve requests: %+v", reqPayload)
	}

	// 4. A write-only (non-admin) owner API key calling library_add_movie must submit a request rather than mutating the library.
	addRes := callMCPAs(t, h, ownerWriteKey, "tools/call", map[string]any{
		"name":      "library_add_movie",
		"arguments": map[string]any{"title": "Moon", "year": 2009},
	})
	addText := addRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var addPayload map[string]any
	if err := json.Unmarshal([]byte(addText), &addPayload); err != nil {
		t.Fatal(err)
	}
	if addPayload["mode"] != "request" {
		t.Fatalf("write-only owner API key library_add_movie mode = %v, want request (%+v)", addPayload["mode"], addPayload)
	}
}
