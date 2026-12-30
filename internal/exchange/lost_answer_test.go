package exchange

import (
	"context"
	"errors"
	"testing"
)

func TestNewPassWorksAfterTheFirstAnswerWasLost(t *testing.T) {
	ctx := context.Background()
	host, _ := openTestExchangeService(t)
	redeem := func() (RedeemResponse, error) {
		t.Helper()
		p, err := DecodePass(passFor(t, host, "https://alice.example.com"))
		if err != nil {
			t.Fatal(err)
		}
		return host.RedeemPass(ctx, RedeemRequest{Token: p.Token, PeerUUID: "vbr-bob-uuid-0001", PeerName: "Bob"})
	}

	lost, err := redeem()
	if err != nil {
		t.Fatal(err)
	}
	second, err := redeem()
	if err != nil {
		t.Fatalf("new pass after a lost answer: %v", err)
	}
	if _, err := host.AuthenticatePeer(ctx, lost.AccessToken); !errors.Is(err, ErrPeerUnauthorized) {
		t.Fatalf("replaced token still accepted: %v", err)
	}

	// Once the link has been used, another pass must not take it over.
	if _, err := host.AuthenticatePeer(ctx, second.AccessToken); err != nil {
		t.Fatal(err)
	}
	if _, err := redeem(); !errors.Is(err, ErrPeerAlreadyExists) {
		t.Fatalf("pass over a link in use = %v, want ErrPeerAlreadyExists", err)
	}
	if _, err := host.AuthenticatePeer(ctx, second.AccessToken); err != nil {
		t.Fatalf("link in use stopped working: %v", err)
	}
	if n := peerRows(t, host, "1=1"); n != 1 {
		t.Fatalf("host has %d links, want 1", n)
	}
}

func TestNewPassDoesNotResumeAPausedLink(t *testing.T) {
	ctx := context.Background()
	host, _ := openTestExchangeService(t)
	for i, want := range []error{nil, ErrPeerAlreadyExists} {
		p, err := DecodePass(passFor(t, host, "https://alice.example.com"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := host.RedeemPass(ctx, RedeemRequest{Token: p.Token, PeerUUID: "vbr-bob-uuid-0001", PeerName: "Bob"}); !errors.Is(err, want) {
			t.Fatalf("redeem %d = %v, want %v", i, err, want)
		}
		peers, err := host.ListPeers(ctx)
		if err != nil || len(peers) != 1 {
			t.Fatalf("peers %v, err %v", peers, err)
		}
		paused := true
		if _, err := host.UpdatePeer(ctx, peers[0].ID, UpdatePeerInput{SharePaused: &paused}); err != nil {
			t.Fatal(err)
		}
	}
}
