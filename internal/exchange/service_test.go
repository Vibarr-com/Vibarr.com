package exchange

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func openTestExchangeService(t *testing.T) (*Service, *db.Manager) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	svc := NewService(dbm)
	return svc, dbm
}

func TestValidatePeerURLSecurity(t *testing.T) {
	cases := []struct {
		name         string
		raw          string
		allowPrivate bool
		wantErr      bool
	}{
		{"public https ok", "https://alice.example.com", false, false},
		{"public https with path ok", "https://alice.example.com/vibarr/", false, false},
		{"public http rejected without private", "http://alice.example.com", false, true},
		{"rfc1918 rejected without private", "https://192.168.1.50:9705", false, true},
		{"tailscale cgnat rejected without private", "http://100.80.12.4:9705", false, true},
		{"rfc1918 allowed with private", "http://192.168.1.50:9705", true, false},
		{"tailscale cgnat allowed with private", "http://100.80.12.4:9705", true, false},
		{"loopback ipv4 always blocked", "http://127.0.0.1:9705", true, true},
		{"loopback ipv6 always blocked", "http://[::1]:9705", true, true},
		{"localhost always blocked", "https://localhost:9705", true, true},
		{"aws metadata always blocked", "http://169.254.169.254", true, true},
		{"aws ipv6 imds always blocked", "http://[fd00:ec2::254]", true, true},
		{"alibaba imds always blocked", "http://100.100.100.200", true, true},
		{"nat64 wrapped metadata blocked", "http://[64:ff9b::169.254.169.254]", true, true},
		{"plaintext http to public ip rejected even with private mode", "http://8.8.8.8:9705", true, true},
		{"link local ipv6 always blocked", "http://[fe80::1]:9705", true, true},
		{"userinfo rejected", "https://user:pass@alice.example.com", true, true},
		{"query string rejected", "https://alice.example.com?x=1", true, true},
		{"fragment rejected", "https://alice.example.com#frag", true, true},
		{"control char rejected", "https://alice.example.com/\nfoo", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidatePeerURL(tc.raw, tc.allowPrivate)
			if tc.wantErr && err == nil {
				t.Fatalf("ValidatePeerURL(%q, %v) succeeded, want error", tc.raw, tc.allowPrivate)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidatePeerURL(%q, %v) failed: %v", tc.raw, tc.allowPrivate, err)
			}
		})
	}
}

