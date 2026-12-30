package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/connect"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

type exchangeHarness struct {
	srv         *api.Server
	ts          *httptest.Server
	dbm         *db.Manager
	mediaDir    string
	ownerCookie *http.Cookie
	memCookie   *http.Cookie
}

func newExchangeHarness(t *testing.T, ownerName, password string) *exchangeHarness {
	t.Helper()
	dir := t.TempDir()
	mediaDir := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load("127.0.0.1", 0, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	bus := events.NewBus(dbm)
	queue := jobs.NewQueue(dbm)
	authSvc := auth.NewService(dbm, 168)
	srv := api.NewServer(cfg, dbm, authSvc, bus, queue)
	srv.Exchange().SetAllowLoopbackForTests(true)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Setup owner
	setupReq := fmt.Sprintf(`{"setup_token":"api-tests-setup-token","username":%q,"password":%q}`, ownerName, password)
	resp, err := http.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(setupReq))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup owner %s failed: status=%d err=%v", ownerName, resp.StatusCode, err)
	}
	var ownerCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "vibarr_session" {
			ownerCookie = c
		}
	}
	resp.Body.Close()
	if ownerCookie == nil {
		t.Fatalf("missing owner session cookie for %s", ownerName)
	}

	// Create a non-owner member via HTTP to verify strict owner-only isolation.
	createMemReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/users", strings.NewReader(`{"username":"member1","password":"memberpass123","role":"member","weekly_quota":5,"auto_approve":false,"max_rating":"PG"}`))
	createMemReq.Header.Set("Content-Type", "application/json")
	createMemReq.AddCookie(ownerCookie)
	cmResp, err := http.DefaultClient.Do(createMemReq)
	if err != nil || cmResp.StatusCode != http.StatusCreated {
		t.Fatalf("create member failed: status=%d err=%v", cmResp.StatusCode, err)
	}
	cmResp.Body.Close()
	loginResp, err := http.Post(ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"member1","password":"memberpass123"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login member failed: %v", err)
	}
	var memCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "vibarr_session" {
			memCookie = c
		}
	}
	loginResp.Body.Close()

	// Configure media_dir for this server.
	patchBody, _ := json.Marshal(map[string]any{"media_dir": mediaDir})
	req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/settings", bytes.NewReader(patchBody))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerCookie)
	pr, err := http.DefaultClient.Do(req)
	if err != nil || pr.StatusCode != http.StatusOK {
		t.Fatalf("patch media_dir failed: status=%d err=%v", pr.StatusCode, err)
	}
	pr.Body.Close()

	return &exchangeHarness{
		srv:         srv,
		ts:          ts,
		dbm:         dbm,
		mediaDir:    mediaDir,
		ownerCookie: ownerCookie,
		memCookie:   memCookie,
	}
}

