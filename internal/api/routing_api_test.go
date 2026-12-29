package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestRoutingRoutesAreClosedToEveryoneButTheOwner(t *testing.T) {
	h := newIPTVHousehold(t)
	routes := []struct{ method, path, body string }{
		{"GET", "/api/v1/download-clients/routing", ""},
		{"PUT", "/api/v1/download-clients/order", `{"protocol":"usenet","levels":[[1]]}`},
	}
	for _, rt := range routes {
		for who, cookie := range map[string]*http.Cookie{"member": h.member, "kid": h.kid, "anonymous": nil} {
			st, body := h.do(cookie, rt.method, rt.path, rt.body)
			want := http.StatusForbidden
			if cookie == nil {
				want = http.StatusUnauthorized
			}
			if st != want {
				t.Errorf("%s %s as %s = %d, want %d (%s)", rt.method, rt.path, who, st, want, body)
			}
			if strings.Contains(string(body), "next_name") || strings.Contains(string(body), "priority") {
				t.Errorf("%s %s as %s leaked routing data: %s", rt.method, rt.path, who, body)
			}
		}
	}
	for who, cookie := range map[string]*http.Cookie{"member": h.member, "kid": h.kid} {
		st, body := h.do(cookie, "GET", "/api/v1/settings", "")
		if st != http.StatusOK || strings.Contains(string(body), "routing_mode") {
			t.Errorf("settings as %s = %d and must not carry routing modes: %s", who, st, body)
		}
	}
}

func TestOwnerSetsRoutingModeOrderAndWeightsAndSeesTheNextClient(t *testing.T) {
	h := newIPTVHousehold(t)
	add := func(name, kind, baseURL string) int64 {
		t.Helper()
		st, body := h.do(h.owner, "POST", "/api/v1/download-clients",
			fmt.Sprintf(`{"name":%q,"kind":%q,"base_url":%q,"username":"user","secret":"test-key"}`, name, kind, baseURL))
		if st != http.StatusCreated {
			t.Fatalf("add %s: %d %s", name, st, body)
		}
		var c struct {
			ID       int64  `json:"id"`
			Priority int    `json:"priority"`
			Weight   int    `json:"weight"`
			Protocol string `json:"protocol"`
		}
		if err := json.Unmarshal(body, &c); err != nil || c.Priority < 1 || c.Weight != 1 || c.Protocol == "" {
			t.Fatalf("new client lacks routing defaults: %s", body)
		}
		return c.ID
	}
	alpha := add("Alpha", "vibarr_usenet", "nntps://alpha.example.invalid:563")
	beta := add("Beta", "vibarr_usenet", "nntps://beta.example.invalid:563")
	torrent := add("Torrent", "vibarr_torrent", "vibarr://torrent")

	st, body := h.do(h.owner, "GET", "/api/v1/settings", "")
	if st != http.StatusOK || !strings.Contains(string(body), `"usenet_routing_mode":"priority"`) || !strings.Contains(string(body), `"torrent_routing_mode":"priority"`) {
		t.Fatalf("routing modes must default to priority: %d %s", st, body)
	}
	if st, body := h.do(h.owner, "PATCH", "/api/v1/settings", `{"usenet_routing_mode":"fastest"}`); st != http.StatusBadRequest || !strings.Contains(string(body), "usenet_routing_mode must be priority or ratio") {
		t.Fatalf("invalid routing mode: %d %s", st, body)
	}
	h.setting(`{"usenet_routing_mode":"ratio"}`)

	for _, bad := range []struct{ body, want string }{
		{fmt.Sprintf(`{"protocol":"usenet","levels":[[%d]]}`, torrent), "is not a usenet client"},
		{fmt.Sprintf(`{"protocol":"usenet","levels":[[%d],[%d]]}`, alpha, alpha), "is listed twice"},
		{`{"protocol":"smoke","levels":[[1]]}`, "protocol must be usenet or torrent"},
		{`{"protocol":"usenet","levels":[]}`, "list at least one download client"},
		{`{"protocol":"usenet","order":[1]}`, "send the protocol and the list of levels"},
	} {
		if st, body := h.do(h.owner, "PUT", "/api/v1/download-clients/order", bad.body); st != http.StatusBadRequest || !strings.Contains(string(body), bad.want) {
			t.Errorf("order %s = %d %s, want 400 with %q", bad.body, st, body, bad.want)
		}
	}
	if st, body := h.do(h.owner, "PUT", "/api/v1/download-clients/order", fmt.Sprintf(`{"protocol":"usenet","levels":[[%d,%d]]}`, beta, alpha)); st != http.StatusOK {
		t.Fatalf("set order: %d %s", st, body)
	}
	if st, body := h.do(h.owner, "PATCH", fmt.Sprintf("/api/v1/download-clients/%d", alpha), `{"weight":0}`); st != http.StatusBadRequest || !strings.Contains(string(body), "weight must be a whole number from 1 to 100") {
		t.Fatalf("invalid weight: %d %s", st, body)
	}
	if st, body := h.do(h.owner, "PATCH", fmt.Sprintf("/api/v1/download-clients/%d", alpha), `{"weight":3}`); st != http.StatusOK || !strings.Contains(string(body), `"weight":3`) {
		t.Fatalf("set weight: %d %s", st, body)
	}

	st, body = h.do(h.owner, "GET", "/api/v1/download-clients/routing", "")
	if st != http.StatusOK {
		t.Fatalf("routing preview: %d %s", st, body)
	}
	var preview map[string]struct {
		Mode       string `json:"mode"`
		NextName   string `json:"next_name"`
		ReasonCode string `json:"reason_code"`
		Reason     string `json:"reason"`
		Clients    []struct {
			Name     string `json:"name"`
			Priority int    `json:"priority"`
			SharePct int    `json:"share_pct"`
		} `json:"clients"`
	}
	if err := json.Unmarshal(body, &preview); err != nil {
		t.Fatalf("preview JSON: %v in %s", err, body)
	}
	usenet := preview["usenet"]
	if usenet.Mode != "ratio" || usenet.NextName == "" || usenet.Reason == "" || len(usenet.Clients) != 2 {
		t.Fatalf("usenet preview: %+v", usenet)
	}
	for _, c := range usenet.Clients {
		if c.Priority != 1 {
			t.Fatalf("clients listed together must share level 1: %+v", usenet.Clients)
		}
	}
	if preview["torrent"].Mode != "priority" || preview["torrent"].NextName != "Torrent" || preview["torrent"].ReasonCode != "only_client" {
		t.Fatalf("torrent preview: %+v", preview["torrent"])
	}
	if strings.Contains(string(body), "test-key") || strings.Contains(string(body), "example.invalid") {
		t.Fatalf("routing preview carries a client address or key: %s", body)
	}
	if st, body := h.do(h.owner, "GET", "/api/v1/download-clients/routing?protocol=ftp", ""); st != http.StatusBadRequest {
		t.Fatalf("unknown protocol: %d %s", st, body)
	}
	if st, body := h.do(h.owner, "GET", "/api/v1/download-clients/routing?size_gb=abc", ""); st != http.StatusBadRequest {
		t.Fatalf("invalid size: %d %s", st, body)
	}
	for _, bad := range []string{"NaN", "Inf", "+Inf", "-Inf"} {
		if st, body := h.do(h.owner, "GET", "/api/v1/download-clients/routing?size_gb="+bad, ""); st != http.StatusBadRequest {
			t.Fatalf("non-finite size_gb=%s: expected 400, got %d %s", bad, st, body)
		}
	}
}