func TestPassLifecycleRedeemAndVaultEncryption(t *testing.T) {
	ctx := context.Background()
	hostSvc, hostDB := openTestExchangeService(t)

	created, err := hostSvc.CreatePass(ctx, CreatePassInput{
		Label:        "For Bob",
		ServerName:   "Alice Cinema",
		ServerURL:    "https://alice.example.com",
		MaxStreams:   3,
		ExpiresHours: 24,
	})
	if err != nil {
		t.Fatalf("CreatePass: %v", err)
	}
	if !strings.HasPrefix(created.PassCode, PassPrefix) {
		t.Fatalf("unexpected pass code prefix: %q", created.PassCode)
	}
	// Whitespace/newlines from chat paste should still decode cleanly.
	decoded, err := DecodePass("  " + created.PassCode[:12] + "\n" + created.PassCode[12:] + "  ")
	if err != nil {
		t.Fatalf("DecodePass: %v", err)
	}
	if decoded.ServerName != "Alice Cinema" || decoded.URL != "https://alice.example.com" {
		t.Fatalf("decoded mismatch: %+v", decoded)
	}

	// Self-connect must be rejected.
	if _, err := hostSvc.RedeemPass(ctx, RedeemRequest{
		Token:    decoded.Token,
		PeerUUID: decoded.ServerID,
		PeerName: "Self",
	}); !errors.Is(err, ErrSelfConnect) {
		t.Fatalf("self redeem = %v, want ErrSelfConnect", err)
	}

	// First valid redemption succeeds with mutual offer stored encrypted at rest.
	returnTok := TokenPrefix + "bob_secret_return_token_1234567890"
	redeemed, err := hostSvc.RedeemPass(ctx, RedeemRequest{
		Token:           decoded.Token,
		PeerUUID:        "vbr-bob-uuid-0001",
		PeerName:        "Bob NAS",
		ProtocolVersion: ProtocolVersion,
		OfferMutual:     true,
		ReturnURL:       "https://bob.example.com",
		ReturnToken:     returnTok,
	})
	if err != nil {
		t.Fatalf("RedeemPass: %v", err)
	}
	if !strings.HasPrefix(redeemed.AccessToken, TokenPrefix) {
		t.Fatalf("unexpected access token: %q", redeemed.AccessToken)
	}

	// Second redemption of the same single-use pass must fail.
	if _, err := hostSvc.RedeemPass(ctx, RedeemRequest{
		Token:    decoded.Token,
		PeerUUID: "vbr-charlie-uuid-0002",
		PeerName: "Charlie",
	}); !errors.Is(err, ErrPassUsed) {
		t.Fatalf("second redeem = %v, want ErrPassUsed", err)
	}

	// Verify pending_mutual_token is sealed by the vault (never plaintext in SQLite).
	var storedMutualTok string
	if err := hostDB.Main.QueryRowContext(ctx, "SELECT pending_mutual_token FROM exchange_peers WHERE peer_uuid = 'vbr-bob-uuid-0001'").Scan(&storedMutualTok); err != nil {
		t.Fatalf("query pending_mutual_token: %v", err)
	}
	if strings.Contains(storedMutualTok, "bob_secret_return_token") || !strings.HasPrefix(storedMutualTok, "v1:") {
		t.Fatalf("pending_mutual_token was not vault-sealed: %q", storedMutualTok)
	}

	// AuthenticatePeer succeeds with issued token and rejects garbage.
	peer, err := hostSvc.AuthenticatePeer(ctx, redeemed.AccessToken)
	if err != nil {
		t.Fatalf("AuthenticatePeer valid: %v", err)
	}
	if peer.Name != "Bob NAS" || peer.MutualStatus != "offered" || !peer.CanServePeer {
		t.Fatalf("unexpected authenticated peer: %+v", peer)
	}
	if _, err := hostSvc.AuthenticatePeer(ctx, redeemed.AccessToken+"x"); !errors.Is(err, ErrPeerUnauthorized) {
		t.Fatalf("AuthenticatePeer tampered = %v, want ErrPeerUnauthorized", err)
	}

	// Opaque ItemIDs are deterministic and never expose raw paths.
	id1, err := hostSvc.ItemIDForRelPath(ctx, "Movies/Inception (2010)/Inception.mkv")
	if err != nil {
		t.Fatalf("ItemIDForRelPath: %v", err)
	}
	id2, _ := hostSvc.ItemIDForRelPath(ctx, "/Movies\\Inception (2010)/Inception.mkv")
	if id1 != id2 || len(id1) != 32 || strings.Contains(strings.ToLower(id1), "inception") {
		t.Fatalf("unexpected item IDs: %q vs %q", id1, id2)
	}

	// Concurrency limiter enforces max_streams cleanly.
	rel1, ok1 := hostSvc.AcquirePeerStreamSlot(peer.ID, 2)
	rel2, ok2 := hostSvc.AcquirePeerStreamSlot(peer.ID, 2)
	_, ok3 := hostSvc.AcquirePeerStreamSlot(peer.ID, 2)
	if !ok1 || !ok2 || ok3 {
		t.Fatalf("stream slot caps unexpected: %v %v %v", ok1, ok2, ok3)
	}
	rel1()
	rel3, ok4 := hostSvc.AcquirePeerStreamSlot(peer.ID, 2)
	if !ok4 {
		t.Fatalf("expected slot freed after release")
	}
	rel2()
	rel3()
}
