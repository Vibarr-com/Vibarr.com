package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
)

func setupOwnerClient(t *testing.T, baseURL string) (*http.Client, []*http.Cookie) {
	t.Helper()
	cl := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := cl.Post(baseURL+"/api/v1/auth/setup", "application/json",
		strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"owner","password":"SuperStrongPassword1!"}`))
	if err != nil {
		t.Fatalf("setup owner: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("setup status=%d body=%s", resp.StatusCode, b)
	}
	return cl, resp.Cookies()
}

func doAuthedJSON(t *testing.T, cl *http.Client, cookies []*http.Cookie, method, url, body string) *http.Response {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestBaseURLSubpathReverseProxyEndToEnd(t *testing.T) {
	_, ts := newTestServer(t)
	cl, cookies := setupOwnerClient(t, ts.URL)

	// 1. Configure Base URL subpath = /vibarr
	resp := doAuthedJSON(t, cl, cookies, http.MethodPatch, ts.URL+"/api/v1/system/hosting", `{"base_url":"/vibarr"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("PATCH hosting failed: %d %s", resp.StatusCode, b)
	}

	// 2. Exact GET /vibarr (no trailing slash) redirects 308 -> /vibarr/
	rExact, err := cl.Get(ts.URL + "/vibarr?foo=bar")
	if err != nil {
		t.Fatal(err)
	}
	_ = rExact.Body.Close()
	if rExact.StatusCode != http.StatusPermanentRedirect {
		t.Fatalf("expected 308 for GET /vibarr, got %d", rExact.StatusCode)
	}
	if loc := rExact.Header.Get("Location"); loc != "/vibarr/?foo=bar" {
		t.Fatalf("expected redirect to /vibarr/?foo=bar, got %q", loc)
	}

	// 3. GET /vibarr/ returns index.html with injected window.__VIBARR_BASE__="/vibarr" and relative ./assets/
	rIndex, err := cl.Get(ts.URL + "/vibarr/")
	if err != nil {
		t.Fatal(err)
	}
	htmlBytes, _ := io.ReadAll(rIndex.Body)
	_ = rIndex.Body.Close()
	html := string(htmlBytes)
	if rIndex.StatusCode != http.StatusOK {
		t.Fatalf("GET /vibarr/ status=%d", rIndex.StatusCode)
	}
	if !strings.Contains(html, `window.__VIBARR_BASE__="/vibarr"`) {
		t.Fatalf("index.html missing injected __VIBARR_BASE__: %s", html)
	}
	if strings.Contains(html, `src="/assets/`) || strings.Contains(html, `href="/assets/`) {
		t.Fatalf("index.html must not contain root-anchored /assets/ links: %s", html)
	}
	reAsset := regexp.MustCompile(`src="\./(assets/[^"]+\.js)"`)
	// 4. Fetching the JS bundle under /vibarr/assets/... succeeds with 200 OK
	// (only when the web interface was built before the test run).
	if m := reAsset.FindStringSubmatch(html); len(m) < 2 {
		if strings.Contains(html, "assets/") {
			t.Fatalf("could not find relative ./assets/*.js in index.html: %s", html)
		}
	} else if webBundleBuilt(t, cl, ts.URL+"/"+m[1]) {
		rBundle, err := cl.Get(ts.URL + "/vibarr/" + m[1])
		if err != nil {
			t.Fatal(err)
		}
		_ = rBundle.Body.Close()
		if rBundle.StatusCode != http.StatusOK {
			t.Fatalf("GET /vibarr/%s status=%d", m[1], rBundle.StatusCode)
		}
	}

	// 5. Subpath API call /vibarr/api/v1/health AND direct LAN root /api/v1/health BOTH work
	for _, path := range []string{"/vibarr/api/v1/health", "/api/v1/health"} {
		rh, err := cl.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		var h map[string]any
		_ = json.NewDecoder(rh.Body).Decode(&h)
		_ = rh.Body.Close()
		if rh.StatusCode != http.StatusOK || h["status"] != "ok" {
			t.Fatalf("GET %s expected status ok, got %d %+v", path, rh.StatusCode, h)
		}
	}

	// 6. Prefix collision guard: /vibarr2/api/v1/health must NOT be stripped into /api/v1/health
	rCol, err := cl.Get(ts.URL + "/vibarr2/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	colBody, _ := io.ReadAll(rCol.Body)
	_ = rCol.Body.Close()
	if strings.Contains(string(colBody), `"status":"ok"`) {
		t.Fatalf("/vibarr2/api/v1/health was falsely stripped into /api/v1/health!")
	}

	// 7. Reverse proxy snippets for Nginx and Caddy include 308 redirect for exact /vibarr
	for _, kind := range []string{"nginx", "caddy"} {
		_, content := api.GenerateProxySnippet(kind, api.HostingConfig{BaseURL: "/vibarr"}, "media.example.com", 9705)
		if !strings.Contains(content, "308") || !strings.Contains(content, "/vibarr/") {
			t.Fatalf("%s snippet missing 308 /vibarr/ redirect:\n%s", kind, content)
		}
	}
}

func callMCP(t *testing.T, baseURL, apiKey string, cookies []*http.Cookie, method string, params any) (int, map[string]any) {
	t.Helper()
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
	}
	if params != nil {
		payload["params"] = params
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/mcp", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func extractMCPJSON(t *testing.T, rpcResp map[string]any) map[string]any {
	t.Helper()
	if rpcResp["error"] != nil {
		t.Fatalf("unexpected MCP JSON-RPC error: %+v", rpcResp["error"])
	}
	res := rpcResp["result"].(map[string]any)
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("MCP tool returned isError=true: %+v", res)
	}
	content := res["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("parse MCP tool text JSON (%s): %v", text, err)
	}
	return parsed
}