func (h *exchangeHarness) doJSON(t *testing.T, cookie *http.Cookie, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, h.ts.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func TestLibraryExchangeEndToEndTwoServers(t *testing.T) {
	alice := newExchangeHarness(t, "alice_owner", "AliceSecret123!")
	bob := newExchangeHarness(t, "bob_owner", "BobSecret123!")

	// Seed Alice's library with a movie + subtitle and a TV episode.
	aliceMovieDir := filepath.Join(alice.mediaDir, "Movies", "Arrival (2016)")
	aliceTVDir := filepath.Join(alice.mediaDir, "TV", "Chernobyl", "Season 01")
	_ = os.MkdirAll(aliceMovieDir, 0o755)
	_ = os.MkdirAll(aliceTVDir, 0o755)
	movieBytes := []byte("FAKE_MP4_HEADER_ALICE_ARRIVAL_0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	_ = os.WriteFile(filepath.Join(aliceMovieDir, "Arrival (2016).mp4"), movieBytes, 0o644)
	_ = os.WriteFile(filepath.Join(aliceMovieDir, "Arrival (2016).en.srt"), []byte("1\n00:00:01,000 --> 00:00:04,000\nHello from Alice\n"), 0o644)
	_ = os.WriteFile(filepath.Join(aliceTVDir, "Chernobyl - S01E01.mp4"), []byte("FAKE_TV_EPISODE_BYTES_ALICE"), 0o644)

	// Seed Bob's library with a movie for mutual sharing.
	bobMovieDir := filepath.Join(bob.mediaDir, "Movies", "Interstellar (2014)")
	_ = os.MkdirAll(bobMovieDir, 0o755)
	bobMovieBytes := []byte("FAKE_MP4_BOB_INTERSTELLAR_9876543210")
	_ = os.WriteFile(filepath.Join(bobMovieDir, "Interstellar (2014).mp4"), bobMovieBytes, 0o644)
	api.CatalogMediaForTest(t, alice.dbm.Main, alice.mediaDir)
	api.CatalogMediaForTest(t, bob.dbm.Main, bob.mediaDir)

	// 1. Non-owner member is strictly blocked from all exchange routes (403 Forbidden).
	for _, ep := range []struct{ m, p string }{
		{http.MethodGet, "/api/v1/exchange/status"},
		{http.MethodPost, "/api/v1/exchange/passes"},
		{http.MethodPost, "/api/v1/exchange/connect"},
		{http.MethodGet, "/api/v1/exchange/peers"},
		{http.MethodGet, "/api/v1/exchange/peers/1/catalog"},
	} {
		resp, _ := bob.doJSON(t, bob.memCookie, ep.m, ep.p, map[string]any{})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("member %s %s = %d, want 403", ep.m, ep.p, resp.StatusCode)
		}
	}

	// 2. Alice creates a single-use Exchange Pass.
	resp, raw := alice.doJSON(t, alice.ownerCookie, http.MethodPost, "/api/v1/exchange/passes", map[string]any{
		"label":        "Bob's Server",
		"server_name":  "Alice's Cinema",
		"server_url":   alice.ts.URL,
		"share_movies": true,
		"share_tv":     true,
		"max_streams":  2,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("alice create pass = %d: %s", resp.StatusCode, string(raw))
	}
	var created struct {
		PassCode string `json:"pass_code"`
	}
	_ = json.Unmarshal(raw, &created)
	if !strings.HasPrefix(created.PassCode, "vbrx1.") {
		t.Fatalf("unexpected pass_code: %q", created.PassCode)
	}

	// 3. Bob connects to Alice using the pass and offers mutual exchange back.
	resp, raw = bob.doJSON(t, bob.ownerCookie, http.MethodPost, "/api/v1/exchange/connect", map[string]any{
		"pass_code":         created.PassCode,
		"allow_private_net": true,
		"offer_mutual":      true,
		"my_server_name":    "Bob's Vault",
		"my_server_url":     bob.ts.URL,
		"share_movies":      true,
		"share_tv":          true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("bob connect = %d: %s", resp.StatusCode, string(raw))
	}
	var bobPeer struct {
		ID             int64  `json:"id"`
		Name           string `json:"name"`
		CanWatchRemote bool   `json:"can_watch_remote"`
	}
	_ = json.Unmarshal(raw, &bobPeer)
	if bobPeer.ID <= 0 || bobPeer.Name != "Alice's Cinema" || !bobPeer.CanWatchRemote {
		t.Fatalf("unexpected bob peer: %+v", bobPeer)
	}

	// 4. Bob fetches Alice's catalog (verifies movies + TV + opaque item IDs with zero path leaks).
	resp, raw = bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog", bobPeer.ID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bob fetch catalog = %d: %s", resp.StatusCode, string(raw))
	}
	if strings.Contains(string(raw), alice.mediaDir) {
		t.Fatalf("host media_dir leaked into peer catalog!")
	}
	var bobCat struct {
		Files []struct {
			ItemID     string  `json:"item_id"`
			MediaType  string  `json:"media_type"`
			Name       string  `json:"name"`
			ProgressID string  `json:"rel_path"`
			PositionS  float64 `json:"position_s"`
			Subtitles  []struct {
				Index int `json:"index"`
			} `json:"subtitles"`
		} `json:"files"`
	}
	_ = json.Unmarshal(raw, &bobCat)
	var movieItemID, tvItemID, movieProgKey string
	for _, f := range bobCat.Files {
		if strings.Contains(f.Name, "Arrival") {
			movieItemID = f.ItemID
			movieProgKey = f.ProgressID
		}
		if strings.Contains(f.Name, "Chernobyl") {
			tvItemID = f.ItemID
		}
	}
	if movieItemID == "" || tvItemID == "" {
		t.Fatalf("expected Arrival and Chernobyl in Alice's catalog, got: %s", string(raw))
	}

	// 5. Bob streams Alice's movie with HTTP Range: bytes=0-15 -> 206 Partial Content!
	streamReq, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/exchange/peers/%d/stream?item=%s", bob.ts.URL, bobPeer.ID, movieItemID), nil)
	streamReq.AddCookie(bob.ownerCookie)
	streamReq.Header.Set("Range", "bytes=0-15")
	sResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatal(err)
	}
	chunk, _ := io.ReadAll(sResp.Body)
	sResp.Body.Close()
	if sResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("stream range status = %d, want 206", sResp.StatusCode)
	}
	if string(chunk) != string(movieBytes[:16]) {
		t.Fatalf("stream chunk = %q, want %q", string(chunk), string(movieBytes[:16]))
	}

	// 6. Bob fetches Alice's subtitle track as WebVTT.
	resp, subRaw := bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/subtitle?item=%s&sub=0", bobPeer.ID, movieItemID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(subRaw), "WEBVTT") || !strings.Contains(string(subRaw), "Hello from Alice") {
		t.Fatalf("subtitle proxy unexpected: status=%d body=%q", resp.StatusCode, string(subRaw))
	}

	// 7. Bob saves local watch progress on Alice's movie; member cannot write peer progress.
	resp, _ = bob.doJSON(t, bob.memCookie, http.MethodPut, "/api/v1/player/progress", map[string]any{
		"path": movieProgKey, "position_s": 120, "duration_s": 3600,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member peer progress PUT = %d, want 403", resp.StatusCode)
	}
	resp, _ = bob.doJSON(t, bob.ownerCookie, http.MethodPut, "/api/v1/player/progress", map[string]any{
		"path": movieProgKey, "position_s": 420, "duration_s": 3600,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner peer progress PUT = %d, want 200", resp.StatusCode)
	}
	resp, raw = bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog", bobPeer.ID), nil)
	_ = json.Unmarshal(raw, &bobCat)
	foundProg := false
	for _, f := range bobCat.Files {
		if f.ItemID == movieItemID && f.PositionS == 420 {
			foundProg = true
		}
	}
	if !foundProg {
		t.Fatalf("expected saved remote watch progress 420s in catalog enrichment")
	}

	// 8. Alice sees Bob's mutual offer, clicks Approve Mutual, and can now stream Bob's movie too!
	resp, raw = alice.doJSON(t, alice.ownerCookie, http.MethodGet, "/api/v1/exchange/peers", nil)
	var alicePeers struct {
		Peers []struct {
			ID           int64  `json:"id"`
			Name         string `json:"name"`
			MutualStatus string `json:"mutual_status"`
		} `json:"peers"`
	}
	_ = json.Unmarshal(raw, &alicePeers)
	if len(alicePeers.Peers) != 1 || alicePeers.Peers[0].MutualStatus != "offered" {
		t.Fatalf("expected 1 offered mutual peer on Alice, got: %s", string(raw))
	}
	alicePeerID := alicePeers.Peers[0].ID

	resp, raw = alice.doJSON(t, alice.ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/exchange/peers/%d/approve-mutual", alicePeerID), map[string]any{
		"allow_private_net": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice approve mutual = %d: %s", resp.StatusCode, string(raw))
	}

	resp, raw = alice.doJSON(t, alice.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog", alicePeerID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Interstellar") {
		t.Fatalf("alice fetch Bob's catalog = %d: %s", resp.StatusCode, string(raw))
	}

	// 9. Scope enforcement: Alice disables Movies for Bob -> streaming Alice's movie fails immediately (404), TV still works!
	resp, _ = alice.doJSON(t, alice.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/exchange/peers/%d", alicePeerID), map[string]any{
		"share_movies": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice patch share_movies=false: %d", resp.StatusCode)
	}
	resp, _ = bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/stream?item=%s", bobPeer.ID, movieItemID), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bob stream movie after share_movies=false = %d, want 404", resp.StatusCode)
	}
	resp, _ = bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/stream?item=%s", bobPeer.ID, tvItemID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bob stream tv after share_movies=false = %d, want 200", resp.StatusCode)
	}

	// 10. Live Pause kill-switch -> Bob gets 403 Forbidden immediately.
	resp, _ = alice.doJSON(t, alice.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/exchange/peers/%d", alicePeerID), map[string]any{
		"share_paused": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice pause peer: %d", resp.StatusCode)
	}
	resp, _ = bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog?refresh=1", bobPeer.ID), nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bob catalog while paused = %d, want 403", resp.StatusCode)
	}

	// 11. Instant Revoke -> Bob gets 401 Unauthorized immediately.
	resp, _ = alice.doJSON(t, alice.ownerCookie, http.MethodDelete, fmt.Sprintf("/api/v1/exchange/peers/%d", alicePeerID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice delete peer: %d", resp.StatusCode)
	}
	resp, _ = bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog?refresh=1", bobPeer.ID), nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bob catalog after revoke = %d, want 401", resp.StatusCode)
	}

	// 12. Peer token can NEVER access non-exchange admin endpoints (401 Unauthorized).
	admReq, _ := http.NewRequest(http.MethodGet, alice.ts.URL+"/api/v1/settings", nil)
	admReq.Header.Set("Authorization", "Bearer vbrx_any_peer_token_attempt")
	admResp, err := http.DefaultClient.Do(admReq)
	if err != nil {
		t.Fatal(err)
	}
	admResp.Body.Close()
	if admResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("peer token on /api/v1/settings = %d, want 401", admResp.StatusCode)
	}
}

