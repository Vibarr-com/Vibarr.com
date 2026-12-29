package exchange

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// passHost serves the redeem and disconnect calls of another server from a real service.
func passHost(t *testing.T, afterRedeem func()) (*Service, *httptest.Server) {
	t.Helper()
	host, _ := openTestExchangeService(t)
	host.SetAllowLoopbackForTests(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/exchange/v1/redeem":
			var req RedeemRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			resp, err := host.RedeemPass(r.Context(), req)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			if afterRedeem != nil {
				afterRedeem()
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/api/v1/exchange/v1/disconnect":
			peer, err := host.AuthenticatePeer(r.Context(), r.Header.Get("X-Vibarr-Peer-Token"))
			if err != nil {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if err := host.MarkInboundDisconnected(r.Context(), peer.ID); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"disconnected": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return host, srv
}

func passFor(t *testing.T, host *Service, url string) string {
	t.Helper()
	created, err := host.CreatePass(context.Background(), CreatePassInput{Label: "For Bob", ServerName: "Alice", ServerURL: "https://alice.example.com", ExpiresHours: 24})
	if err != nil {
		t.Fatal(err)
	}
	p, err := DecodePass(created.PassCode)
	if err != nil {
		t.Fatal(err)
	}
	p.URL = url
	code, err := EncodePass(p)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func peerRows(t *testing.T, s *Service, where string) int {
	t.Helper()
	var n int
	if err := s.db.ReadMain().QueryRow(`SELECT COUNT(*) FROM exchange_peers WHERE ` + where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestConnectWithPassReleasesTheOtherServerWhenTheLocalSaveFails(t *testing.T) {
	host, srv := passHost(t, nil)
	guest, _ := openTestExchangeService(t)
	guest.SetAllowLoopbackForTests(true)
	ctx := context.Background()
	if _, err := guest.GetOrCreateIdentity(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := guest.db.Main.Exec(`CREATE TRIGGER fail_peer_save BEFORE INSERT ON exchange_peers BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := guest.ConnectWithPass(ctx, ConnectInput{PassCode: passFor(t, host, srv.URL), AllowPrivateNet: true})
	if err == nil {
		t.Fatal("expected the connect to fail when the link cannot be saved")
	}
	if !strings.Contains(err.Error(), "new pass") {
		t.Fatalf("the error does not tell the owner to get a new pass: %v", err)
	}
	if live := peerRows(t, host, "inbound_token_hash != ''"); live != 0 {
		t.Fatalf("the other server still holds %d live link(s) for a connection that was never saved here", live)
	}

	if _, err := guest.db.Main.Exec(`DROP TRIGGER fail_peer_save`); err != nil {
		t.Fatal(err)
	}
	if _, err := guest.ConnectWithPass(ctx, ConnectInput{PassCode: passFor(t, host, srv.URL), AllowPrivateNet: true}); err != nil {
		t.Fatalf("a new pass must connect after the failed attempt: %v", err)
	}
	if peerRows(t, guest, "1 = 1") != 1 || peerRows(t, host, "inbound_token_hash != ''") != 1 {
		t.Fatal("after the retry each side should hold exactly one link")
	}
}

func TestConnectWithPassFinishesAfterTheRequestEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The owner's request ends while the other server is answering.
	host, srv := passHost(t, cancel)
	guest, _ := openTestExchangeService(t)
	guest.SetAllowLoopbackForTests(true)
	_, err := guest.ConnectWithPass(ctx, ConnectInput{PassCode: passFor(t, host, srv.URL), AllowPrivateNet: true})
	hostLive, guestRows := peerRows(t, host, "inbound_token_hash != ''"), peerRows(t, guest, "1 = 1")
	if hostLive != guestRows {
		t.Fatalf("the other server holds %d link(s) for us and we hold %d (connect err = %v)", hostLive, guestRows, err)
	}
	if err != nil || guestRows != 1 {
		t.Fatalf("connect err = %v, saved links = %d, want the connection finished and saved", err, guestRows)
	}
}