func TestMCPConversationalAISimulationEndToEnd(t *testing.T) {
	_, ts := newTestServer(t)
	cl, ownerCookies := setupOwnerClient(t, ts.URL)

	// Create owner read-only key and owner mcp:write key
	createKey := func(cookies []*http.Cookie, name, scope string) string {
		r := doAuthedJSON(t, cl, cookies, http.MethodPost, ts.URL+"/api/v1/auth/api-keys",
			`{"name":"`+name+`","scopes":["`+scope+`"]}`)
		defer r.Body.Close()
		var d map[string]any
		_ = json.NewDecoder(r.Body).Decode(&d)
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("create key %s failed: %d %+v", name, r.StatusCode, d)
		}
		return d["api_key"].(string)
	}
	ownerReadKey := createKey(ownerCookies, "AI Read", "read")
	ownerWriteKey := createKey(ownerCookies, "AI Owner", "admin")

	// Create a non-owner external member ("alex") and log in (session auth on /api/v1/mcp)
	rUsr := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/users",
		`{"username":"alex","password":"AlexPassword123!","role":"member","weekly_quota":3,"auto_approve":false}`)
	_ = rUsr.Body.Close()
	if rUsr.StatusCode != http.StatusCreated {
		t.Fatalf("create member failed: %d", rUsr.StatusCode)
	}
	rLogin, err := cl.Post(ts.URL+"/api/v1/auth/login", "application/json",
		strings.NewReader(`{"username":"alex","password":"AlexPassword123!"}`))
	if err != nil {
		t.Fatal(err)
	}
	alexCookies := rLogin.Cookies()
	_ = rLogin.Body.Close()

	// Turn 1: Handshake + tools/list
	code, initResp := callMCP(t, ts.URL, ownerWriteKey, nil, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if code != http.StatusOK || initResp["result"] == nil {
		t.Fatalf("MCP initialize failed: %d %+v", code, initResp)
	}
	_, ownerList := callMCP(t, ts.URL, ownerWriteKey, nil, "tools/list", nil)
	ownerTools := map[string]bool{}
	for _, raw := range ownerList["result"].(map[string]any)["tools"].([]any) {
		ownerTools[raw.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{"system_status", "discover_search", "calendar_upcoming", "requests_list", "requests_create", "requests_approve", "requests_deny", "library_add_series"} {
		if !ownerTools[want] {
			t.Fatalf("owner tools/list missing %q", want)
		}
	}

	// Member tools/list must NOT expose owner-only requests_approve / requests_deny
	_, alexList := callMCP(t, ts.URL, "", alexCookies, "tools/list", nil)
	for _, raw := range alexList["result"].(map[string]any)["tools"].([]any) {
		name := raw.(map[string]any)["name"].(string)
		if name == "requests_approve" || name == "requests_deny" {
			t.Fatalf("member tools/list leaked owner-only tool %q", name)
		}
	}

	// Turn 2: Read-only AI key can inspect system_status & calendar_upcoming, but cannot create requests
	_, statusResp := callMCP(t, ts.URL, ownerReadKey, nil, "tools/call", map[string]any{"name": "system_status", "arguments": map[string]any{}})
	statusData := extractMCPJSON(t, statusResp)
	if statusData["app"] != "Vibarr" {
		t.Fatalf("unexpected system_status: %+v", statusData)
	}
	_, calResp := callMCP(t, ts.URL, ownerReadKey, nil, "tools/call", map[string]any{"name": "calendar_upcoming", "arguments": map[string]any{"days": 7}})
	_ = extractMCPJSON(t, calResp)
	_, blockedWrite := callMCP(t, ts.URL, ownerReadKey, nil, "tools/call", map[string]any{
		"name":      "requests_create",
		"arguments": map[string]any{"title": "Nope", "media_type": "movie"},
	})
	if blockedWrite["error"] == nil {
		t.Fatalf("read-only key should be denied calling requests_create, got %+v", blockedWrite)
	}

	// Turn 3: External member AI submits a TV request for "Severance" -> pending (not auto-approved)
	_, alexReqResp := callMCP(t, ts.URL, "", alexCookies, "tools/call", map[string]any{
		"name":      "requests_create",
		"arguments": map[string]any{"title": "Severance", "media_type": "tv", "tmdb_id": 95396, "year": 2022},
	})
	alexReqData := extractMCPJSON(t, alexReqResp)
	reqObj := alexReqData["request"].(map[string]any)
	reqID := int64(reqObj["id"].(float64))
	if reqObj["status"] != "pending" || alexReqData["auto_approved"] != false {
		t.Fatalf("expected member request pending, got %+v", alexReqData)
	}

	// Member AI cannot approve their own request
	_, alexApprove := callMCP(t, ts.URL, "", alexCookies, "tools/call", map[string]any{
		"name":      "requests_approve",
		"arguments": map[string]any{"request_id": reqID},
	})
	if alexApprove["error"] == nil {
		t.Fatalf("member must not be able to call requests_approve: %+v", alexApprove)
	}

	// Turn 4: Owner AI checks pending requests, approves Severance, and confirms it was added to TV Hunt!
	_, pendResp := callMCP(t, ts.URL, ownerWriteKey, nil, "tools/call", map[string]any{
		"name":      "requests_list",
		"arguments": map[string]any{"status": "pending"},
	})
	pendData := extractMCPJSON(t, pendResp)
	if int(pendData["count"].(float64)) != 1 {
		t.Fatalf("expected 1 pending request, got %+v", pendData)
	}
	_, appResp := callMCP(t, ts.URL, ownerWriteKey, nil, "tools/call", map[string]any{
		"name":      "requests_approve",
		"arguments": map[string]any{"request_id": reqID},
	})
	appData := extractMCPJSON(t, appResp)
	if appData["approved"] != true {
		t.Fatalf("expected approved=true, got %+v", appData)
	}
	_, libResp := callMCP(t, ts.URL, ownerReadKey, nil, "tools/call", map[string]any{
		"name":      "library_list",
		"arguments": map[string]any{"kind": "tv"},
	})
	libData := extractMCPJSON(t, libResp)
	if !strings.Contains(toJSON(libData), "Severance") {
		t.Fatalf("expected Severance auto-added to TV library after MCP approve, got %+v", libData)
	}

	// Turn 5: Owner AI creates a movie request -> auto-approves immediately (owner rule!)
	_, ownerReqResp := callMCP(t, ts.URL, ownerWriteKey, nil, "tools/call", map[string]any{
		"name":      "requests_create",
		"arguments": map[string]any{"title": "Dune: Part Three", "media_type": "movie", "tmdb_id": 693135, "year": 2026},
	})
	ownerReqData := extractMCPJSON(t, ownerReqResp)
	if ownerReqData["auto_approved"] != true {
		t.Fatalf("owner MCP request must auto-approve immediately, got %+v", ownerReqData)
	}

	// Turn 6: Member AI submits a second request -> Owner AI denies it cleanly; Member sees ONLY their own requests
	_, alexReq2 := callMCP(t, ts.URL, "", alexCookies, "tools/call", map[string]any{
		"name":      "requests_create",
		"arguments": map[string]any{"title": "Bad Sequel", "media_type": "movie", "tmdb_id": 888001, "year": 2026},
	})
	req2ID := int64(extractMCPJSON(t, alexReq2)["request"].(map[string]any)["id"].(float64))
	_, denyResp := callMCP(t, ts.URL, ownerWriteKey, nil, "tools/call", map[string]any{
		"name":      "requests_deny",
		"arguments": map[string]any{"request_id": req2ID},
	})
	if extractMCPJSON(t, denyResp)["denied"] != true {
		t.Fatalf("expected denied=true, got %+v", denyResp)
	}
	_, alexMyReqs := callMCP(t, ts.URL, "", alexCookies, "tools/call", map[string]any{
		"name":      "requests_list",
		"arguments": map[string]any{},
	})
	alexMyJSON := toJSON(extractMCPJSON(t, alexMyReqs))
	if strings.Contains(alexMyJSON, "Dune: Part Three") {
		t.Fatalf("member requests_list leaked owner's request! %s", alexMyJSON)
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestWorkspaceProfileDefaultOffTorrentsAndInference(t *testing.T) {
	_, ts := newTestServer(t)
	cl, cookies := setupOwnerClient(t, ts.URL)

	// 1. Fresh install defaults to Usenet Only (Torrents OFF by default)
	rGet := doAuthedJSON(t, cl, cookies, http.MethodGet, ts.URL+"/api/v1/settings", "")
	var cfg map[string]any
	_ = json.NewDecoder(rGet.Body).Decode(&cfg)
	_ = rGet.Body.Close()
	if cfg["download_mode"] != "usenet" || cfg["download_mode_source"] != "default" || cfg["torrents_enabled"] != false {
		t.Fatalf("expected fresh install default usenet/torrents off, got %+v", cfg)
	}

	// 2. Torrent grab on fresh install is rejected server-side with 409 protocol_disabled
	rTor := doAuthedJSON(t, cl, cookies, http.MethodPost, ts.URL+"/api/v1/downloads",
		`{"release_title":"Dune.2021.1080p.WEB-DL-GRP","protocol":"torrent"}`)
	var torBody map[string]any
	_ = json.NewDecoder(rTor.Body).Decode(&torBody)
	_ = rTor.Body.Close()
	if rTor.StatusCode != http.StatusConflict || torBody["code"] != "protocol_disabled" {
		t.Fatalf("expected 409 protocol_disabled for torrent grab in usenet mode, got %d %+v", rTor.StatusCode, torBody)
	}

	// 3. Invalid enum values are rejected with 400
	rBad := doAuthedJSON(t, cl, cookies, http.MethodPatch, ts.URL+"/api/v1/settings", `{"download_mode":"ftp"}`)
	_ = rBad.Body.Close()
	if rBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid download_mode, got %d", rBad.StatusCode)
	}
	rBadStack := doAuthedJSON(t, cl, cookies, http.MethodPatch, ts.URL+"/api/v1/settings", `{"stack_mode":"unknown"}`)
	_ = rBadStack.Body.Close()
	if rBadStack.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid stack_mode, got %d", rBadStack.StatusCode)
	}

	// 4. Adding an enabled torrent indexer on an unsaved DB auto-infers "both" (upgrade safety)
	rIdx := doAuthedJSON(t, cl, cookies, http.MethodPost, ts.URL+"/api/v1/indexers",
		`{"name":"TorIdx","protocol":"torznab","base_url":"http://idx.example.invalid","api_key":"k","enabled":true}`)
	_ = rIdx.Body.Close()
	if rIdx.StatusCode != http.StatusCreated {
		t.Fatalf("add torznab indexer failed: %d", rIdx.StatusCode)
	}
	rInf := doAuthedJSON(t, cl, cookies, http.MethodGet, ts.URL+"/api/v1/settings", "")
	var infCfg map[string]any
	_ = json.NewDecoder(rInf.Body).Decode(&infCfg)
	_ = rInf.Body.Close()
	if infCfg["download_mode"] != "both" || infCfg["download_mode_source"] != "inferred" || infCfg["torrents_enabled"] != true {
		t.Fatalf("expected inferred both mode after adding a torznab indexer, got %+v", infCfg)
	}

	// 5. Explicit PATCH download_mode="torrent" blocks Usenet grabs (409) and locks source="saved"
	rPatch := doAuthedJSON(t, cl, cookies, http.MethodPatch, ts.URL+"/api/v1/settings",
		`{"download_mode":"torrent","stack_mode":"companion","module_requests":false}`)
	var pCfg map[string]any
	_ = json.NewDecoder(rPatch.Body).Decode(&pCfg)
	_ = rPatch.Body.Close()
	if rPatch.StatusCode != http.StatusOK || pCfg["download_mode"] != "torrent" || pCfg["download_mode_source"] != "saved" || pCfg["module_requests"] != false {
		t.Fatalf("PATCH workspace profile failed: %d %+v", rPatch.StatusCode, pCfg)
	}
	rNzb := doAuthedJSON(t, cl, cookies, http.MethodPost, ts.URL+"/api/v1/downloads",
		`{"release_title":"Dune.2021.1080p.WEB-DL-NZB","protocol":"usenet"}`)
	_ = rNzb.Body.Close()
	if rNzb.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 blocking usenet grab in torrent-only mode, got %d", rNzb.StatusCode)
	}
}

// webBundleBuilt reports whether the embedded web build holds the bundle index.html names; a
// checkout that only carries the placeholder index.html has no assets to serve.
func webBundleBuilt(t *testing.T, cl *http.Client, rootURL string) bool {
	t.Helper()
	res, err := cl.Get(rootURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		t.Logf("web interface not built in this checkout; skipping the bundle fetch")
		return false
	}
	return true
}
