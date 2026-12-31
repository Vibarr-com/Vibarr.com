package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type pairedDevice struct {
	h     *exchangeHarness
	token string
	id    int64
}

func (d *pairedDevice) do(t *testing.T, method, path string, body any, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, d.h.ts.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if d.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func anonGet(t *testing.T, h *exchangeHarness, path string, hdr map[string]string) (*http.Response, []byte) {
	d := &pairedDevice{h: h}
	return d.do(t, http.MethodGet, path, nil, hdr)
}

func errorCode(t *testing.T, raw []byte) string {
	t.Helper()
	var e struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("error body is not JSON: %s", raw)
	}
	if e.Detail == "" {
		t.Fatalf("error body without detail: %s", raw)
	}
	return e.Code
}

func newQR(t *testing.T, h *exchangeHarness) string {
	t.Helper()
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/connect/qr", map[string]any{"server_url": h.ts.URL})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create QR = %d %s", resp.StatusCode, raw)
	}
	var qr struct {
		Payload string `json:"payload"`
	}
	_ = json.Unmarshal(raw, &qr)
	return qr.Payload
}

func pairDevice(t *testing.T, h *exchangeHarness) *pairedDevice {
	t.Helper()
	resp, raw := h.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{
		"code": newQR(t, h), "device_name": "Test Phone", "platform": "ios", "app_version": "1.0",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redeem = %d %s", resp.StatusCode, raw)
	}
	var out struct {
		DeviceToken string `json:"device_token"`
		Device      struct {
			ID int64 `json:"id"`
		} `json:"device"`
	}
	_ = json.Unmarshal(raw, &out)
	return &pairedDevice{h: h, token: out.DeviceToken, id: out.Device.ID}
}

type catalogItem struct {
	ItemID      string `json:"item_id"`
	ProgressKey string `json:"progress_key"`
	StreamURL   string `json:"stream_url"`
}

func seedWatchMovie(t *testing.T, h *exchangeHarness, name string, payload []byte) {
	t.Helper()
	dir := filepath.Join(h.mediaDir, "Movies", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".mp4"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".en.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHello there.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func catalogItems(t *testing.T, d *pairedDevice) []catalogItem {
	t.Helper()
	resp, raw := d.do(t, http.MethodGet, "/api/v1/watch/v1/catalog", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog = %d %s", resp.StatusCode, raw)
	}
	var cat struct {
		Items []catalogItem `json:"items"`
	}
	_ = json.Unmarshal(raw, &cat)
	return cat.Items
}

func countEvents(t *testing.T, h *exchangeHarness, typ string) int {
	t.Helper()
	var n int
	if err := h.dbm.Activity.QueryRow("SELECT COUNT(*) FROM events WHERE type = ?", typ).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestConnectV1ErrorCodesAreMachineReadable(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")

	resp, raw := h.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{"code": "vbrp_not-a-real-code"})
	if resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "pair_code_invalid" {
		t.Fatalf("unknown code = %d %s", resp.StatusCode, raw)
	}

	qr := newQR(t, h)
	if _, err := h.dbm.Main.Exec("UPDATE watch_pair_codes SET expires_at = '2000-01-01T00:00:00Z' WHERE mode = 'qr'"); err != nil {
		t.Fatal(err)
	}
	resp, raw = h.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{"code": qr})
	if resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "pair_code_expired" {
		t.Fatalf("expired code = %d %s", resp.StatusCode, raw)
	}

	qr = newQR(t, h)
	resp, _ = h.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{"code": qr})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first redeem = %d", resp.StatusCode)
	}
	resp, raw = h.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{"code": qr})
	if resp.StatusCode != http.StatusGone || errorCode(t, raw) != "pair_code_claimed" {
		t.Fatalf("reused code = %d %s", resp.StatusCode, raw)
	}

	resp, raw = h.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/quick-code/poll", map[string]any{"poll_secret": "vbrq_unknown"})
	if resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "pair_code_invalid" {
		t.Fatalf("unknown poll secret = %d %s", resp.StatusCode, raw)
	}

	resp, raw = anonGet(t, h, "/api/v1/watch/v1/catalog", nil)
	if resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "device_token_required" {
		t.Fatalf("no token = %d %s", resp.StatusCode, raw)
	}
	resp, raw = anonGet(t, h, "/api/v1/watch/v1/catalog", map[string]string{"Authorization": "Bearer vbr_dev_forged"})
	if resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "device_unauthorized" {
		t.Fatalf("forged token = %d %s", resp.StatusCode, raw)
	}
	if !strings.Contains(resp.Header.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("missing WWW-Authenticate on 401: %v", resp.Header)
	}

	dev := pairDevice(t, h)
	resp, raw = dev.do(t, http.MethodGet, "/api/v1/watch/v1/stream?item=does-not-exist", nil, nil)
	if resp.StatusCode != http.StatusNotFound || errorCode(t, raw) != "item_not_found" {
		t.Fatalf("missing item = %d %s", resp.StatusCode, raw)
	}
	resp, raw = dev.do(t, http.MethodGet, "/api/v1/watch/v1/stream", nil, nil)
	if resp.StatusCode != http.StatusBadRequest || errorCode(t, raw) != "invalid_request" {
		t.Fatalf("no item = %d %s", resp.StatusCode, raw)
	}
	resp, raw = dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{"progress_key": "../../etc/passwd", "position_s": 1}, nil)
	if resp.StatusCode < 400 || errorCode(t, raw) == "" {
		t.Fatalf("escaping progress key = %d %s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), h.mediaDir) {
		t.Fatalf("device error leaks an internal path: %s", raw)
	}
}

