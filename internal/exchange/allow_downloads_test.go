package exchange

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAllowDownloadsPassRedeemUpdateAndCancel(t *testing.T) {
	ctx := context.Background()
	hostSvc, _ := openTestExchangeService(t)

	// Default pass must fail-closed with allow_downloads = false.
	defaultPass, err := hostSvc.CreatePass(ctx, CreatePassInput{
		Label:      "Stream Only",
		ServerName: "Host",
		ServerURL:  "https://host.example.com",
	})
	if err != nil {
		t.Fatalf("CreatePass default: %v", err)
	}
	if defaultPass.Pass.AllowDownloads {
		t.Fatal("default pass should have AllowDownloads=false")
	}
	decodedDefault, err := DecodePass(defaultPass.PassCode)
	if err != nil || decodedDefault.AllowDownloads {
		t.Fatalf("DecodePass default: allow_downloads=%v err=%v", decodedDefault.AllowDownloads, err)
	}

	// Pass with allow_downloads = true persists and carries through redeem.
	dlPass, err := hostSvc.CreatePass(ctx, CreatePassInput{
		Label:          "With Downloads",
		ServerName:     "Host",
		ServerURL:      "https://host.example.com",
		AllowDownloads: true,
	})
	if err != nil {
		t.Fatalf("CreatePass allow_downloads: %v", err)
	}
	if !dlPass.Pass.AllowDownloads {
		t.Fatal("expected AllowDownloads=true on created pass")
	}
	decodedDL, err := DecodePass(dlPass.PassCode)
	if err != nil || !decodedDL.AllowDownloads {
		t.Fatalf("DecodePass allow_downloads: %v err=%v", decodedDL.AllowDownloads, err)
	}

	passes, err := hostSvc.ListPasses(ctx)
	if err != nil || len(passes) != 2 {
		t.Fatalf("ListPasses: len=%d err=%v", len(passes), err)
	}
	if !passes[0].AllowDownloads || passes[1].AllowDownloads {
		t.Fatalf("unexpected AllowDownloads in ListPasses: newest=%v oldest=%v", passes[0].AllowDownloads, passes[1].AllowDownloads)
	}

	redeemResp, err := hostSvc.RedeemPass(ctx, RedeemRequest{
		Token:           decodedDL.Token,
		PeerUUID:        "vbr-peer-0001",
		PeerName:        "Peer One",
		ProtocolVersion: ProtocolVersion,
	})
	if err != nil {
		t.Fatalf("RedeemPass: %v", err)
	}
	if !redeemResp.AllowDownloads {
		t.Fatal("expected RedeemResponse.AllowDownloads=true")
	}

	peer, err := hostSvc.AuthenticatePeer(ctx, redeemResp.AccessToken)
	if err != nil {
		t.Fatalf("AuthenticatePeer: %v", err)
	}
	if !peer.AllowDownloads {
		t.Fatal("expected authenticated peer AllowDownloads=true")
	}

	// Active stream context must be cancelled immediately when allow_downloads is revoked.
	streamCtx, release, ok := hostSvc.AcquirePeerStream(ctx, peer.ID, peer.MaxStreams)
	if !ok {
		t.Fatal("AcquirePeerStream failed")
	}
	defer release()

	disable := false
	updated, err := hostSvc.UpdatePeer(ctx, peer.ID, UpdatePeerInput{AllowDownloads: &disable})
	if err != nil {
		t.Fatalf("UpdatePeer: %v", err)
	}
	if updated.AllowDownloads {
		t.Fatal("expected updated peer AllowDownloads=false")
	}
	if streamCtx.Err() == nil {
		t.Fatal("expected active peer stream context to be cancelled when allow_downloads is disabled")
	}
}

