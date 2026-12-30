package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
)

// A paired server refuses a catalog of more than 5000 items outright, so a larger shared library
// is offered up to that size instead of failing to load at all.
func TestLargeSharedLibraryStillLoadsOnPairedServer(t *testing.T) {
	alice := newExchangeHarness(t, "alice_owner", "AliceSecret123!")
	bob := newExchangeHarness(t, "bob_owner", "BobSecret123!")

	movies := filepath.Join(alice.mediaDir, "Movies")
	if err := os.MkdirAll(movies, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5003; i++ {
		if err := os.WriteFile(filepath.Join(movies, fmt.Sprintf("Film Number %04d (2001).mkv", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	api.CatalogMediaForTest(t, alice.dbm.Main, alice.mediaDir)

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
		if len(raw) > 300 {
			raw = raw[:300]
		}
		t.Fatalf("catalog of a large shared library = %d: %s", resp.StatusCode, raw)
	}
	var cat struct {
		Files []struct {
			ItemID string `json:"item_id"`
		} `json:"files"`
	}
	_ = json.Unmarshal(raw, &cat)
	if len(cat.Files) != 5000 {
		t.Fatalf("paired server sees %d items, want 5000", len(cat.Files))
	}
}
