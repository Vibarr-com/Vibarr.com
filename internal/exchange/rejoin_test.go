package exchange

import (
	"context"
	"testing"
)

func TestNewPassWorksAfterATwoWayLinkIsDisconnected(t *testing.T) {
	ctx := context.Background()
	host, srv := passHost(t, nil)
	guest, _ := openTestExchangeService(t)
	guest.SetAllowLoopbackForTests(true)
	in := ConnectInput{PassCode: passFor(t, host, srv.URL), AllowPrivateNet: true}
	joined, err := guest.ConnectWithPass(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// The host approved the guest's offer, so its link also holds the guest's address and token.
	if _, err := host.db.Main.Exec(`UPDATE exchange_peers SET direction = 'bidirectional', mutual_status = 'active',
		base_url = ?, allow_private_net = 1, remote_allow_downloads = 1, outbound_token = ?`,
		srv.URL, host.db.EncryptSecret(aadOutboundToken, TokenPrefix+"guest_token")); err != nil {
		t.Fatal(err)
	}

	if err := guest.DeletePeer(ctx, joined.ID); err != nil {
		t.Fatal(err)
	}
	if n := peerRows(t, host, "inbound_token_hash = '' AND last_status = 'revoked'"); n != 1 {
		t.Fatalf("host lists %d revoked links, want 1", n)
	}

	in.PassCode = passFor(t, host, srv.URL)
	if _, err := guest.ConnectWithPass(ctx, in); err != nil {
		t.Fatalf("new pass after disconnecting: %v", err)
	}
	if n := peerRows(t, host, "inbound_token_hash != '' AND outbound_token = '' AND base_url = '' AND direction = 'inbound'"); n != 1 {
		t.Fatalf("host has %d fresh links, want 1", n)
	}
}