func TestRemoteAllowDownloadsSyncAndOpenPeerDownload(t *testing.T) {
	ctx := context.Background()
	hostSvc, _ := openTestExchangeService(t)
	hostSvc.SetAllowLoopbackForTests(true)
	clientSvc, _ := openTestExchangeService(t)
	clientSvc.SetAllowLoopbackForTests(true)

	var remoteAllow atomic.Bool
	remoteAllow.Store(true)
	var expectedToken atomic.Value

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/exchange/v1/redeem":
			var req RedeemRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			resp, err := hostSvc.RedeemPass(r.Context(), req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			expectedToken.Store(resp.AccessToken)
			_ = json.NewEncoder(w).Encode(resp)
		case "/api/v1/exchange/v1/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"server_name":     "Host",
				"version":         "1.0.0",
				"allow_downloads": remoteAllow.Load(),
			})
		case "/api/v1/exchange/v1/catalog":
			_ = json.NewEncoder(w).Encode(RemoteCatalog{
				ServerID:        "host",
				ServerName:      "Host",
				ProtocolVersion: ProtocolVersion,
				ShareMovies:     true,
				AllowDownloads:  remoteAllow.Load(),
				MoviesCount:     1,
				Items:           []RemoteItem{},
			})
		case "/api/v1/exchange/v1/download":
			if tok, _ := expectedToken.Load().(string); r.Header.Get("X-Vibarr-Peer-Token") != tok {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if !remoteAllow.Load() {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("video-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	created, err := hostSvc.CreatePass(ctx, CreatePassInput{
		Label:          "For Client",
		ServerName:     "Host",
		ServerURL:      ts.URL,
		AllowDownloads: true,
	})
	if err != nil {
		t.Fatalf("CreatePass: %v", err)
	}

	peer, err := clientSvc.ConnectWithPass(ctx, ConnectInput{
		PassCode:        created.PassCode,
		AllowPrivateNet: true,
	})
	if err != nil {
		t.Fatalf("ConnectWithPass: %v", err)
	}
	if !peer.RemoteAllowDownloads {
		t.Fatal("expected RemoteAllowDownloads=true after redeem")
	}

	// OpenPeerDownload succeeds with valid 32-hex item ID and rejects invalid item IDs.
	if _, err := clientSvc.OpenPeerDownload(ctx, peer.ID, "../bad"); err != ErrInvalidItem {
		t.Fatalf("expected ErrInvalidItem, got %v", err)
	}
	itemID := "0123456789abcdef0123456789abcdef"
	resp, err := clientSvc.OpenPeerDownload(ctx, peer.ID, itemID)
	if err != nil {
		t.Fatalf("OpenPeerDownload: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "video-bytes" {
		t.Fatalf("OpenPeerDownload got status=%d body=%q", resp.StatusCode, string(body))
	}

	// When remote disables downloads, PingPeer updates RemoteAllowDownloads to false.
	remoteAllow.Store(false)
	pingRes, err := clientSvc.PingPeer(ctx, peer.ID)
	if err != nil {
		t.Fatalf("PingPeer: %v", err)
	}
	if pingRes.AllowDownloads {
		t.Fatal("expected PingResult.AllowDownloads=false")
	}
	pAfterPing, err := clientSvc.GetPeer(ctx, peer.ID)
	if err != nil {
		t.Fatalf("GetPeer: %v", err)
	}
	if pAfterPing.RemoteAllowDownloads {
		t.Fatal("expected RemoteAllowDownloads=false after ping")
	}

	// When remote re-enables downloads, FetchPeerCatalog updates RemoteAllowDownloads back to true.
	remoteAllow.Store(true)
	cat, err := clientSvc.FetchPeerCatalog(ctx, peer.ID, true)
	if err != nil {
		t.Fatalf("FetchPeerCatalog: %v", err)
	}
	if !cat.AllowDownloads {
		t.Fatal("expected RemoteCatalog.AllowDownloads=true")
	}
	pAfterCat, err := clientSvc.GetPeer(ctx, peer.ID)
	if err != nil {
		t.Fatalf("GetPeer: %v", err)
	}
	if !pAfterCat.RemoteAllowDownloads {
		t.Fatal("expected RemoteAllowDownloads=true after catalog fetch")
	}
}