func TestConnectQRRejectsUnsafeServerURL(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	for _, bad := range []string{"javascript:alert(1)", "https://user:pw@evil.example", "ftp://host", "https://host/#x"} {
		resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/connect/qr", map[string]any{"server_url": bad})
		if resp.StatusCode != http.StatusBadRequest || errorCode(t, raw) != "server_url_invalid" {
			t.Fatalf("server_url %q = %d %s", bad, resp.StatusCode, raw)
		}
	}
}

func TestConnectDeviceLogoutRotateAndAuditEvents(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	dev := pairDevice(t, h)
	if n := countEvents(t, h, "device.paired"); n != 1 {
		t.Fatalf("device.paired events = %d, want 1", n)
	}

	resp, raw := dev.do(t, http.MethodPost, "/api/v1/connect/v1/token/rotate", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate = %d %s", resp.StatusCode, raw)
	}
	var rotated struct {
		DeviceToken string `json:"device_token"`
		Device      struct {
			ID int64 `json:"id"`
		} `json:"device"`
	}
	_ = json.Unmarshal(raw, &rotated)
	if rotated.DeviceToken == "" || rotated.DeviceToken == dev.token || rotated.Device.ID != dev.id {
		t.Fatalf("rotate response = %s", raw)
	}
	old := &pairedDevice{h: h, token: dev.token}
	if resp, raw := old.do(t, http.MethodGet, "/api/v1/watch/v1/info", nil, nil); resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "device_unauthorized" {
		t.Fatalf("old token after rotate = %d %s", resp.StatusCode, raw)
	}
	dev.token = rotated.DeviceToken
	if resp, _ := dev.do(t, http.MethodGet, "/api/v1/watch/v1/info", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("new token after rotate = %d", resp.StatusCode)
	}
	if n := countEvents(t, h, "device.token_rotated"); n != 1 {
		t.Fatalf("device.token_rotated events = %d", n)
	}

	if resp, raw := dev.do(t, http.MethodPost, "/api/v1/connect/v1/logout", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("logout = %d %s", resp.StatusCode, raw)
	}
	if resp, _ := dev.do(t, http.MethodGet, "/api/v1/watch/v1/info", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token after logout = %d", resp.StatusCode)
	}
	if resp, _ := dev.do(t, http.MethodPost, "/api/v1/connect/v1/logout", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("second logout = %d", resp.StatusCode)
	}
	if n := countEvents(t, h, "device.revoked"); n != 1 {
		t.Fatalf("device.revoked events = %d", n)
	}

	// Browser-side revocation by the owner is audited too.
	other := pairDevice(t, h)
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodDelete, "/api/v1/connect/devices/"+jsonInt(other.id), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner revoke = %d", resp.StatusCode)
	}
	if n := countEvents(t, h, "device.revoked"); n != 2 {
		t.Fatalf("device.revoked events after owner revoke = %d", n)
	}
	var data string
	if err := h.dbm.Activity.QueryRow("SELECT data_json FROM events WHERE type = 'device.paired' LIMIT 1").Scan(&data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(data, "vbr_dev_") || strings.Contains(data, "127.0.0.1") {
		t.Fatalf("pairing event leaks a token or address: %s", data)
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestAirPlaySignedPlaybackURLs(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	payload := []byte("SIGNED_URL_PAYLOAD_0123456789")
	seedWatchMovie(t, h, "Arrival", payload)
	seedWatchMovie(t, h, "Contact", []byte("OTHER_MOVIE"))
	dev := pairDevice(t, h)
	items := catalogItems(t, dev)
	if len(items) != 2 {
		t.Fatalf("catalog items = %+v", items)
	}
	item, other := items[0], items[1]

	mint := func(body map[string]any) (int, string, []byte) {
		resp, raw := dev.do(t, http.MethodPost, "/api/v1/watch/v1/signed-url", body, nil)
		var out struct {
			URL       string `json:"url"`
			ExpiresAt string `json:"expires_at"`
		}
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out.URL, raw
	}

	status, streamURL, raw := mint(map[string]any{"item": item.ItemID, "kind": "stream"})
	if status != http.StatusOK || !strings.Contains(streamURL, "st=") {
		t.Fatalf("mint stream = %d %s", status, raw)
	}
	resp, body := anonGet(t, h, streamURL, map[string]string{"Range": "bytes=0-5"})
	if resp.StatusCode != http.StatusPartialContent || len(body) != 6 {
		t.Fatalf("signed stream = %d %q", resp.StatusCode, body)
	}

	// Bound to the item: the same signature for another item is refused.
	u, _ := url.Parse(streamURL)
	q := u.Query()
	q.Set("item", other.ItemID)
	u.RawQuery = q.Encode()
	if resp, raw := anonGet(t, h, u.String(), nil); resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "signature_invalid" {
		t.Fatalf("signature reused for another item = %d %s", resp.StatusCode, raw)
	}
	// Bound to the route: a stream link does not open subtitles.
	if resp, _ := anonGet(t, h, strings.Replace(streamURL, "/watch/v1/stream?", "/watch/v1/subtitle?sub=0&", 1), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stream signature on subtitle route = %d", resp.StatusCode)
	}
	// Tampered signature.
	tampered := streamURL[:len(streamURL)-3] + "AAA"
	if resp, _ := anonGet(t, h, tampered, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered signature = %d", resp.StatusCode)
	}
	// A playback link never authorizes other device routes.
	tok := q.Get("st")
	if resp, raw := anonGet(t, h, "/api/v1/watch/v1/catalog?st="+url.QueryEscape(tok), nil); resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "device_token_required" {
		t.Fatalf("signed token on catalog = %d %s", resp.StatusCode, raw)
	}

	status, subURL, raw := mint(map[string]any{"item": item.ItemID, "kind": "subtitle", "sub": 0})
	if status != http.StatusOK {
		t.Fatalf("mint subtitle = %d %s", status, raw)
	}
	if resp, body := anonGet(t, h, subURL, nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Hello there") {
		t.Fatalf("signed subtitle = %d %s", resp.StatusCode, body)
	}
	if status, _, raw := mint(map[string]any{"item": item.ItemID, "kind": "subtitle", "sub": 7}); status != http.StatusNotFound || errorCode(t, raw) != "subtitle_not_found" {
		t.Fatalf("mint missing subtitle = %d %s", status, raw)
	}
	if status, _, raw := mint(map[string]any{"item": "nope", "kind": "stream"}); status != http.StatusNotFound || errorCode(t, raw) != "item_not_found" {
		t.Fatalf("mint unknown item = %d %s", status, raw)
	}
	if status, _, raw := mint(map[string]any{"item": item.ItemID, "kind": "admin"}); status != http.StatusBadRequest || errorCode(t, raw) != "invalid_request" {
		t.Fatalf("mint bad kind = %d %s", status, raw)
	}

	// A link cannot mint further links.
	signedMint := &pairedDevice{h: h}
	if resp, _ := signedMint.do(t, http.MethodPost, "/api/v1/watch/v1/signed-url?st="+url.QueryEscape(tok), map[string]any{"item": item.ItemID}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed token minting links = %d", resp.StatusCode)
	}

	// Revocation is re-checked on every request.
	if resp, _ := dev.do(t, http.MethodPost, "/api/v1/connect/v1/logout", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("logout = %d", resp.StatusCode)
	}
	if resp, raw := anonGet(t, h, streamURL, nil); resp.StatusCode != http.StatusUnauthorized || errorCode(t, raw) != "device_unauthorized" {
		t.Fatalf("signed stream after revoke = %d %s", resp.StatusCode, raw)
	}
}

func TestWatchProgressRejectsStaleClientTimestamps(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	seedWatchMovie(t, h, "Heat", []byte("HEAT"))
	dev := pairDevice(t, h)
	items := catalogItems(t, dev)
	if len(items) != 1 {
		t.Fatalf("catalog = %+v", items)
	}
	key := items[0].ProgressKey
	now := time.Now().UTC()

	resp, raw := dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{
		"progress_key": key, "position_s": 3000, "duration_s": 7200, "client_ts": now.Format(time.RFC3339Nano),
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fresh save = %d %s", resp.StatusCode, raw)
	}

	// An offline device replays an older position (finished an hour ago) with its old timestamp.
	resp, raw = dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{
		"progress_key": key, "position_s": 7100, "duration_s": 7200, "client_ts": now.Add(-time.Hour).Unix(),
	}, nil)
	if resp.StatusCode != http.StatusConflict || errorCode(t, raw) != "progress_stale" {
		t.Fatalf("stale save = %d %s", resp.StatusCode, raw)
	}
	var stale struct {
		Progress struct {
			PositionS float64 `json:"position_s"`
		} `json:"progress"`
	}
	_ = json.Unmarshal(raw, &stale)
	if stale.Progress.PositionS != 3000 {
		t.Fatalf("stale response must carry the stored position, got %s", raw)
	}
	var pos float64
	if err := h.dbm.Main.QueryRow("SELECT position_s FROM watch_progress WHERE rel_path = ?", key).Scan(&pos); err != nil || pos != 3000 {
		t.Fatalf("stored position = %v err=%v, want 3000", pos, err)
	}

	// A newer completion (milliseconds form) is accepted.
	resp, raw = dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{
		"progress_key": key, "position_s": 7150, "duration_s": 7200, "client_ts": time.Now().UnixMilli(),
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("newer save = %d %s", resp.StatusCode, raw)
	}
	if resp, raw := dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{
		"progress_key": key, "position_s": 1, "client_ts": "yesterday",
	}, nil); resp.StatusCode != http.StatusBadRequest || errorCode(t, raw) != "invalid_request" {
		t.Fatalf("bad client_ts = %d %s", resp.StatusCode, raw)
	}
}

