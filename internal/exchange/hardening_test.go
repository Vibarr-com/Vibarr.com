package exchange

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidatePeerURLBlocksExtraReservedRanges(t *testing.T) {
	blocked := []string{
		"https://240.0.0.1:9705",
		"https://255.255.255.255:9705",
		"https://192.0.0.1:9705",
		"https://[2002::1]:9705",
		"https://[2001::1]:9705",
		"https://[fec0::1]:9705",
		"https://[::169.254.169.254]:9705",
		"https://[::ffff:0:127.0.0.1]:9705",
	}
	for _, raw := range blocked {
		if _, err := ValidatePeerURL(raw, true); err == nil {
			t.Errorf("ValidatePeerURL(%q, true) succeeded, want error", raw)
		}
	}
}

func TestSafeHTTPClientReusesTransport(t *testing.T) {
	c1 := newSafeHTTPClient(10*time.Second, true, true, true)
	c2 := newSafeHTTPClient(15*time.Second, true, true, true)
	if c1.Transport != c2.Transport {
		t.Fatalf("expected pooled transport reuse across calls with identical policy")
	}
	cStream := newSafeHTTPClientWithHeaderTimeout(0, true, true, true, true)
	if cStream.Transport == c1.Transport {
		t.Fatalf("expected distinct pooled transport for ResponseHeaderTimeout variant")
	}
}

func TestDecodeBoundedRemoteCatalogAndSanitizers(t *testing.T) {
	// Over-limit item count must fail during streaming decode.
	var sb strings.Builder
	sb.WriteString(`{"server_id":"vbr-a","items":[`)
	for i := 0; i < maxRemoteCatalogItems+2; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`{}`)
	}
	sb.WriteString(`]}`)
	if _, err := decodeBoundedRemoteCatalog([]byte(sb.String())); err == nil || !strings.Contains(err.Error(), "item limit") {
		t.Fatalf("expected item limit error, got %v", err)
	}

	// Over-limit subtitle bomb must fail cleanly.
	sb.Reset()
	sb.WriteString(`{"server_id":"vbr-a","items":[{"item_id":"abcdef0123456789","subtitles":[`)
	for i := 0; i < maxRemoteSubtitlesPerItem*4+2; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`{}`)
	}
	sb.WriteString(`]}]}`)
	if _, err := decodeBoundedRemoteCatalog([]byte(sb.String())); err == nil || !strings.Contains(err.Error(), "subtitle limit") {
		t.Fatalf("expected subtitle limit error, got %v", err)
	}

	// Poster sanitizer blocks relative, HTTP, LAN, and secret-query URLs, allowing public HTTPS only.
	if got := sanitizeRemotePosterURL("/api/v1/settings"); got != "" {
		t.Errorf("relative poster URL leaked: %q", got)
	}
	if got := sanitizeRemotePosterURL("http://image.tmdb.org/t/p/w500/x.jpg"); got != "" {
		t.Errorf("plain http poster URL leaked: %q", got)
	}
	if got := sanitizeRemotePosterURL("https://192.168.1.20/poster.jpg"); got != "" {
		t.Errorf("LAN IP poster URL leaked: %q", got)
	}
	if got := sanitizeRemotePosterURL("https://cdn.example.com/p.jpg?apikey=secret"); got != "" {
		t.Errorf("secret query poster URL leaked: %q", got)
	}
	if got := sanitizeRemotePosterURL("https://image.tmdb.org/t/p/w500/abc.jpg"); got != "https://image.tmdb.org/t/p/w500/abc.jpg" {
		t.Errorf("valid HTTPS poster URL altered: %q", got)
	}
}

