package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/connect"
)

func TestFailingPeerCatalogIsNotRefetchedOnEveryCatalogPage(t *testing.T) {
	ctx := context.Background()
	viewer := newExchangeHarness(t, "view_owner", "ViewSecret123!")
	peerA := newExchangeHarness(t, "peera_owner", "PeerASecret123!")
	peerB := newExchangeHarness(t, "peerb_owner", "PeerBSecret123!")
	for _, n := range []string{"PeerA_01", "PeerA_02", "PeerA_03"} {
		full := filepath.Join(peerA.mediaDir, "Movies", n, n+".mp4")
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("VIDEO-"+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	api.CatalogMediaForTest(t, peerA.dbm.Main, peerA.mediaDir)
	var aHits, bHits atomic.Int64
	var bBroken atomic.Bool
	proxyA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/exchange/v1/catalog") {
			aHits.Add(1)
		}
		peerA.srv.Handler().ServeHTTP(w, r)
	}))
	defer proxyA.Close()
	proxyB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/exchange/v1/catalog") {
			bHits.Add(1)
			if bBroken.Load() {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items": "not a list"`))
				return
			}
		}
		peerB.srv.Handler().ServeHTTP(w, r)
	}))
	defer proxyB.Close()
	connectPeer := func(peer *exchangeHarness, proxyURL, name string) {
		t.Helper()
		resp, raw := peer.doJSON(t, peer.ownerCookie, http.MethodPost, "/api/v1/exchange/passes", map[string]any{
			"label": "Viewer", "server_name": name, "server_url": proxyURL, "share_movies": true, "share_tv": true, "max_streams": 2,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create pass %s: %d %s", name, resp.StatusCode, string(raw))
		}
		var created struct {
			PassCode string `json:"pass_code"`
		}
		_ = json.Unmarshal(raw, &created)
		resp, raw = viewer.doJSON(t, viewer.ownerCookie, http.MethodPost, "/api/v1/exchange/connect", map[string]any{
			"pass_code": created.PassCode, "allow_private_net": true, "my_server_name": "ViewerBox", "my_server_url": viewer.ts.URL,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("connect %s: %d %s", name, resp.StatusCode, string(raw))
		}
	}
	connectPeer(peerA, proxyA.URL, "Peer Alpha")
	connectPeer(peerB, proxyB.URL, "Peer Bravo")
	bBroken.Store(true)
	_, _ = viewer.dbm.Cache.ExecContext(ctx, "DELETE FROM exchange_catalog_cache")
	aHits.Store(0)
	bHits.Store(0)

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

	type page struct {
		PeerTotal int `json:"peer_total"`
	}
	fetch := func(query string) page {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, viewer.ts.URL+"/api/v1/watch/v1/catalog?include_peers=1&limit=2"+query, nil)
		req.Header.Set("Authorization", "Bearer "+dev.DeviceToken)
		r, err := http.DefaultClient.Do(req)
		if err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("catalog request failed: %v %v", err, r)
		}
		defer r.Body.Close()
		var out page
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	stamps := map[string]bool{}
	var last page
	for i := 0; i < 4; i++ {
		last = fetch("")
		time.Sleep(400 * time.Millisecond)
		var st string
		_ = viewer.dbm.ReadMain().QueryRow("SELECT COALESCE(MAX(updated_at),'') FROM watch_peer_index").Scan(&st)
		stamps[st] = true
	}
	if last.PeerTotal != 3 {
		t.Errorf("peer_total = %d, want the healthy peer's 3 items", last.PeerTotal)
	}
	if bHits.Load() != 1 || aHits.Load() != 1 || len(stamps) != 1 {
		t.Errorf("4 catalog pages: failing peer fetched %d times, healthy peer %d times, peer rows written %d times; want 1 each",
			bHits.Load(), aHits.Load(), len(stamps))
	}

	// An explicit refresh still retries at once, and picks the peer up when it works again.
	bBroken.Store(false)
	if got := fetch("&refresh=1"); got.PeerTotal != 3 {
		t.Errorf("peer_total after refresh = %d, want 3 (the second peer shares nothing)", got.PeerTotal)
	}
	if bHits.Load() != 2 {
		t.Errorf("refresh fetched the recovered peer %d times in total, want 2", bHits.Load())
	}
}
