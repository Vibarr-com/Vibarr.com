package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

// mcpSim drives /api/v1/mcp over a real HTTP listener the way an AI assistant does: one JSON-RPC
// call per turn, authenticated by either a session cookie or a Bearer API key.
type mcpSim struct {
	t      *testing.T
	url    string
	cookie *http.Cookie
	bearer string
	nextID int
}

func (m *mcpSim) rpc(method string, params any) map[string]any {
	m.t.Helper()
	m.nextID++
	payload := map[string]any{"jsonrpc": "2.0", "id": m.nextID, "method": method}
	if params != nil {
		payload["params"] = params
	}
	b, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, m.url+"/api/v1/mcp", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if m.cookie != nil {
		req.AddCookie(m.cookie)
	}
	if m.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+m.bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		m.t.Fatalf("%s: %v", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		m.t.Fatalf("%s: HTTP %d", method, resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		m.t.Fatalf("%s: decode: %v", method, err)
	}
	if out["jsonrpc"] != "2.0" || out["id"] != float64(m.nextID) {
		m.t.Fatalf("%s: bad envelope %+v", method, out)
	}
	return out
}

func (m *mcpSim) toolNames() map[string]map[string]any {
	m.t.Helper()
	res := m.rpc("tools/list", nil)
	out := map[string]map[string]any{}
	for _, raw := range res["result"].(map[string]any)["tools"].([]any) {
		tl := raw.(map[string]any)
		out[tl["name"].(string)] = tl
	}
	return out
}

// call invokes a tool and returns (structured JSON, isError text, rpc error code).
func (m *mcpSim) call(name string, args map[string]any) (map[string]any, string, int) {
	m.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res := m.rpc("tools/call", map[string]any{"name": name, "arguments": args})
	if e, ok := res["error"].(map[string]any); ok {
		return nil, fmt.Sprint(e["message"]), int(e["code"].(float64))
	}
	r := res["result"].(map[string]any)
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	if isErr, _ := r["isError"].(bool); isErr {
		return nil, text, 0
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		m.t.Fatalf("%s: tool text is not JSON: %s", name, text)
	}
	return parsed, "", 0
}

func (m *mcpSim) mustCall(name string, args map[string]any) map[string]any {
	m.t.Helper()
	out, errText, code := m.call(name, args)
	if code != 0 || errText != "" {
		m.t.Fatalf("%s failed: code=%d err=%q", name, code, errText)
	}
	return out
}

func (m *mcpSim) mustDeny(name string, args map[string]any) {
	m.t.Helper()
	_, msg, code := m.call(name, args)
	if code != -32602 || msg != "tool not available for this key" {
		m.t.Fatalf("%s should be hidden/denied with -32602, got code=%d msg=%q", name, code, msg)
	}
}

// validateToolSchema checks that a tools/list entry is a well-formed MCP tool definition.
func validateToolSchema(t *testing.T, tl map[string]any) {
	t.Helper()
	name := tl["name"].(string)
	if desc, _ := tl["description"].(string); len(strings.TrimSpace(desc)) < 10 {
		t.Fatalf("tool %s: missing/short description", name)
	}
	schema, ok := tl["inputSchema"].(map[string]any)
	if !ok {
		t.Fatalf("tool %s: inputSchema missing", name)
	}
	if schema["type"] != "object" {
		t.Fatalf("tool %s: inputSchema.type must be object, got %v", name, schema["type"])
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("tool %s: inputSchema.properties must be an object", name)
	}
	validTypes := map[string]bool{"string": true, "integer": true, "number": true, "boolean": true, "array": true, "object": true}
	for pname, raw := range props {
		p, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("tool %s: property %s is not an object", name, pname)
		}
		pt, _ := p["type"].(string)
		if !validTypes[pt] {
			t.Fatalf("tool %s: property %s has invalid type %q", name, pname, pt)
		}
		if pt == "array" {
			if _, ok := p["items"].(map[string]any); !ok {
				t.Fatalf("tool %s: array property %s needs items", name, pname)
			}
		}
		if enum, ok := p["enum"]; ok {
			if arr, ok := enum.([]any); !ok || len(arr) == 0 {
				t.Fatalf("tool %s: property %s has an empty/invalid enum", name, pname)
			}
		}
	}
	if req, ok := schema["required"]; ok {
		arr, ok := req.([]any)
		if !ok {
			t.Fatalf("tool %s: required must be an array", name)
		}
		for _, r := range arr {
			if _, ok := props[r.(string)]; !ok {
				t.Fatalf("tool %s: required field %q not declared in properties", name, r)
			}
		}
	}
	ann, ok := tl["annotations"].(map[string]any)
	if !ok {
		t.Fatalf("tool %s: annotations missing", name)
	}
	for _, k := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
		if _, ok := ann[k].(bool); !ok {
			t.Fatalf("tool %s: annotation %s must be boolean", name, k)
		}
	}
	if ann["readOnlyHint"] == true && ann["destructiveHint"] == true {
		t.Fatalf("tool %s: a read-only tool cannot be destructive", name)
	}
}

