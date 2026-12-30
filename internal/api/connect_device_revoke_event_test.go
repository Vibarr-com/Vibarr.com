package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

// Signing a device out from Settings records which device it was and whose, like sign-out from the device does.
func TestSettingsDeviceSignOutEventNamesTheDevice(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	dev := pairDevice(t, h)
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodDelete, "/api/v1/connect/devices/"+strconv.FormatInt(dev.id, 10), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke = %d %s", resp.StatusCode, raw)
	}
	var data string
	if err := h.dbm.Activity.QueryRow("SELECT data_json FROM events WHERE type = 'device.revoked' ORDER BY id DESC LIMIT 1").Scan(&data); err != nil {
		t.Fatal(err)
	}
	var ev struct {
		DeviceID   int64  `json:"device_id"`
		DeviceName string `json:"device_name"`
		Platform   string `json:"platform"`
		UserID     int64  `json:"user_id"`
		Method     string `json:"method"`
	}
	_ = json.Unmarshal([]byte(data), &ev)
	if ev.DeviceID != dev.id || ev.DeviceName != "Test Phone" || ev.Platform != "ios" || ev.UserID == 0 || ev.Method != "settings" {
		t.Fatalf("history entry does not say which device or whose: %s", data)
	}
}
