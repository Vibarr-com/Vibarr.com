package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func callTool(t *testing.T, h *Handler, u *auth.User, name, args string) map[string]any {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithUser(req.Context(), u))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: HTTP %d", name, rec.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: bad JSON %s", name, rec.Body.String())
	}
	return out
}

// Every tool must degrade gracefully (empty result or validation error) when optional services are
// not wired, instead of dereferencing a nil service and panicking the request goroutine.
func TestCycle59EveryToolSurvivesNilDeps(t *testing.T) {
	h := NewHandler(Deps{})
	owner := &auth.User{ID: 1, Username: "owner", Role: "owner", Scopes: []string{auth.ScopeAdmin}}
	args := map[string]string{
		"library_search":          `{"query":"x"}`,
		"vibarr_explain_releases": `{"candidates":["A.2024.1080p.WEB-DL"]}`,
		"cleanup_preview":         `{"rule_id":1}`,
		"vibarr_search_indexers":  `{"query":"x"}`,
		"library_add_movie":       `{"title":"1917","year":2019}`,
		"library_add_series":      `{"title":"Severance"}`,
		"sports_event_create":     `{"title":"Final","league":"X","event_date":"2026-12-31"}`,
		"scanner_scan":            `{"sub_path":"does-not-exist"}`,
		"schedule_run_now":        `{"task":"disk_sweep"}`,
		"discover_search":         `{"query":"x"}`,
		"requests_create":         `{"title":"x"}`,
		"requests_approve":        `{"request_id":1}`,
		"requests_deny":           `{"request_id":1}`,
	}
	for _, tl := range h.tools {
		a := args[tl.Name]
		if a == "" {
			a = "{}"
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("tool %s panicked with nil deps: %v", tl.Name, r)
				}
			}()
			out := callTool(t, h, owner, tl.Name, a)
			if out["error"] != nil {
				t.Fatalf("tool %s: unexpected rpc error %+v", tl.Name, out["error"])
			}
		}()
	}
}

// Aliases and primary names must resolve to the same tool definition, including after the tool
// slice has grown (lookup is index-based, never a stale pointer).
func TestCycle59AliasesResolveToSameTool(t *testing.T) {
	h := NewHandler(Deps{})
	for name, idx := range h.byID {
		if idx < 0 || idx >= len(h.tools) {
			t.Fatalf("%s maps to out-of-range index %d", name, idx)
		}
		tl := h.tools[idx]
		if tl.Name != name {
			found := false
			for _, a := range tl.Aliases {
				found = found || a == name
			}
			if !found {
				t.Fatalf("%s resolves to unrelated tool %s", name, tl.Name)
			}
		}
	}
	if h.byID["vibarr_status"] != h.byID["system_status"] || h.byID["vibarr_add_movie"] != h.byID["library_add_movie"] {
		t.Fatal("aliases must share their primary tool's index")
	}
}

// Kids must fail closed on the calendar even when no VisibleTitleIDs hook is wired.
func TestCycle59KidVisibilityFailsClosedWithoutHook(t *testing.T) {
	h := NewHandler(Deps{})
	kid := &auth.User{ID: 3, Username: "kiddo", Role: "kid", Scopes: []string{auth.ScopeRead}}
	if ids := h.visibleIDs(t.Context(), kid); ids == nil || len(ids) != 0 {
		t.Fatalf("kid visibility must be an empty (fail-closed) map, got %v", ids)
	}
	member := &auth.User{ID: 2, Username: "alice", Role: "member", Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}
	if ids := h.visibleIDs(t.Context(), member); ids != nil {
		t.Fatalf("member should see all titles (nil filter), got %v", ids)
	}
	// Kid cannot see owner-only or DenyKid tools in tools/list.
	for i := range h.tools {
		tl := &h.tools[i]
		if h.canInvoke(kid, tl) && (tl.OwnerOnly || tl.DenyKid || tl.Scope != auth.ScopeRead) {
			t.Fatalf("kid can invoke restricted tool %s", tl.Name)
		}
	}
}
