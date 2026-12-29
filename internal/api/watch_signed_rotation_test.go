package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/connect"
)

func TestWatchSignedURLInvalidatedOnDeviceTokenRotation(t *testing.T) {
	ctx := context.Background()
	h := newExchangeHarness(t, "rot_owner", "RotSecret123!")

	movieDir := filepath.Join(h.mediaDir, "Movies", "Dune (2021)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(movieDir, "Dune (2021).mp4"), []byte("FAKE_MP4_DUNE_STREAM_BYTES"), 0o644); err != nil {
		t.Fatal(err)
	}

	var ownerID int64
	if err := h.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE role = 'owner' LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	cSvc := connect.NewService(h.dbm)
	qr, err := cSvc.CreateQRPairPass(ctx, ownerID, "srv-1", "Home", h.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	redeemed, err := cSvc.RedeemQRPairPass(ctx, qr.Code, "iPhone", "ios", "1.0", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	// Fetch catalog to discover item ID.
	catReq, _ := http.NewRequest(http.MethodGet, h.ts.URL+"/api/v1/watch/v1/catalog", nil)
	catReq.Header.Set("Authorization", "Bearer "+redeemed.DeviceToken)
	catResp, err := http.DefaultClient.Do(catReq)
	if err != nil || catResp.StatusCode != http.StatusOK {
		t.Fatalf("catalog failed: %v %v", err, catResp)
	}
	var cat struct {
		Items []struct {
			ItemID string `json:"item_id"`
		} `json:"items"`
	}
	_ = json.NewDecoder(catResp.Body).Decode(&cat)
	catResp.Body.Close()
	if len(cat.Items) == 0 {
		t.Fatalf("expected at least 1 catalog item")
	}
	itemID := cat.Items[0].ItemID

	// Mint a signed playback link bound to the device's current token generation.
	body, _ := json.Marshal(map[string]any{"item": itemID, "kind": "stream"})
	signReq, _ := http.NewRequest(http.MethodPost, h.ts.URL+"/api/v1/watch/v1/signed-url", bytes.NewReader(body))
	signReq.Header.Set("Authorization", "Bearer "+redeemed.DeviceToken)
	signReq.Header.Set("Content-Type", "application/json")
	signResp, err := http.DefaultClient.Do(signReq)
	if err != nil || signResp.StatusCode != http.StatusOK {
		t.Fatalf("signed-url failed: %v %v", err, signResp)
	}
	var signed struct {
		URL string `json:"url"`
	}
	_ = json.NewDecoder(signResp.Body).Decode(&signed)
	signResp.Body.Close()
	if signed.URL == "" {
		t.Fatalf("missing signed URL")
	}

	// Before rotation: signed URL streams cleanly (200 OK).
	preResp, err := http.Get(h.ts.URL + signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	preResp.Body.Close()
	if preResp.StatusCode != http.StatusOK {
		t.Fatalf("signed URL before rotation = %d, want 200", preResp.StatusCode)
	}

	// Rotate the device token: previously minted signed URL must fail with 401 immediately!
	if _, err := cSvc.RotateDeviceToken(ctx, redeemed.Device.ID, ownerID); err != nil {
		t.Fatalf("RotateDeviceToken: %v", err)
	}
	postResp, err := http.Get(h.ts.URL + signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed URL after token rotation = %d, want 401", postResp.StatusCode)
	}
}