func TestMCPCycle59ConversationalSimulation(t *testing.T) {
	srv, authSvc, dbm, ownerCookie, memberCookie, kidCookie, ownerID := setupMCPRBACServer(t)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	ctx := context.Background()

	_, ownerReadKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Cycle59 Read", []string{auth.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	_, ownerWriteKey, err := authSvc.CreateAPIKey(ctx, ownerID, "Cycle59 Admin", []string{auth.ScopeAdmin})
	if err != nil {
		t.Fatal(err)
	}
	var memberID, kidID int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM users WHERE username = 'alice'").Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT id FROM users WHERE username = 'kiddo'").Scan(&kidID); err != nil {
		t.Fatal(err)
	}
	_, memberReadKey, err := authSvc.CreateAPIKey(ctx, memberID, "Alice Read", []string{auth.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}

	owner := &mcpSim{t: t, url: ts.URL, bearer: ownerWriteKey}
	ownerRO := &mcpSim{t: t, url: ts.URL, bearer: ownerReadKey}
	member := &mcpSim{t: t, url: ts.URL, cookie: memberCookie}
	memberRO := &mcpSim{t: t, url: ts.URL, bearer: memberReadKey}
	kid := &mcpSim{t: t, url: ts.URL, cookie: kidCookie}
	ownerSession := &mcpSim{t: t, url: ts.URL, cookie: ownerCookie}

	// ── Turn 0: handshake for every persona ──────────────────────────────────────
	for _, p := range []*mcpSim{owner, ownerRO, member, memberRO, kid} {
		res := p.rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "clientInfo": map[string]any{"name": "sim", "version": "1"}})
		r := res["result"].(map[string]any)
		if r["protocolVersion"] != "2025-06-18" || r["capabilities"].(map[string]any)["tools"] == nil {
			t.Fatalf("initialize: %+v", r)
		}
		if r["serverInfo"].(map[string]any)["name"] != "vibarr" {
			t.Fatalf("serverInfo: %+v", r["serverInfo"])
		}
	}
	// Unknown protocol versions fall back to the server default rather than echoing garbage.
	if v := owner.rpc("initialize", map[string]any{"protocolVersion": "1999-01-01"})["result"].(map[string]any)["protocolVersion"]; v != "2025-06-18" {
		t.Fatalf("unknown protocol version should negotiate default, got %v", v)
	}
	if e := owner.rpc("resources/list", nil)["error"].(map[string]any); e["code"].(float64) != -32601 {
		t.Fatalf("unknown method should be -32601, got %+v", e)
	}

	// ── tools/list schema validation for every visible tool, every persona ──────
	ownerTools := owner.toolNames()
	for _, tl := range ownerTools {
		validateToolSchema(t, tl)
	}
	if got, want := len(ownerTools), len(srv.MCPHandler().RegisteredToolNames()); got == 0 || got > want {
		t.Fatalf("owner tools/list count %d out of range (registered incl. aliases %d)", got, want)
	}
	for _, want := range []string{"system_status", "system_doctor", "library_list", "library_search", "downloads_queue", "downloads_live_status", "calendar_upcoming", "requests_list", "requests_create", "requests_approve", "library_add_movie", "library_add_series"} {
		if ownerTools[want] == nil {
			t.Fatalf("owner tools/list missing %q", want)
		}
	}
	ownerROTools := ownerRO.toolNames()
	for name, tl := range ownerROTools {
		if tl["x-vibarr-scope"] != auth.ScopeRead {
			t.Fatalf("read-only key sees non-read tool %s", name)
		}
	}
	memberTools := member.toolNames()
	for name, tl := range memberTools {
		validateToolSchema(t, tl)
		if tl["x-vibarr-owner-only"] == true {
			t.Fatalf("member sees owner-only tool %s", name)
		}
	}
	kidTools := kid.toolNames()
	for name, tl := range kidTools {
		if tl["x-vibarr-scope"] != auth.ScopeRead || tl["x-vibarr-owner-only"] == true {
			t.Fatalf("kid sees restricted tool %s", name)
		}
		if name == "vibarr_explain_releases" {
			t.Fatalf("kid sees DenyKid tool %s", name)
		}
	}

	// ── Turn 1: "How is my server doing?" ──────────────────────────────────────
	roSt := ownerRO.mustCall("system_status", nil)
	if roSt["app"] != "Vibarr" || roSt["version"] == "" {
		t.Fatalf("read-only system_status: %+v", roSt)
	}
	if _, leak := roSt["media_dir"]; leak {
		t.Fatalf("read-only owner API key system_status leaked media_dir: %+v", roSt)
	}
	st := owner.mustCall("system_status", nil)
	if st["app"] != "Vibarr" || st["version"] == "" {
		t.Fatalf("system_status: %+v", st)
	}
	if _, ok := st["media_dir"]; !ok {
		t.Fatalf("owner admin system_status should include media_dir: %+v", st)
	}
	mst := member.mustCall("vibarr_status", nil) // alias
	if _, leak := mst["media_dir"]; leak {
		t.Fatalf("member system_status leaked media_dir: %+v", mst)
	}
	if _, leak := mst["vpn_control_url"]; leak {
		t.Fatalf("member system_status leaked vpn_control_url")
	}
	doc := owner.mustCall("system_doctor", nil)
	mem, ok := doc["memory"].(map[string]any)
	if !ok || mem["goroutines"].(float64) <= 0 || mem["sys_mb"].(float64) <= 0 {
		t.Fatalf("system_doctor memory stats missing: %+v", doc)
	}
	report, ok := doc["doctor"].(map[string]any)
	if !ok || report["checks"] == nil || report["os"] == "" {
		t.Fatalf("system_doctor report missing: %+v", doc)
	}
	ownerRO.mustDeny("system_doctor", nil)
	member.mustDeny("system_doctor", nil)
	kid.mustDeny("system_doctor", nil)

	// ── Turn 2: "Add these movies" (owner direct add, numeric titles) ──────────
	for _, mv := range []struct {
		title string
		year  int
	}{{"2001: A Space Odyssey", 1968}, {"Blade Runner 2049", 2017}, {"1917", 2019}, {"300", 2006}} {
		out := owner.mustCall("library_add_movie", map[string]any{"title": mv.title, "year": mv.year})
		if out["mode"] != "added" {
			t.Fatalf("owner add %s: %+v", mv.title, out)
		}
		m := out["movie"].(map[string]any)
		titleVal, _ := m["title"].(map[string]any)
		if titleVal["untrusted_text"] != mv.title || int(m["year"].(float64)) != mv.year {
			t.Fatalf("owner add %s: stored %v (%v)", mv.title, m["title"], m["year"])
		}
	}
	series := owner.mustCall("library_add_series", map[string]any{"title": "Severance", "year": 2022, "initial_seasons": 1, "eps_per_season": 3})
	if series["mode"] != "added" {
		t.Fatalf("owner add series: %+v", series)
	}
	seriesID := int64(series["series"].(map[string]any)["id"].(float64))

	// ── Turn 3: "Search / list my library" ─────────────────────────────────────
	hits := member.mustCall("library_search", map[string]any{"query": "2049"})
	if items := hits["items"].([]any); len(items) != 1 {
		t.Fatalf("library_search 2049: %+v", hits)
	} else if tMap, _ := items[0].(map[string]any)["title"].(map[string]any); tMap["untrusted_text"] != "Blade Runner 2049" {
		t.Fatalf("library_search 2049 untrusted title: %+v", hits)
	}
	if _, msg, _ := member.call("library_search", map[string]any{"query": "   "}); !strings.Contains(msg, "1..200") {
		t.Fatalf("empty query should be a validation error, got %q", msg)
	}
	lib := ownerRO.mustCall("library_list", map[string]any{"media_type": "movie", "limit": 2})
	if len(lib["movies"].([]any)) != 2 || lib["tv"] != nil {
		t.Fatalf("library_list movie limit=2: %+v", lib)
	}
	tvLib := ownerRO.mustCall("library_list", map[string]any{"media_type": "tv"})
	if !strings.Contains(toJSON(tvLib), "Severance") || tvLib["movies"] != nil {
		t.Fatalf("library_list tv: %+v", tvLib)
	}
	// Kid with an empty allowlist sees nothing; after allowlisting Severance, sees exactly it.
	kidLib := kid.mustCall("library_list", nil)
	if len(kidLib["movies"].([]any)) != 0 || len(kidLib["tv"].([]any)) != 0 {
		t.Fatalf("kid with empty allowlist saw titles: %+v", kidLib)
	}
	if hits := kid.mustCall("library_search", map[string]any{"query": "a"}); len(hits["items"].([]any)) != 0 {
		t.Fatalf("kid search leaked titles: %+v", hits)
	}
	alw := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/users/%d/title-allowlist", kidID), strings.NewReader(fmt.Sprintf(`{"title_id":%d}`, seriesID)))
	alw.Header.Set("Content-Type", "application/json")
	alw.AddCookie(ownerCookie)
	alwRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(alwRec, alw)
	if alwRec.Code/100 != 2 {
		t.Fatalf("allowlist kid title: %d %s", alwRec.Code, alwRec.Body.String())
	}
	kidLib = kid.mustCall("library_list", nil)
	if len(kidLib["movies"].([]any)) != 0 || len(kidLib["tv"].([]any)) != 1 {
		t.Fatalf("kid allowlist should expose only Severance: %+v", kidLib)
	}

	// ── Turn 4: requests (owner auto-approve, member pending, kid & read-only blocked) ─
	ownReq := owner.mustCall("requests_create", map[string]any{"title": "Dune: Part Three", "media_type": "movie", "tmdb_id": 693135, "year": 2026})
	if ownReq["auto_approved"] != true {
		t.Fatalf("owner request must auto-approve: %+v", ownReq)
	}
	memReq := member.mustCall("requests_create", map[string]any{"title": "Arrival", "media_type": "movie", "tmdb_id": 329865, "year": 2016})
	if memReq["auto_approved"] != false || memReq["request"].(map[string]any)["status"] != "pending" {
		t.Fatalf("member request must be pending: %+v", memReq)
	}
	memReqID := memReq["request"].(map[string]any)["id"].(float64)
	// member's library_add_movie becomes a request, never a direct add
	viaAdd := member.mustCall("library_add_movie", map[string]any{"title": "Heat", "year": 1995})
	if viaAdd["mode"] != "request" {
		t.Fatalf("member library_add_movie must create a request: %+v", viaAdd)
	}
	if _, msg, _ := member.call("requests_create", map[string]any{"title": "Arrival", "media_type": "movie", "tmdb_id": 329865, "year": 2016}); msg == "" {
		t.Fatalf("duplicate open request should be refused")
	}
	kid.mustDeny("requests_create", map[string]any{"title": "Bluey", "media_type": "tv"})
	kid.mustDeny("library_add_movie", map[string]any{"title": "Bluey"})
	memberRO.mustDeny("requests_create", map[string]any{"title": "Nope"})
	ownerRO.mustDeny("requests_create", map[string]any{"title": "Nope"})
	member.mustDeny("requests_approve", map[string]any{"request_id": memReqID})
	member.mustDeny("requests_deny", map[string]any{"request_id": memReqID})

	mine := member.mustCall("requests_list", nil)
	if strings.Contains(toJSON(mine), "Dune: Part Three") || int(mine["count"].(float64)) != 2 {
		t.Fatalf("member requests_list must show only own 2 requests: %+v", mine)
	}
	pend := owner.mustCall("requests_list", map[string]any{"status": "pending"})
	if int(pend["count"].(float64)) != 2 {
		t.Fatalf("owner should see 2 pending: %+v", pend)
	}
	if out := owner.mustCall("requests_deny", map[string]any{"request_id": memReqID}); out["denied"] != true {
		t.Fatalf("deny: %+v", out)
	}
	if _, msg, _ := owner.call("requests_approve", map[string]any{"request_id": memReqID}); msg == "" {
		t.Fatalf("approving an already-denied request must fail")
	}

	// Global blacklist by TMDB id must block a member even when the title is spelled differently.
	blk := httptest.NewRequest(http.MethodPost, "/api/v1/blacklist", strings.NewReader(`{"scope":"global","tmdb_id":550,"media_type":"movie","title":"Fight Club"}`))
	blk.Header.Set("Content-Type", "application/json")
	blk.AddCookie(ownerCookie)
	blkRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(blkRec, blk)
	if blkRec.Code/100 != 2 {
		t.Fatalf("seed blacklist: %d %s", blkRec.Code, blkRec.Body.String())
	}
	if _, msg, _ := member.call("requests_create", map[string]any{"title": "Fight Club (1999)", "media_type": "movie", "tmdb_id": 550}); !strings.Contains(msg, "blacklist") {
		t.Fatalf("TMDB-blacklisted title with alternate spelling must be refused, got %q", msg)
	}

	// ── Turn 5: downloads & live queue ─────────────────────────────────────────
	dq := member.mustCall("downloads_queue", nil)
	if _, leak := dq["swaparr_enabled"]; leak {
		t.Fatalf("member downloads_queue leaked owner fields: %+v", dq)
	}
	if kq := kid.mustCall("downloads_queue", nil); len(kq["downloads"].([]any)) != 0 {
		t.Fatalf("kid downloads_queue must be empty: %+v", kq)
	}
	if roq := ownerRO.mustCall("downloads_queue", nil); roq["swaparr_enabled"] != nil {
		t.Fatalf("read-only owner API key downloads_queue leaked queue guard fields: %+v", roq)
	}
	if oq := owner.mustCall("downloads_queue", nil); oq["swaparr_enabled"] == nil {
		t.Fatalf("owner admin downloads_queue missing queue guard fields: %+v", oq)
	}
	live := owner.mustCall("downloads_live_status", nil)
	if live["items"] == nil || live["errors"] == nil {
		t.Fatalf("downloads_live_status: %+v", live)
	}
	ownerRO.mustDeny("downloads_live_status", nil)
	member.mustDeny("downloads_live_status", nil)

	// ── Turn 6: calendar ───────────────────────────────────────────────────────
	cal := member.mustCall("calendar_upcoming", map[string]any{"days": 14, "kind": "episode"})
	if cal == nil {
		t.Fatalf("calendar_upcoming returned nothing")
	}
	_ = kid.mustCall("calendar_upcoming", nil)
	if _, msg, _ := member.call("calendar_upcoming", map[string]any{"days": "soon"}); msg == "" {
		t.Fatalf("calendar_upcoming with bad args should fail validation")
	}

	// ── Turn 7: owner-only / write tools refused for non-owners & read keys ─────
	for _, name := range []string{"backup_create", "schedule_run_now", "scanner_scan", "sports_event_create", "cleanup_preview", "vibarr_search_indexers", "vibarr_list_jobs", "vibarr_network_ledger", "schedules_list", "transcodes_list", "cleanup_rules_list", "vibarr_list_indexers"} {
		member.mustDeny(name, map[string]any{})
		memberRO.mustDeny(name, map[string]any{})
		kid.mustDeny(name, map[string]any{})
	}
	for _, name := range []string{"backup_create", "schedule_run_now", "scanner_scan", "sports_event_create", "library_add_movie", "library_add_series", "requests_approve", "requests_deny", "vibarr_list_jobs", "vibarr_network_ledger", "vibarr_list_indexers", "vibarr_search_indexers"} {
		ownerRO.mustDeny(name, map[string]any{})
	}
	// Owner read tools work end-to-end with an admin-scoped owner key.
	_ = owner.mustCall("vibarr_list_jobs", nil)
	_ = owner.mustCall("vibarr_network_ledger", nil)
	_ = owner.mustCall("vibarr_list_indexers", nil)
	if _, msg, _ := owner.call("vibarr_search_indexers", map[string]any{"query": ""}); !strings.Contains(msg, "1..200") {
		t.Fatalf("empty indexer query should be a validation error, got %q", msg)
	}

	// Bad arguments surface as isError text, never as a crash/HTTP 500.
	if _, msg, _ := owner.call("library_add_movie", map[string]any{"title": "X", "year": "nineteen"}); !strings.Contains(msg, "year") {
		t.Fatalf("bad year type: %q", msg)
	}
	if _, msg, _ := owner.call("library_add_movie", map[string]any{
		"title": "Oversized Slot Test", "year": 2025,
		"slots": []map[string]any{{"label": strings.Repeat("A", 120)}},
	}); !strings.Contains(msg, "80") {
		t.Fatalf("oversized slot label should be rejected, got %q", msg)
	}
	// Non-owners (member / read-only owner key) must never see non-empty server file_path or root_id in library_list.
	memLib := member.mustCall("library_list", map[string]any{"media_type": "movie", "limit": 5})
	for _, rawM := range memLib["movies"].([]any) {
		mv := rawM.(map[string]any)
		for _, rawSl := range mv["slots"].([]any) {
			sl := rawSl.(map[string]any)
			if fp, _ := sl["file_path"].(string); fp != "" {
				t.Fatalf("member library_list leaked file_path %q", fp)
			}
			if rid, _ := sl["root_id"].(string); rid != "" {
				t.Fatalf("member library_list leaked root_id %q", rid)
			}
		}
	}
	if _, msg, _ := owner.call("requests_approve", map[string]any{"request_id": -1}); !strings.Contains(msg, "positive") {
		t.Fatalf("negative id: %q", msg)
	}
	// Owner session cookie behaves like an owner key.
	if out := ownerSession.mustCall("system_status", nil); out["app"] != "Vibarr" {
		t.Fatalf("owner session system_status: %+v", out)
	}
}
