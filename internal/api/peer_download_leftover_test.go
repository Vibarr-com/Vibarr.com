package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
)

func TestPeerDownloadReplacesPartialFileLeftByACrash(t *testing.T) {
	host := newExchangeHarness(t, "leftover_host", "HostSecret123!")
	guest := newExchangeHarness(t, "leftover_guest", "GuestSecret123!")

	payload := bytes.Repeat([]byte("M"), 64*1024)
	src := filepath.Join(host.mediaDir, "Movies", "Big Buck Bunny (2008)", "Big Buck Bunny (2008).mkv")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	api.CatalogMediaForTest(t, host.dbm.Main, host.mediaDir)

	call := func(h *exchangeHarness, method, path string, body any, want int, out any) {
		t.Helper()
		resp, raw := h.doJSON(t, h.ownerCookie, method, path, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, raw)
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatal(err)
			}
		}
	}

	var pass struct {
		PassCode string `json:"pass_code"`
	}
	call(host, http.MethodPost, "/api/v1/exchange/passes", map[string]any{
		"label": "Guest", "server_name": "Host", "server_url": host.ts.URL, "allow_downloads": true,
	}, http.StatusCreated, &pass)
	var peer struct {
		ID int64 `json:"id"`
	}
	call(guest, http.MethodPost, "/api/v1/exchange/connect", map[string]any{
		"pass_code": pass.PassCode, "allow_private_net": true,
	}, http.StatusCreated, &peer)
	var hostPeers struct {
		Peers []struct {
			ID int64 `json:"id"`
		} `json:"peers"`
	}
	call(host, http.MethodGet, "/api/v1/exchange/peers", nil, http.StatusOK, &hostPeers)
	if len(hostPeers.Peers) != 1 {
		t.Fatalf("host peers = %d, want 1", len(hostPeers.Peers))
	}
	call(host, http.MethodPatch, fmt.Sprintf("/api/v1/exchange/peers/%d", hostPeers.Peers[0].ID), map[string]any{"allow_downloads": true}, http.StatusOK, nil)
	call(guest, http.MethodPost, fmt.Sprintf("/api/v1/exchange/peers/%d/ping", peer.ID), nil, http.StatusOK, nil)
	var cat struct {
		Files []struct {
			ItemID string `json:"item_id"`
		} `json:"files"`
	}
	call(guest, http.MethodGet, fmt.Sprintf("/api/v1/exchange/peers/%d/catalog?refresh=1", peer.ID), nil, http.StatusOK, &cat)
	if len(cat.Files) != 1 {
		t.Fatalf("catalog files = %d, want 1", len(cat.Files))
	}

	dst := filepath.Join(guest.mediaDir, "Movies", "Big Buck Bunny (2008)", "Big Buck Bunny (2008).mkv")
	download := func() (status, errMsg string) {
		t.Helper()
		var job struct {
			ID      string `json:"id"`
			RelPath string `json:"rel_path"`
		}
		call(guest, http.MethodPost, fmt.Sprintf("/api/v1/exchange/peers/%d/download", peer.ID), map[string]any{
			"item_id": cat.Files[0].ItemID, "media_type": "movie", "title": "Big Buck Bunny", "year": 2008, "ext": ".mkv",
		}, http.StatusAccepted, &job)
		if got := filepath.Join(guest.mediaDir, filepath.FromSlash(job.RelPath)); got != dst {
			t.Fatalf("download target = %s, want %s", got, dst)
		}
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			var list struct {
				Downloads []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
					Error  string `json:"error"`
				} `json:"downloads"`
			}
			call(guest, http.MethodGet, "/api/v1/exchange/downloads", nil, http.StatusOK, &list)
			for _, d := range list.Downloads {
				if d.ID == job.ID && (d.Status == "completed" || d.Status == "failed") {
					return d.Status, d.Error
				}
			}
		}
		t.Fatal("download did not finish")
		return "", ""
	}

	leftover := dst + ".vibarr.import.tmp"
	if err := os.MkdirAll(filepath.Dir(leftover), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leftover, []byte("half a movie"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A temp file touched moments ago may belong to a running import: leave it alone.
	if status, _ := download(); status != "failed" {
		t.Fatalf("download over a fresh temp file = %s, want failed", status)
	}
	if raw, err := os.ReadFile(leftover); err != nil || string(raw) != "half a movie" {
		t.Fatalf("fresh temp file was touched: %q, %v", raw, err)
	}

	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(leftover, old, old); err != nil {
		t.Fatal(err)
	}
	if status, msg := download(); status != "completed" {
		t.Fatalf("download over an abandoned temp file = %s (%s), want completed", status, msg)
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file wrong: %d bytes, %v", len(got), err)
	}
	if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
		t.Fatalf("temp file still there: %v", err)
	}
}
