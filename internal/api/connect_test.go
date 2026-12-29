package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppleConnectQRQuickCodeAndWatchV1Isolation(t *testing.T) {
	srv := newExchangeHarness(t, "owner1", "OwnerPass123!")

	movieDir := filepath.Join(srv.mediaDir, "Movies", "Dune (2021)")
	_ = os.MkdirAll(movieDir, 0o755)
	movieBytes := []byte("APPLE_MP4_STREAM_PAYLOAD_0123456789ABCDEF")
	_ = os.WriteFile(filepath.Join(movieDir, "Dune (2021).mp4"), movieBytes, 0o644)
	_ = os.WriteFile(filepath.Join(movieDir, "Dune (2021).en.srt"), []byte("1\n00:00:02,000 --> 00:00:05,000\nFear is the mind-killer.\n"), 0o644)

	// 1. Discovery endpoint is public and returns zero secrets.
	resp, raw := srv.doJSON(t, nil, http.MethodGet, "/api/v1/connect/v1/discover", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"app":"Vibarr"`) {
		t.Fatalf("discover = %d %s", resp.StatusCode, string(raw))
	}

	// 2. iPhone QR Pairing flow.
	resp, raw = srv.doJSON(t, srv.ownerCookie, http.MethodPost, "/api/v1/connect/qr", map[string]any{
		"server_url": srv.ts.URL,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create QR = %d %s", resp.StatusCode, string(raw))
	}
	var qr struct {
		Payload string `json:"payload"`
	}
	_ = json.Unmarshal(raw, &qr)

	resp, raw = srv.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{
		"code":        qr.Payload,
		"device_name": "Living Room iPad",
		"platform":    "ipados",
		"app_version": "1.0.0",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redeem QR = %d %s", resp.StatusCode, string(raw))
	}
	var qrRedeem struct {
		DeviceToken string `json:"device_token"`
		Device      struct {
			ID int64 `json:"id"`
		} `json:"device"`
	}
	_ = json.Unmarshal(raw, &qrRedeem)
	if !strings.HasPrefix(qrRedeem.DeviceToken, "vbr_dev_") {
		t.Fatalf("unexpected device token: %q", qrRedeem.DeviceToken)
	}

	// 3. Apple TV 6-character Quick Connect flow.
	resp, raw = srv.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/quick-code", map[string]any{
		"device_name": "Family Room Apple TV",
		"platform":    "tvos",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start quick-code = %d %s", resp.StatusCode, string(raw))
	}
	var qc struct {
		DisplayCode string `json:"display_code"`
		PollSecret  string `json:"poll_secret"`
	}
	_ = json.Unmarshal(raw, &qc)

	// Approve on browser as owner.
	resp, raw = srv.doJSON(t, srv.ownerCookie, http.MethodPost, "/api/v1/connect/quick-code/approve", map[string]any{
		"code": qc.DisplayCode,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve quick-code = %d %s", resp.StatusCode, string(raw))
	}
	var approvedDev struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(raw, &approvedDev)

	// Apple TV polls and claims its scoped Watch token once.
	resp, raw = srv.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/quick-code/poll", map[string]any{
		"poll_secret": qc.PollSecret,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll quick-code = %d %s", resp.StatusCode, string(raw))
	}
	var polled struct {
		Status      string `json:"status"`
		DeviceToken string `json:"device_token"`
	}
	_ = json.Unmarshal(raw, &polled)
	if polled.Status != "approved" || !strings.HasPrefix(polled.DeviceToken, "vbr_dev_") {
		t.Fatalf("unexpected poll result: %s", string(raw))
	}

	// 4. Apple TV queries Watch API v1 catalog & streams with Range 206 + subtitles + progress.
	doDev := func(method, path string, body any, rangeHdr string) (*http.Response, []byte) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, srv.ts.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+polled.DeviceToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if rangeHdr != "" {
			req.Header.Set("Range", rangeHdr)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return r, b
	}

	resp, raw = doDev(http.MethodGet, "/api/v1/watch/v1/catalog", nil, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Dune") {
		t.Fatalf("watch v1 catalog = %d %s", resp.StatusCode, string(raw))
	}
	var cat struct {
		Items []struct {
			ItemID          string `json:"item_id"`
			ProgressKey     string `json:"progress_key"`
			AppleDirectPlay bool   `json:"apple_direct_play"`
			StreamURL       string `json:"stream_url"`
		} `json:"items"`
	}
	_ = json.Unmarshal(raw, &cat)
	if len(cat.Items) != 1 || !cat.Items[0].AppleDirectPlay {
		t.Fatalf("unexpected catalog items: %+v", cat.Items)
	}

	resp, chunk := doDev(http.MethodGet, cat.Items[0].StreamURL, nil, "bytes=0-11")
	if resp.StatusCode != http.StatusPartialContent || string(chunk) != string(movieBytes[:12]) {
		t.Fatalf("watch v1 stream range = %d %q", resp.StatusCode, string(chunk))
	}

	resp, subRaw := doDev(http.MethodGet, "/api/v1/watch/v1/subtitle?item="+cat.Items[0].ItemID+"&sub=0", nil, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(subRaw), "Fear is the mind-killer") {
		t.Fatalf("watch v1 subtitle = %d %q", resp.StatusCode, string(subRaw))
	}

	resp, _ = doDev(http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{
		"progress_key": cat.Items[0].ProgressKey, "position_s": 300, "duration_s": 7200,
	}, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("watch v1 progress = %d", resp.StatusCode)
	}

	// 5. Watch-Only Device Token MUST be rejected on admin/download/settings/exchange endpoints!
	for _, blocked := range []string{"/api/v1/settings", "/api/v1/users", "/api/v1/downloads", "/api/v1/exchange/peers"} {
		resp, _ = doDev(http.MethodGet, blocked, nil, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("watch device token on %s = %d, want 401", blocked, resp.StatusCode)
		}
	}

	// 6. Remote Sign-Out immediately invalidates the Apple TV token.
	resp, _ = srv.doJSON(t, srv.ownerCookie, http.MethodDelete, fmt.Sprintf("/api/v1/connect/devices/%d", approvedDev.ID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke device = %d", resp.StatusCode)
	}
	resp, _ = doDev(http.MethodGet, "/api/v1/watch/v1/info", nil, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked Apple TV still authorized: %d", resp.StatusCode)
	}
}