func TestConnectWithPassPreFlightDuplicateDoesNotBurnPass(t *testing.T) {
	ctx := context.Background()
	svc, _ := openTestExchangeService(t)
	svc.SetAllowLoopbackForTests(true)

	var redeemHits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redeemHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer remote.Close()

	// Seed an existing peer with server_id "vbr-remote-existing-01".
	now := nowRFC3339()
	if err := svc.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO exchange_peers (
				peer_uuid, name, base_url, allow_private_net, verification_code,
				direction, share_movies, share_tv, share_paused, max_streams,
				inbound_token_hash, outbound_token, mutual_status, last_status, created_at, updated_at
			) VALUES ('vbr-remote-existing-01', 'Remote', ?, 1, 'AAAA-BBBB', 'outbound', 1, 1, 0, 2, '', 'v1:stub', 'none', 'online', ?, ?)`,
			remote.URL, now, now,
		)
		return err
	}); err != nil {
		t.Fatalf("seed peer: %v", err)
	}

	passCode, err := EncodePass(PassPayload{
		V:          ProtocolVersion,
		ServerID:   "vbr-remote-existing-01",
		ServerName: "Remote",
		URL:        remote.URL,
		Token:      PassTokenPrefix + "unused_token_1234567890",
		Code:       "AAAA-BBBB",
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = svc.ConnectWithPass(ctx, ConnectInput{
		PassCode:        passCode,
		AllowPrivateNet: true,
	})
	if !errors.Is(err, ErrPeerAlreadyExists) {
		t.Fatalf("expected ErrPeerAlreadyExists, got %v", err)
	}
	if redeemHits.Load() != 0 {
		t.Fatalf("remote redeem endpoint was called %d times on duplicate connect; pass was burned", redeemHits.Load())
	}
}

func TestMarkInboundDisconnectedAllowsRepairAndCancelsStreams(t *testing.T) {
	ctx := context.Background()
	hostSvc, _ := openTestExchangeService(t)

	pass1, err := hostSvc.CreatePass(ctx, CreatePassInput{
		Label:      "Peer1",
		ServerName: "Host",
		ServerURL:  "https://host.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	dec1, _ := DecodePass(pass1.PassCode)
	redeem1, err := hostSvc.RedeemPass(ctx, RedeemRequest{
		Token:           dec1.Token,
		PeerUUID:        "vbr-joiner-uuid-99",
		PeerName:        "Joiner",
		ProtocolVersion: ProtocolVersion,
	})
	if err != nil {
		t.Fatalf("first redeem: %v", err)
	}
	peer, err := hostSvc.AuthenticatePeer(ctx, redeem1.AccessToken)
	if err != nil {
		t.Fatalf("auth first peer: %v", err)
	}

	// Acquire an active stream context and verify pausing cancels it immediately.
	sCtx, release, ok := hostSvc.AcquirePeerStream(ctx, peer.ID, 2)
	if !ok {
		t.Fatalf("expected stream slot")
	}
	defer release()
	paused := true
	if _, err := hostSvc.UpdatePeer(ctx, peer.ID, UpdatePeerInput{SharePaused: &paused}); err != nil {
		t.Fatalf("pause peer: %v", err)
	}
	select {
	case <-sCtx.Done():
	default:
		t.Fatalf("expected active peer stream context to cancel when peer was paused")
	}

	// Graceful disconnect deletes inbound-only peer so a fresh pass from the same UUID succeeds.
	if err := hostSvc.MarkInboundDisconnected(ctx, peer.ID); err != nil {
		t.Fatalf("MarkInboundDisconnected: %v", err)
	}
	pass2, err := hostSvc.CreatePass(ctx, CreatePassInput{
		Label:      "Peer1 Re-pair",
		ServerName: "Host",
		ServerURL:  "https://host.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	dec2, _ := DecodePass(pass2.PassCode)
	if _, err := hostSvc.RedeemPass(ctx, RedeemRequest{
		Token:           dec2.Token,
		PeerUUID:        "vbr-joiner-uuid-99",
		PeerName:        "Joiner",
		ProtocolVersion: ProtocolVersion,
	}); err != nil {
		t.Fatalf("re-pair after graceful disconnect failed: %v", err)
	}
}

func TestFetchPeerSubtitleRejectsInvalidItemID(t *testing.T) {
	ctx := context.Background()
	svc, _ := openTestExchangeService(t)
	now := nowRFC3339()
	enc := svc.db.EncryptSecret(aadOutboundToken, TokenPrefix+"valid_token_abc123")
	var peerID int64
	if err := svc.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO exchange_peers (
				peer_uuid, name, base_url, allow_private_net, verification_code,
				direction, share_movies, share_tv, share_paused, max_streams,
				inbound_token_hash, outbound_token, mutual_status, last_status, created_at, updated_at
			) VALUES ('vbr-sub-peer-1', 'SubPeer', 'https://subpeer.example.com', 0, '1111-2222', 'outbound', 1, 1, 0, 2, '', ?, 'none', 'online', ?, ?)`,
			enc, now, now,
		)
		if err != nil {
			return err
		}
		peerID, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.FetchPeerSubtitle(ctx, peerID, strings.Repeat("a", 65), 0, 0); !errors.Is(err, ErrInvalidItem) {
		t.Fatalf("expected ErrInvalidItem for >64 char itemID, got %v", err)
	}
	if _, err := svc.FetchPeerSubtitle(ctx, peerID, "../etc/passwd", 0, 0); !errors.Is(err, ErrInvalidItem) {
		t.Fatalf("expected ErrInvalidItem for traversal itemID, got %v", err)
	}
}

