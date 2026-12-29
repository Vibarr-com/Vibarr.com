package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestIPTVGroupsSummaryRBACAndCounts(t *testing.T) {
	h := newIPTVHousehold(t)

	m3u := `#EXTM3U
#EXTINF:-1 tvg-id="c1" group-title="Kids",Cartoons
https://cdn.example.invalid/1.m3u8
#EXTINF:-1 tvg-id="c2" group-title="Sports",Arena HD
https://cdn.example.invalid/2.m3u8
#EXTINF:-1 tvg-id="c3" group-title="Sports",Arena 2
https://cdn.example.invalid/3.m3u8
#EXTINF:-1 tvg-id="c4" group-title="HiddenGrp",Hidden Chan
https://cdn.example.invalid/4.m3u8
`
	body, _ := json.Marshal(map[string]any{"name": "Test", "content": m3u})
	if st, b := h.do(h.owner, http.MethodPost, "/api/v1/iptv/playlists", string(body)); st != http.StatusCreated {
		t.Fatalf("create playlist: %d %s", st, b)
	}

	st, raw := h.do(h.owner, http.MethodGet, "/api/v1/player/iptv/channels?all=1", "")
	if st != http.StatusOK {
		t.Fatalf("list channels: %d %s", st, raw)
	}
	var chans []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &chans); err != nil || len(chans) != 4 {
		t.Fatalf("expected 4 channels, got %d err=%v", len(chans), err)
	}
	for _, c := range chans {
		switch c.Name {
		case "Cartoons":
			if st, b := h.do(h.owner, http.MethodPatch, fmt.Sprintf("/api/v1/iptv/channels/%d", c.ID), `{"kid_safe":true,"is_favorite":true}`); st != http.StatusOK {
				t.Fatalf("patch Cartoons: %d %s", st, b)
			}
		case "Arena HD":
			if st, b := h.do(h.owner, http.MethodPatch, fmt.Sprintf("/api/v1/iptv/channels/%d", c.ID), `{"is_favorite":true}`); st != http.StatusOK {
				t.Fatalf("patch Arena HD: %d %s", st, b)
			}
		case "Hidden Chan":
			if st, b := h.do(h.owner, http.MethodPatch, fmt.Sprintf("/api/v1/iptv/channels/%d", c.ID), `{"enabled":false}`); st != http.StatusOK {
				t.Fatalf("patch Hidden Chan: %d %s", st, b)
			}
		}
	}

	type groupCount struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	type summary struct {
		Total     int          `json:"total"`
		Favorites int          `json:"favorites"`
		Groups    []groupCount `json:"groups"`
	}

	// Anonymous -> 401
	if st, _ := h.do(nil, http.MethodGet, "/api/v1/player/iptv/groups", ""); st != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", st)
	}
	// Member while household Live TV is off -> 403
	if st, _ := h.do(h.member, http.MethodGet, "/api/v1/player/iptv/groups", ""); st != http.StatusForbidden {
		t.Fatalf("member (household off) status = %d, want 403", st)
	}
	// Kid while household Live TV is off -> 403
	if st, _ := h.do(h.kid, http.MethodGet, "/api/v1/player/iptv/groups", ""); st != http.StatusForbidden {
		t.Fatalf("kid (household off) status = %d, want 403", st)
	}

	// Owner default view -> 3 enabled channels, 2 favorites, 2 groups (Kids:1, Sports:2)
	st, raw = h.do(h.owner, http.MethodGet, "/api/v1/player/iptv/groups", "")
	if st != http.StatusOK {
		t.Fatalf("owner status = %d: %s", st, raw)
	}
	var sum summary
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Total != 3 || sum.Favorites != 2 || len(sum.Groups) != 2 {
		t.Fatalf("owner summary = %+v, want total=3 favorites=2 groups=2", sum)
	}

	// Owner with ?all=1 -> includes disabled HiddenGrp (4 total, 3 groups)
	st, raw = h.do(h.owner, http.MethodGet, "/api/v1/player/iptv/groups?all=1", "")
	if st != http.StatusOK {
		t.Fatalf("owner ?all=1 status = %d: %s", st, raw)
	}
	sum = summary{}
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Total != 4 || len(sum.Groups) != 3 {
		t.Fatalf("owner ?all=1 summary = %+v, want total=4 groups=3", sum)
	}

	// Enable household Live TV
	h.setting(`{"iptv_for_members":true}`)

	// Member (even with ?all=1) sees only enabled channels (3 total, 2 groups)
	st, raw = h.do(h.member, http.MethodGet, "/api/v1/player/iptv/groups?all=1", "")
	if st != http.StatusOK {
		t.Fatalf("member status = %d: %s", st, raw)
	}
	sum = summary{}
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Total != 3 || sum.Favorites != 2 || len(sum.Groups) != 2 {
		t.Fatalf("member summary = %+v, want total=3 favorites=2 groups=2", sum)
	}

	// Kid sees ONLY kid_safe channels (1 total, 1 favorite, 1 group: Kids)
	st, raw = h.do(h.kid, http.MethodGet, "/api/v1/player/iptv/groups?all=1", "")
	if st != http.StatusOK {
		t.Fatalf("kid status = %d: %s", st, raw)
	}
	sum = summary{}
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Total != 1 || sum.Favorites != 1 || len(sum.Groups) != 1 || sum.Groups[0].Name != "Kids" || sum.Groups[0].Count != 1 {
		t.Fatalf("kid summary = %+v, want total=1 favorites=1 groups=[{Kids 1}]", sum)
	}
}