func TestMultiPeerCursorPaginationBoundedAndResilient(t *testing.T) {
	ctx := context.Background()
	viewer := newExchangeHarness(t, "view_owner", "ViewSecret123!")
	peerA := newExchangeHarness(t, "peera_owner", "PeerASecret123!")
	peerB := newExchangeHarness(t, "peerb_owner", "PeerBSecret123!")

	seedMovies := func(mediaDir string, names []string) {
		for _, n := range names {
			full := filepath.Join(mediaDir, "Movies", n, n+".mp4")
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte("VIDEO-"+n), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	seedMovies(viewer.mediaDir, []string{"Local_01", "Local_02"})
	seedMovies(peerA.mediaDir, []string{"PeerA_01", "PeerA_02", "PeerA_03"})
	api.CatalogMediaForTest(t, peerA.dbm.Main, peerA.mediaDir)
	seedMovies(peerB.mediaDir, []string{"PeerB_01", "PeerB_02", "PeerB_03"})
	api.CatalogMediaForTest(t, peerB.dbm.Main, peerB.mediaDir)

	// Wrap peer HTTP handlers with counting proxies so we can verify cursor hops do NOT refetch
	// or reconstruct complete peer catalogs on every page.
	var peerACatalogHits, peerBCatalogHits atomic.Int64
	proxyA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/exchange/v1/catalog") {
			peerACatalogHits.Add(1)
		}
		peerA.srv.Handler().ServeHTTP(w, r)
	}))
	defer proxyA.Close()
	proxyB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/exchange/v1/catalog") {
			peerBCatalogHits.Add(1)
		}
		peerB.srv.Handler().ServeHTTP(w, r)
	}))
	defer proxyB.Close()

	connectPeer := func(peer *exchangeHarness, proxyURL, name string) {
		t.Helper()
		resp, raw := peer.doJSON(t, peer.ownerCookie, http.MethodPost, "/api/v1/exchange/passes", map[string]any{
			"label":        "Viewer",
			"server_name":  name,
			"server_url":   proxyURL,
			"share_movies": true,
			"share_tv":     true,
			"max_streams":  2,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create pass %s: %d %s", name, resp.StatusCode, string(raw))
		}
		var created struct {
			PassCode string `json:"pass_code"`
		}
		_ = json.Unmarshal(raw, &created)
		resp, raw = viewer.doJSON(t, viewer.ownerCookie, http.MethodPost, "/api/v1/exchange/connect", map[string]any{
			"pass_code":         created.PassCode,
			"allow_private_net": true,
			"my_server_name":    "ViewerBox",
			"my_server_url":     viewer.ts.URL,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("connect %s: %d %s", name, resp.StatusCode, string(raw))
		}
	}
	connectPeer(peerA, proxyA.URL, "Peer Alpha")
	connectPeer(peerB, proxyB.URL, "Peer Bravo")

	var ownerID int64
	if err := viewer.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE role = 'owner' LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	qr, err := connect.NewService(viewer.dbm).CreateQRPairPass(ctx, ownerID, "viewer-srv", "ViewerBox", viewer.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	rb, _ := json.Marshal(map[string]string{"code": qr.Code, "device_name": "PeerPagerTV", "platform": "tvos"})
	pResp, err := http.Post(viewer.ts.URL+"/api/v1/connect/v1/redeem", "application/json", bytes.NewReader(rb))
	if err != nil || pResp.StatusCode != http.StatusOK {
		t.Fatalf("redeem viewer device: %v %v", err, pResp)
	}
	var dev struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.NewDecoder(pResp.Body).Decode(&dev)
	pResp.Body.Close()

	type catResp struct {
		Total      int    `json:"total"`
		LocalTotal int    `json:"local_total"`
		PeerTotal  int    `json:"peer_total"`
		HasMore    bool   `json:"has_more"`
		NextCursor string `json:"next_cursor"`
		Items      []struct {
			SourceID string `json:"source_id"`
			ItemID   string `json:"item_id"`
			Name     string `json:"name"`
		} `json:"items"`
	}
	fetchPage := func(cursor string, refresh bool) catResp {
		t.Helper()
		u := viewer.ts.URL + "/api/v1/watch/v1/catalog?include_peers=1&limit=2"
		if cursor != "" {
			u += "&cursor=" + url.QueryEscape(cursor)
		}
		if refresh {
			u += "&refresh=1"
		}
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		req.Header.Set("Authorization", "Bearer "+dev.DeviceToken)
		r, err := http.DefaultClient.Do(req)
		if err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("catalog cursor=%q failed: %v %v", cursor, err, r)
		}
		defer r.Body.Close()
		var out catResp
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. Walk ALL 8 items (2 local + 3 PeerA + 3 PeerB) via cursor with limit=2 (4 hops!).
	//    Verify total=8 (local_total=2, peer_total=6) stays 100% consistent across every hop!
	seen := map[string]bool{}
	var orderedNames []string
	cursor := ""
	hops := 0
	for hops < 10 {
		hops++
		page := fetchPage(cursor, false)
		if page.Total != 8 || page.LocalTotal != 2 || page.PeerTotal != 6 {
			t.Fatalf("hop %d inconsistent totals: total=%d local=%d peer=%d, want 8/2/6", hops, page.Total, page.LocalTotal, page.PeerTotal)
		}
		for _, it := range page.Items {
			key := it.SourceID + "|" + it.ItemID
			if seen[key] {
				t.Fatalf("hop %d duplicate item %q", hops, key)
			}
			seen[key] = true
			orderedNames = append(orderedNames, it.Name)
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor == "" {
			t.Fatalf("hop %d has_more=true without next_cursor", hops)
		}
		cursor = page.NextCursor
	}
	if len(seen) != 8 || hops != 4 {
		t.Fatalf("multi-peer cursor walk collected %d items in %d hops (names=%v), want 8 items in 4 hops", len(seen), hops, orderedNames)
	}

	// 2. Verify cache hit: Peer A and Peer B catalog HTTP endpoints were each hit ONLY ONCE across all 4 hops!
	if peerACatalogHits.Load() != 1 || peerBCatalogHits.Load() != 1 {
		t.Fatalf("expected 1 cached catalog fetch per peer across 4 cursor hops, got peerA=%d peerB=%d",
			peerACatalogHits.Load(), peerBCatalogHits.Load())
	}

	// 3. Verify EXPLAIN QUERY PLAN on watch_peer_index tuple cursor uses SEARCH + idx_watch_peer_index_sort.
	var a, b, c int
	var planDetail string
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx,
		"EXPLAIN QUERY PLAN SELECT peer_id, item_id FROM watch_peer_index WHERE (sort_name, peer_id, item_id) > (?, ?, ?) ORDER BY sort_name ASC, peer_id ASC, item_id ASC LIMIT 10",
		"peera_01.mp4", int64(1), "abc",
	).Scan(&a, &b, &c, &planDetail); err != nil {
		t.Fatalf("EXPLAIN watch_peer_index: %v", err)
	}
	upperPlan := strings.ToUpper(planDetail)
	if !strings.Contains(upperPlan, "SEARCH") || !strings.Contains(upperPlan, "IDX_WATCH_PEER_INDEX_SORT") || strings.Contains(upperPlan, "SCAN") {
		t.Fatalf("watch_peer_index cursor must use indexed SEARCH on idx_watch_peer_index_sort: %s", planDetail)
	}

	// 4. Peer failure resilience: take Peer B offline and force refresh -> local + Peer A still paginate cleanly!
	proxyB.Close()
	resilient := fetchPage("", true)
	if resilient.LocalTotal != 2 || len(resilient.Items) != 2 {
		t.Fatalf("catalog failed when one peer was unreachable: %+v", resilient)
	}
	if peerACatalogHits.Load() < 2 {
		t.Fatalf("expected Peer A to refresh cleanly even while Peer B was offline, hits=%d", peerACatalogHits.Load())
	}

	// 5. Genuine HTTP 403 (share_paused=true) via /api/v1/exchange/peers/{id}/catalog MUST immediately purge
	// Peer A's indexed rows from watch_peer_index AND decrement watch_index_counts('peers')!
	var peerAIDOnA int64
	if err := peerA.dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM exchange_peers LIMIT 1").Scan(&peerAIDOnA); err != nil {
		t.Fatalf("lookup viewer peer on A: %v", err)
	}
	if resp, raw := peerA.doJSON(t, peerA.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/exchange/peers/%d", peerAIDOnA), map[string]any{
		"share_paused": true,
	}); resp.StatusCode != http.StatusOK {
		t.Fatalf("pause sharing on A: %d %s", resp.StatusCode, string(raw))
	}
	var peerAOnViewer, peerBOnViewer int64
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM exchange_peers WHERE name = 'Peer Alpha' LIMIT 1").Scan(&peerAOnViewer); err != nil {
		t.Fatalf("lookup peerA on viewer: %v", err)
	}
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM exchange_peers WHERE name = 'Peer Bravo' LIMIT 1").Scan(&peerBOnViewer); err != nil {
		t.Fatalf("lookup peerB on viewer: %v", err)
	}
	// Hit the direct peer catalog route (HTTP 403): centralized purge in FetchPeerCatalog MUST clear watch_peer_index!
	if resp, _ := viewer.doJSON(t, viewer.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog?refresh=1", peerAOnViewer), nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected HTTP 403 from paused peer A catalog route, got %d", resp.StatusCode)
	}
	var peerAIndexed, peerCountNow int
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_peer_index WHERE peer_id = ?", peerAOnViewer).Scan(&peerAIndexed); err != nil || peerAIndexed != 0 {
		t.Fatalf("paused peer A (403) rows were not purged from watch_peer_index: count=%d err=%v", peerAIndexed, err)
	}
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx, "SELECT item_count FROM watch_index_counts WHERE scope_key = 'peers'").Scan(&peerCountNow); err != nil || peerCountNow != 3 {
		t.Fatalf("watch_index_counts('peers') after HTTP 403 purge = %d (err=%v), want 3 (Peer Bravo only)", peerCountNow, err)
	}

	// 5b. Unpause Peer A, re-sync so Peer A has 3 rows again, then genuinely REVOKE (delete viewer on Peer A -> HTTP 401):
	// Watch catalog refresh MUST purge Peer A's rows immediately!
	if resp, raw := peerA.doJSON(t, peerA.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/exchange/peers/%d", peerAIDOnA), map[string]any{
		"share_paused": false,
	}); resp.StatusCode != http.StatusOK {
		t.Fatalf("unpause sharing on A: %d %s", resp.StatusCode, string(raw))
	}
	_ = fetchPage("", true)
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_peer_index WHERE peer_id = ?", peerAOnViewer).Scan(&peerAIndexed); err != nil || peerAIndexed != 3 {
		t.Fatalf("expected 3 re-synced rows for Peer A before 401 revoke, got %d (err=%v)", peerAIndexed, err)
	}
	if resp, raw := peerA.doJSON(t, peerA.ownerCookie, http.MethodDelete, fmt.Sprintf("/api/v1/exchange/peers/%d", peerAIDOnA), nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke viewer on A: %d %s", resp.StatusCode, string(raw))
	}
	_ = fetchPage("", true)
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_peer_index WHERE peer_id = ?", peerAOnViewer).Scan(&peerAIndexed); err != nil || peerAIndexed != 0 {
		t.Fatalf("revoked peer A (401) rows were not purged from watch_peer_index: count=%d err=%v", peerAIndexed, err)
	}
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx, "SELECT item_count FROM watch_index_counts WHERE scope_key = 'peers'").Scan(&peerCountNow); err != nil || peerCountNow != 3 {
		t.Fatalf("watch_index_counts('peers') after HTTP 401 purge = %d (err=%v), want 3 (Peer Bravo only)", peerCountNow, err)
	}

	// 6. Final-peer deletion total consistency: delete BOTH peers via API -> watch_index_counts('peers') MUST drop
	// to 0 immediately and catalog total MUST equal local_total (2)!
	for _, pid := range []int64{peerAOnViewer, peerBOnViewer} {
		if resp, raw := viewer.doJSON(t, viewer.ownerCookie, http.MethodDelete, fmt.Sprintf("/api/v1/exchange/peers/%d", pid), nil); resp.StatusCode != http.StatusOK {
			t.Fatalf("delete peer %d: %d %s", pid, resp.StatusCode, string(raw))
		}
	}
	var peerCountRow int
	if err := viewer.dbm.ReadMain().QueryRowContext(ctx, "SELECT item_count FROM watch_index_counts WHERE scope_key = 'peers'").Scan(&peerCountRow); err != nil || peerCountRow != 0 {
		t.Fatalf("watch_index_counts('peers') after deleting final peer = %d (err=%v), want 0", peerCountRow, err)
	}
	afterDeleteAll := fetchPage("", false)
	if afterDeleteAll.Total != 2 || afterDeleteAll.LocalTotal != 2 || afterDeleteAll.PeerTotal != 0 {
		t.Fatalf("after deleting all peers: total=%d local=%d peer=%d, want 2/2/0", afterDeleteAll.Total, afterDeleteAll.LocalTotal, afterDeleteAll.PeerTotal)
	}
}