func TestWatchV1LockdownPolicyExemptRoutes(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	seedWatchMovie(t, h, "Arrival", []byte("ARRIVAL"))

	// Pair a member device so Lockdown Mode applies to it.
	resp, raw := h.doJSON(t, h.memCookie, http.MethodPost, "/api/v1/connect/qr", map[string]any{"server_url": h.ts.URL})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("member create QR = %d %s", resp.StatusCode, raw)
	}
	var qr struct {
		Payload string `json:"payload"`
	}
	_ = json.Unmarshal(raw, &qr)
	resp, raw = h.doJSON(t, nil, http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{
		"code": qr.Payload, "device_name": "Member Phone", "platform": "ios", "app_version": "1.0",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member redeem = %d %s", resp.StatusCode, raw)
	}
	var redeemed struct {
		DeviceToken string `json:"device_token"`
		Device      struct {
			ID int64 `json:"id"`
		} `json:"device"`
	}
	_ = json.Unmarshal(raw, &redeemed)
	dev := &pairedDevice{h: h, token: redeemed.DeviceToken, id: redeemed.Device.ID}

	items := catalogItems(t, dev)
	if len(items) != 1 {
		t.Fatalf("catalog before lockdown = %+v", items)
	}
	item := items[0]

	// Enable Lockdown Mode as owner.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/security/lockdown", map[string]any{"enabled": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable lockdown = %d %s", resp.StatusCode, raw)
	}

	// Playback, catalog, signed-url and photos must stay blocked during lockdown.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/watch/v1/catalog", nil},
		{http.MethodGet, item.StreamURL, nil},
		{http.MethodPost, "/api/v1/watch/v1/signed-url", map[string]any{"item": item.ItemID, "kind": "stream"}},
		{http.MethodGet, "/api/v1/watch/v1/photos/library", nil},
	} {
		resp, raw = dev.do(t, tc.method, tc.path, tc.body, nil)
		if resp.StatusCode != http.StatusLocked {
			t.Fatalf("%s %s during lockdown = %d %s, want 423", tc.method, tc.path, resp.StatusCode, raw)
		}
	}

	// Policy-exempt self-service and state routes remain reachable during lockdown.
	if resp, raw = dev.do(t, http.MethodGet, "/api/v1/watch/v1/info", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("info during lockdown = %d %s", resp.StatusCode, raw)
	}
	if resp, raw = dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{
		"progress_key": item.ProgressKey, "position_s": 120, "duration_s": 3600,
	}, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("progress during lockdown = %d %s", resp.StatusCode, raw)
	}
	resp, raw = dev.do(t, http.MethodPost, "/api/v1/connect/v1/token/rotate", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("token rotate during lockdown = %d %s", resp.StatusCode, raw)
	}
	var rotated struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.Unmarshal(raw, &rotated)
	if rotated.DeviceToken == "" || rotated.DeviceToken == dev.token {
		t.Fatalf("unexpected rotated token: %s", raw)
	}
	dev.token = rotated.DeviceToken
	if resp, raw = dev.do(t, http.MethodPost, "/api/v1/connect/v1/logout", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("logout during lockdown = %d %s", resp.StatusCode, raw)
	}
}

