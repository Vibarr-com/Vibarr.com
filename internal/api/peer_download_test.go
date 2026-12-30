package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

func TestExchangePeerDownloadEndToEndAndRootRouting(t *testing.T) {
	alice := newExchangeHarness(t, "alice_dl", "AliceSecret123!")
	bob := newExchangeHarness(t, "bob_dl", "BobSecret123!")

	// Seed Alice's library with a movie and a TV episode.
	moviePayload := bytes.Repeat([]byte("M"), 64*1024)
	tvPayload := bytes.Repeat([]byte("T"), 48*1024)

	movieRel := filepath.Join("Movies", "Big Buck Bunny (2008)", "Big Buck Bunny (2008).mkv")
	tvRel := filepath.Join("TV", "Cosmos", "Season 01", "Cosmos - S01E01.mkv")
	for _, seed := range []struct {
		rel  string
		data []byte
	}{
		{movieRel, moviePayload},
		{tvRel, tvPayload},
	} {
		full := filepath.Join(alice.mediaDir, seed.rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, seed.data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	api.CatalogMediaForTest(t, alice.dbm.Main, alice.mediaDir)

	// Configure separate primary Movie and TV roots on Bob.
	bobMovieRootDir := filepath.Join(t.TempDir(), "bob-movies")
	bobTVRootDir := filepath.Join(t.TempDir(), "bob-tv")
	for _, d := range []string{bobMovieRootDir, bobTVRootDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var movieRootID, tvRootID string
	{
		resp, raw := bob.doJSON(t, bob.ownerCookie, http.MethodPost, "/api/v1/library/roots", map[string]any{
			"path":       bobMovieRootDir,
			"label":      "Primary Movies",
			"media_kind": "movie",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("add movie root failed (%d): %s", resp.StatusCode, string(raw))
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &out)
		movieRootID = out.ID
	}
	{
		resp, raw := bob.doJSON(t, bob.ownerCookie, http.MethodPost, "/api/v1/library/roots", map[string]any{
			"path":       bobTVRootDir,
			"label":      "Primary TV",
			"media_kind": "tv",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("add tv root failed (%d): %s", resp.StatusCode, string(raw))
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &out)
		tvRootID = out.ID
	}
	for _, def := range []struct {
		kind   string
		rootID string
	}{
		{"movie", movieRootID},
		{"tv", tvRootID},
	} {
		resp, raw := bob.doJSON(t, bob.ownerCookie, http.MethodPut, "/api/v1/library/roots/default", map[string]any{
			"media_kind": def.kind,
			"root_id":    def.rootID,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("set default %s failed (%d): %s", def.kind, resp.StatusCode, string(raw))
		}
	}

	// Alice creates a default pass (allow_downloads=false).
	passResp, passRaw := alice.doJSON(t, alice.ownerCookie, http.MethodPost, "/api/v1/exchange/passes", map[string]any{
		"label":       "For Bob",
		"server_name": "Alice Server",
		"server_url":  alice.ts.URL,
	})
	if passResp.StatusCode != http.StatusCreated {
		t.Fatalf("create pass failed (%d): %s", passResp.StatusCode, string(passRaw))
	}
	var created struct {
		PassCode string `json:"pass_code"`
	}
	_ = json.Unmarshal(passRaw, &created)

	// Bob connects to Alice.
	connResp, connRaw := bob.doJSON(t, bob.ownerCookie, http.MethodPost, "/api/v1/exchange/connect", map[string]any{
		"pass_code":         created.PassCode,
		"allow_private_net": true,
	})
	if connResp.StatusCode != http.StatusCreated {
		t.Fatalf("connect failed (%d): %s", connResp.StatusCode, string(connRaw))
	}
	var bobPeer struct {
		ID                   int64 `json:"id"`
		RemoteAllowDownloads bool  `json:"remote_allow_downloads"`
	}
	_ = json.Unmarshal(connRaw, &bobPeer)
	if bobPeer.RemoteAllowDownloads {
		t.Fatal("expected remote_allow_downloads=false by default")
	}

	// Fetch Alice's catalog from Bob to obtain opaque item IDs.
	catResp, catRaw := bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog?refresh=1", bobPeer.ID), nil)
	if catResp.StatusCode != http.StatusOK {
		t.Fatalf("catalog failed (%d): %s", catResp.StatusCode, string(catRaw))
	}
	var cat struct {
		AllowDownloads bool `json:"allow_downloads"`
		Files          []struct {
			ItemID    string `json:"item_id"`
			MediaType string `json:"media_type"`
			Title     string `json:"title"`
			Year      int    `json:"year"`
			Season    int    `json:"season"`
			Episode   int    `json:"episode"`
			Ext       string `json:"ext"`
		} `json:"files"`
	}
	_ = json.Unmarshal(catRaw, &cat)
	if cat.AllowDownloads {
		t.Fatal("expected catalog allow_downloads=false before Alice enables it")
	}
	var movieItemID, tvItemID string
	for _, f := range cat.Files {
		if f.MediaType == "movie" {
			movieItemID = f.ItemID
		} else if f.MediaType == "tv" {
			tvItemID = f.ItemID
		}
	}
	if movieItemID == "" || tvItemID == "" {
		t.Fatalf("missing movie/tv items in catalog: %+v", cat.Files)
	}

	// Fail-closed: Bob's download attempt is rejected with 403 while Alice has allow_downloads=false.
	denyResp, _ := bob.doJSON(t, bob.ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/exchange/peers/%d/download", bobPeer.ID), map[string]any{
		"item_id":    movieItemID,
		"media_type": "movie",
		"title":      "Big Buck Bunny",
		"year":       2008,
		"ext":        ".mkv",
	})
	if denyResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when remote_allow_downloads=false, got %d", denyResp.StatusCode)
	}

	// Alice enables allow_downloads for Bob's peer entry.
	alicePeersResp, alicePeersRaw := alice.doJSON(t, alice.ownerCookie, http.MethodGet, "/api/v1/exchange/peers", nil)
	if alicePeersResp.StatusCode != http.StatusOK {
		t.Fatalf("list alice peers failed: %d", alicePeersResp.StatusCode)
	}
	var alicePeers struct {
		Peers []struct {
			ID int64 `json:"id"`
		} `json:"peers"`
	}
	_ = json.Unmarshal(alicePeersRaw, &alicePeers)
	if len(alicePeers.Peers) != 1 {
		t.Fatalf("expected 1 peer on Alice, got %d", len(alicePeers.Peers))
	}
	updResp, updRaw := alice.doJSON(t, alice.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/exchange/peers/%d", alicePeers.Peers[0].ID), map[string]any{
		"allow_downloads": true,
	})
	if updResp.StatusCode != http.StatusOK {
		t.Fatalf("enable allow_downloads failed (%d): %s", updResp.StatusCode, string(updRaw))
	}

	// Bob pings Alice so remote_allow_downloads updates to true.
	pingResp, pingRaw := bob.doJSON(t, bob.ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/exchange/peers/%d/ping", bobPeer.ID), nil)
	if pingResp.StatusCode != http.StatusOK {
		t.Fatalf("ping failed (%d): %s", pingResp.StatusCode, string(pingRaw))
	}
	var pingOut struct {
		AllowDownloads bool `json:"allow_downloads"`
	}
	_ = json.Unmarshal(pingRaw, &pingOut)
	if !pingOut.AllowDownloads {
		t.Fatalf("expected ping allow_downloads=true, got %s", string(pingRaw))
	}

	// Bob downloads the movie (should land in bobMovieRootDir) and the TV episode (should land in bobTVRootDir).
	dlMovieResp, dlMovieRaw := bob.doJSON(t, bob.ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/exchange/peers/%d/download", bobPeer.ID), map[string]any{
		"item_id":    movieItemID,
		"media_type": "movie",
		"title":      "Big Buck Bunny",
		"year":       2008,
		"ext":        ".mkv",
	})
	if dlMovieResp.StatusCode != http.StatusAccepted {
		t.Fatalf("start movie download failed (%d): %s", dlMovieResp.StatusCode, string(dlMovieRaw))
	}
	var movieJob struct {
		ID      string `json:"id"`
		RootID  string `json:"root_id"`
		RelPath string `json:"rel_path"`
	}
	_ = json.Unmarshal(dlMovieRaw, &movieJob)
	if movieJob.RootID != movieRootID {
		t.Fatalf("movie job routed to root %s, want movieRoot %s", movieJob.RootID, movieRootID)
	}

	dlTVResp, dlTVRaw := bob.doJSON(t, bob.ownerCookie, http.MethodPost, fmt.Sprintf("/api/v1/exchange/peers/%d/download", bobPeer.ID), map[string]any{
		"item_id":    tvItemID,
		"media_type": "tv",
		"title":      "Cosmos",
		"season":     1,
		"episode":    1,
		"ext":        ".mkv",
	})
	if dlTVResp.StatusCode != http.StatusAccepted {
		t.Fatalf("start tv download failed (%d): %s", dlTVResp.StatusCode, string(dlTVRaw))
	}
	var tvJob struct {
		ID      string `json:"id"`
		RootID  string `json:"root_id"`
		RelPath string `json:"rel_path"`
	}
	_ = json.Unmarshal(dlTVRaw, &tvJob)
	if tvJob.RootID != tvRootID {
		t.Fatalf("tv job routed to root %s, want tvRoot %s", tvJob.RootID, tvRootID)
	}

	// Poll GET /api/v1/exchange/downloads until both jobs complete.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		listResp, listRaw := bob.doJSON(t, bob.ownerCookie, http.MethodGet, "/api/v1/exchange/downloads", nil)
		if listResp.StatusCode != http.StatusOK {
			t.Fatalf("list downloads failed (%d): %s", listResp.StatusCode, string(listRaw))
		}
		var listOut struct {
			Downloads []struct {
				ID         string  `json:"id"`
				Status     string  `json:"status"`
				BytesDone  int64   `json:"bytes_done"`
				TotalBytes int64   `json:"total_bytes"`
				Pct        float64 `json:"pct"`
				Error      string  `json:"error"`
			} `json:"downloads"`
		}
		_ = json.Unmarshal(listRaw, &listOut)
		doneCount := 0
		for _, d := range listOut.Downloads {
			if d.Status == "failed" {
				t.Fatalf("download %s failed: %s", d.ID, d.Error)
			}
			if d.Status == "completed" {
				doneCount++
			}
		}
		if doneCount == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Verify files exist in their respective primary roots with exact bytes.
	gotMovie, err := os.ReadFile(filepath.Join(bobMovieRootDir, filepath.FromSlash(movieJob.RelPath)))
	if err != nil {
		t.Fatalf("expected movie in primary movie root: %v", err)
	}
	if !bytes.Equal(gotMovie, moviePayload) {
		t.Fatalf("movie bytes mismatch: got %d bytes, want %d", len(gotMovie), len(moviePayload))
	}
	gotTV, err := os.ReadFile(filepath.Join(bobTVRootDir, filepath.FromSlash(tvJob.RelPath)))
	if err != nil {
		t.Fatalf("expected tv episode in primary tv root: %v", err)
	}
	if !bytes.Equal(gotTV, tvPayload) {
		t.Fatalf("tv bytes mismatch: got %d bytes, want %d", len(gotTV), len(tvPayload))
	}

	// Verify both were imported into Bob's library database.
	var titleCount int
	if err := bob.dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM titles").Scan(&titleCount); err != nil {
		t.Fatalf("query titles: %v", err)
	}
	if titleCount < 2 {
		t.Fatalf("expected at least 2 imported titles on Bob, got %d", titleCount)
	}
}

func TestExchangePeerDownloadAccessControl(t *testing.T) {
	h := newExchangeHarness(t, "owner_acl", "OwnerSecret123!")

	// Create a kid user as well so owner, member, kid, and anonymous are all verified.
	kidResp, kidRaw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username":     "kid1",
		"password":     "kidpass1234",
		"role":         "kid",
		"weekly_quota": 2,
		"auto_approve": false,
		"max_rating":   "G",
	})
	if kidResp.StatusCode != http.StatusCreated {
		t.Fatalf("create kid failed (%d): %s", kidResp.StatusCode, string(kidRaw))
	}
	loginResp, err := http.Post(h.ts.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"kid1","password":"kidpass1234"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("kid login failed: %v", err)
	}
	var kidCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "vibarr_session" {
			kidCookie = c
		}
	}
	loginResp.Body.Close()

	// Create an owner API key to verify POST/DELETE require interactive session, not API key.
	keyResp, keyRaw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/auth/api-keys", map[string]any{
		"name":   "test-admin-key",
		"scopes": []string{"admin"},
	})
	if keyResp.StatusCode != http.StatusCreated {
		t.Fatalf("create api key failed (%d): %s", keyResp.StatusCode, string(keyRaw))
	}
	var keyOut struct {
		Key    string `json:"key"`
		RawKey string `json:"raw_key"`
		APIKey string `json:"api_key"`
	}
	_ = json.Unmarshal(keyRaw, &keyOut)
	apiKey := keyOut.Key
	if apiKey == "" {
		apiKey = keyOut.RawKey
	}
	if apiKey == "" {
		apiKey = keyOut.APIKey
	}
	if apiKey == "" {
		if idx := strings.Index(string(keyRaw), "vbr_"); idx >= 0 {
			rest := string(keyRaw)[idx:]
			if end := strings.IndexAny(rest, `"`); end > 0 {
				apiKey = rest[:end]
			}
		}
	}
	if apiKey == "" {
		t.Fatalf("could not extract api key from %s", string(keyRaw))
	}

	ownerRoutes := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/exchange/downloads", nil},
		{http.MethodPost, "/api/v1/exchange/peers/1/download", map[string]any{"item_id": "abc", "media_type": "movie"}},
		{http.MethodDelete, "/api/v1/exchange/downloads/nonexistent", nil},
	}

	for _, rt := range ownerRoutes {
		// Anonymous -> 401
		anonResp, _ := h.doJSON(t, nil, rt.method, rt.path, rt.body)
		if anonResp.StatusCode != http.StatusUnauthorized {
			t.Errorf("anon %s %s = %d, want 401", rt.method, rt.path, anonResp.StatusCode)
		}
		// Member -> 403
		memResp, _ := h.doJSON(t, h.memCookie, rt.method, rt.path, rt.body)
		if memResp.StatusCode != http.StatusForbidden {
			t.Errorf("member %s %s = %d, want 403", rt.method, rt.path, memResp.StatusCode)
		}
		// Kid -> 403
		kResp, _ := h.doJSON(t, kidCookie, rt.method, rt.path, rt.body)
		if kResp.StatusCode != http.StatusForbidden {
			t.Errorf("kid %s %s = %d, want 403", rt.method, rt.path, kResp.StatusCode)
		}
	}

	// API key must be rejected with 403 on POST and DELETE interactive-session routes.
	for _, rt := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/v1/exchange/peers/1/download", `{"item_id":"abc","media_type":"movie"}`},
		{http.MethodDelete, "/api/v1/exchange/downloads/nonexistent", ""},
	} {
		var rdr io.Reader
		if rt.body != "" {
			rdr = strings.NewReader(rt.body)
		}
		req, _ := http.NewRequest(rt.method, h.ts.URL+rt.path, rdr)
		req.Header.Set("X-Api-Key", apiKey)
		if rt.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("api-key %s %s: %v", rt.method, rt.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("api-key %s %s = %d, want 403", rt.method, rt.path, resp.StatusCode)
		}
	}

	// Peer v1 download route rejects anonymous/owner/member/kid cookies (peer token only).
	for name, cookie := range map[string]*http.Cookie{
		"anon":   nil,
		"owner":  h.ownerCookie,
		"member": h.memCookie,
		"kid":    kidCookie,
	} {
		resp, _ := h.doJSON(t, cookie, http.MethodGet, "/api/v1/exchange/v1/download?item=0123456789abcdef0123456789abcdef", nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s GET /api/v1/exchange/v1/download = %d, want 401", name, resp.StatusCode)
		}
	}
}
