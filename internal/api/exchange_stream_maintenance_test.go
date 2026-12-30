package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

// A paired server's viewer has a shared movie open and is not reading. Neither the server that
// shares the file nor the one relaying it may be kept from starting exclusive maintenance.
func TestOpenExchangeStreamDoesNotBlockMaintenance(t *testing.T) {
	alice := newExchangeHarness(t, "alice_owner", "AliceSecret123!")
	bob := newExchangeHarness(t, "bob_owner", "BobSecret123!")

	dir := filepath.Join(alice.mediaDir, "Movies", "Arrival (2016)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	movie := filepath.Join(dir, "Arrival (2016).mp4")
	if err := os.WriteFile(movie, []byte("MP4"), 0o644); err != nil {
		t.Fatal(err)
	}
	api.CatalogMediaForTest(t, alice.dbm.Main, alice.mediaDir)
	if err := os.Truncate(movie, 256<<20); err != nil {
		t.Fatal(err)
	}

	resp, raw := alice.doJSON(t, alice.ownerCookie, http.MethodPost, "/api/v1/exchange/passes", map[string]any{
		"label": "Bob", "server_name": "Alice", "server_url": alice.ts.URL, "share_movies": true, "share_tv": true, "max_streams": 2,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create pass = %d: %s", resp.StatusCode, raw)
	}
	var pass struct {
		PassCode string `json:"pass_code"`
	}
	_ = json.Unmarshal(raw, &pass)
	resp, raw = bob.doJSON(t, bob.ownerCookie, http.MethodPost, "/api/v1/exchange/connect", map[string]any{
		"pass_code": pass.PassCode, "allow_private_net": true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("connect = %d: %s", resp.StatusCode, raw)
	}
	var peer struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(raw, &peer)
	resp, raw = bob.doJSON(t, bob.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog", peer.ID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog = %d: %s", resp.StatusCode, raw)
	}
	var cat struct {
		Files []struct {
			ItemID string `json:"item_id"`
			Name   string `json:"name"`
		} `json:"files"`
	}
	_ = json.Unmarshal(raw, &cat)
	var itemID string
	for _, f := range cat.Files {
		if strings.Contains(f.Name, "Arrival") {
			itemID = f.ItemID
		}
	}
	if itemID == "" {
		t.Fatalf("shared movie not in catalog: %s", raw)
	}

	openStream := func() *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/exchange/peers/%d/stream?item=%s", bob.ts.URL, peer.ID, itemID), nil)
		req.AddCookie(bob.ownerCookie)
		res, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("stream = %d", res.StatusCode)
		}
		time.Sleep(300 * time.Millisecond)
		return res
	}
	for _, c := range []struct {
		name string
		h    *exchangeHarness
	}{{"relaying server", bob}, {"sharing server", alice}} {
		res := openStream()
		g := c.h.srv.Maintenance()
		g.DrainTimeout = 3 * time.Second
		release, err := g.Begin(context.Background())
		_ = res.Body.Close()
		if err != nil {
			t.Fatalf("%s: maintenance could not start while a shared video was open: %v", c.name, err)
		}
		release()
	}
}
