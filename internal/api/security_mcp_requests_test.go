package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// doAs sends one request straight into the server handler from the given peer address.
func doAs(h http.Handler, method, path, body, remoteAddr string, cookie *http.Cookie, hdr map[string]string) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range hdr {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// With "requests for members" switched off, the REST endpoint refuses non-owner requests. The MCP
// tools that create a request on a member's behalf must refuse too.
func TestMCPMemberRequestToolsHonourMemberRequestsToggle(t *testing.T) {
	srv, _, dbm, ownerC, memberC, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	if rec := doAs(h, http.MethodPatch, "/api/v1/settings", `{"requests_for_members":false}`, "", ownerC, nil); rec.Code != http.StatusOK {
		t.Fatalf("disable member requests: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAs(h, http.MethodPost, "/api/v1/requests", `{"media_type":"movie","tmdb_id":603,"title":"REST"}`, "", memberC, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("REST member request with toggle off = %d, want 403", rec.Code)
	}

	calls := map[string]string{
		"requests_create":    `{"media_type":"movie","tmdb_id":604,"title":"Via MCP request"}`,
		"library_add_movie":  `{"tmdb_id":605,"title":"Via MCP movie"}`,
		"library_add_series": `{"tmdb_id":606,"title":"Via MCP series"}`,
	}
	for tool, args := range calls {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
		rec := doMCP(h, body, memberC, "")
		var out struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.Error == nil && !out.Result.IsError {
			t.Errorf("%s: member created a request through MCP although member requests are disabled: %s", tool, rec.Body.String())
		}
	}
	var n int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM requests").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d request row(s) were created through MCP while member requests are disabled", n)
	}

	// The owner is never affected by the toggle.
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"requests_create","arguments":{"media_type":"movie","tmdb_id":607,"title":"Owner via MCP"}}}`
	if rec := doMCP(h, body, ownerC, ""); !strings.Contains(rec.Body.String(), `"isError":false`) {
		t.Fatalf("owner MCP request must still work: %s", rec.Body.String())
	}
}