func TestWatchV1AppVersionHeaderUpdatesDevice(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	dev := pairDevice(t, h)

	resp, raw := dev.do(t, http.MethodGet, "/api/v1/watch/v1/info", nil, map[string]string{
		"X-Vibarr-App-Version": "2.4.0",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("info with version header = %d %s", resp.StatusCode, raw)
	}
	var info struct {
		Device struct {
			AppVersion string `json:"app_version"`
		} `json:"device"`
	}
	_ = json.Unmarshal(raw, &info)
	if info.Device.AppVersion != "2.4.0" {
		t.Fatalf("info app_version = %q, want 2.4.0", info.Device.AppVersion)
	}

	deadline := time.Now().Add(3 * time.Second)
	var stored string
	for time.Now().Before(deadline) {
		if err := h.dbm.Main.QueryRow("SELECT app_version FROM watch_devices WHERE id = ?", dev.id).Scan(&stored); err == nil && stored == "2.4.0" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if stored != "2.4.0" {
		t.Fatalf("watch_devices.app_version = %q, want 2.4.0", stored)
	}

	// Subsequent request without the header keeps the stored app_version.
	resp, raw = dev.do(t, http.MethodGet, "/api/v1/watch/v1/info", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("info without version header = %d %s", resp.StatusCode, raw)
	}
	_ = json.Unmarshal(raw, &info)
	if info.Device.AppVersion != "2.4.0" {
		t.Fatalf("info app_version after omitted header = %q, want 2.4.0", info.Device.AppVersion)
	}
}
