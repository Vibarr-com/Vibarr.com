package api_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWatchV1PeerSubtitleSanitizesHostileVTTStyle(t *testing.T) {
	h := newExchangeHarness(t, "watchowner", "OwnerPass123!")
	h.srv.Exchange().SetAllowLoopbackForTests(true)

	// Hostile peer serves raw VTT containing a CSS STYLE exfiltration block.
	hostileVTT := "WEBVTT\n\nSTYLE\n::cue { background-image: url(https://tracker.invalid/leak); }\n\n00:00:01.000 --> 00:00:04.000\nHello safe line\n"
	peerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/exchange/v1/subtitle" {
			w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
			_, _ = w.Write([]byte(hostileVTT))
			return
		}
		http.NotFound(w, r)
	}))
	defer peerSrv.Close()

	// Insert connected peer record pointing to the mock peer server.
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	encTok := h.dbm.EncryptSecret("exchange_peers.outbound_token", "vbrt_test_peer_token_12345")
	var peerID int64
	if err := h.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO exchange_peers (
				peer_uuid, name, base_url, allow_private_net, verification_code,
				direction, share_movies, share_tv, share_paused, max_streams,
				inbound_token_hash, outbound_token, mutual_status, last_status, created_at, updated_at
			) VALUES ('vbr-hostile-sub-peer', 'PeerSub', ?, 1, '5555-6666', 'outbound', 1, 1, 0, 2, '', ?, 'none', 'online', ?, ?)`,
			peerSrv.URL, encTok, now, now,
		)
		if err != nil {
			return err
		}
		peerID, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Pair an owner Watch device to call /watch/v1/subtitle?peer_id=...
	started, err := h.srv.Connect().StartQuickConnect(ctx, "Apple TV", "tvos")
	if err != nil {
		t.Fatal(err)
	}
	var ownerID int64
	if err := h.dbm.ReadMain().QueryRowContext(ctx, "SELECT id FROM users WHERE role = 'owner' LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.Connect().ApproveQuickConnect(ctx, ownerID, started.DisplayCode); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.srv.Connect().PollQuickConnect(ctx, started.PollSecret, "192.168.1.25")
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/watch/v1/subtitle?peer_id=%d&item=abc123&sub=0", h.ts.URL, peerID), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+claimed.DeviceToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/watch/v1/subtitle?peer_id=%d = %d (%s)", peerID, resp.StatusCode, string(body))
	}
	if csp := resp.Header.Get("Content-Security-Policy"); csp != "sandbox" {
		t.Fatalf("expected Content-Security-Policy: sandbox, got %q", csp)
	}
	got := string(body)
	if strings.Contains(got, "tracker.invalid") || strings.Contains(got, "STYLE") {
		t.Fatalf("peer subtitle was not sanitized, leaked STYLE/URL: %q", got)
	}
	if !strings.Contains(got, "Hello safe line") {
		t.Fatalf("expected cue text preserved, got: %q", got)
	}
}