func TestMarkInboundDisconnectedDeletesPendingMutualOnlyPeer(t *testing.T) {
	ctx := context.Background()
	svc, _ := openTestExchangeService(t)
	now := nowRFC3339()
	encPending := svc.db.EncryptSecret(aadPendingMutual, TokenPrefix+"pending_mutual_tok")
	var peerID int64
	if err := svc.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO exchange_peers (
				peer_uuid, name, base_url, allow_private_net, verification_code,
				direction, share_movies, share_tv, share_paused, max_streams,
				inbound_token_hash, outbound_token, pending_mutual_token, mutual_status, last_status, created_at, updated_at
			) VALUES ('vbr-pending-peer', 'PendingPeer', 'https://pending.example.com', 0, '3333-4444', 'inbound', 1, 1, 0, 2, 'hash1', '', ?, 'offered', 'online', ?, ?)`,
			encPending, now, now,
		)
		if err != nil {
			return err
		}
		peerID, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := svc.MarkInboundDisconnected(ctx, peerID); err != nil {
		t.Fatalf("MarkInboundDisconnected: %v", err)
	}
	if _, err := svc.GetPeer(ctx, peerID); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("expected pending-mutual-only disconnected peer to be deleted, got err=%v", err)
	}
}

func TestDeletePeerRevokesTokenBeforeDisconnectNoticeAndCancelsStreams(t *testing.T) {
	ctx := context.Background()
	svc, _ := openTestExchangeService(t)
	svc.SetAllowLoopbackForTests(true)

	inDisconnect := make(chan struct{})
	releaseDisconnect := make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/exchange/v1/disconnect" {
			close(inDisconnect)
			<-releaseDisconnect
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer remote.Close()

	pass, err := svc.CreatePass(ctx, CreatePassInput{
		Label:      "PeerDel",
		ServerName: "Host",
		ServerURL:  "https://host.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	dec, _ := DecodePass(pass.PassCode)
	redeemed, err := svc.RedeemPass(ctx, RedeemRequest{
		Token:           dec.Token,
		PeerUUID:        "vbr-del-peer-1",
		PeerName:        "HostilePeer",
		ProtocolVersion: ProtocolVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := svc.AuthenticatePeer(ctx, redeemed.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	// Attach outbound URL + token so DeletePeer sends a disconnect notice to the slow peer server.
	encOut := svc.db.EncryptSecret(aadOutboundToken, TokenPrefix+"out_tok_del_test")
	if err := svc.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE exchange_peers SET base_url = ?, outbound_token = ?, allow_private_net = 1 WHERE id = ?",
			remote.URL, encOut, peer.ID,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	sCtx, releaseSlot, ok := svc.AcquirePeerStream(ctx, peer.ID, 2)
	if !ok {
		t.Fatal("expected stream slot")
	}
	defer releaseSlot()

	delErr := make(chan error, 1)
	go func() {
		delErr <- svc.DeletePeer(ctx, peer.ID)
	}()

	select {
	case <-inDisconnect:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for disconnect notice")
	}

	// While the remote peer is stalling the disconnect notice, its inbound token must ALREADY be
	// revoked in SQLite and its active stream context must ALREADY be cancelled.
	if _, err := svc.AuthenticatePeer(ctx, redeemed.AccessToken); !errors.Is(err, ErrPeerUnauthorized) {
		close(releaseDisconnect)
		t.Fatalf("AuthenticatePeer during disconnect notice = %v, want ErrPeerUnauthorized", err)
	}
	select {
	case <-sCtx.Done():
	default:
		close(releaseDisconnect)
		t.Fatal("expected active peer stream to be cancelled before disconnect notice completes")
	}

	close(releaseDisconnect)
	if err := <-delErr; err != nil {
		t.Fatalf("DeletePeer: %v", err)
	}
}
