package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// When the delivery mode cannot be stored where the server reads it, the save must not report
// success, and the general setting must not be left saying the new mode.
func TestSettingsSaveFailsWhenDeliveryModeCannotBeStored(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	resp := postSetup(t, ts, fmt.Sprintf(`{"username":"owner","password":"Aa1!%d","workspace_profile":{"download_mode":"both","stack_mode":"vibarr"}}`, time.Now().UnixNano()))
	resp.Body.Close()
	ck := resp.Cookies()
	for _, ev := range []string{"INSERT", "UPDATE"} {
		seedRow(t, dbm, "CREATE TRIGGER ondemand_write_fails_"+ev+" BEFORE "+ev+" ON settings WHEN NEW.namespace = 'ondemand' AND NEW.key = 'config' BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END")
	}
	code, body := doOwner(t, ts, ck, "PATCH", "/api/v1/settings", `{"delivery_mode":"download"}`)
	var odRaw string
	_ = dbm.Main.QueryRow("SELECT value_json FROM settings WHERE namespace = 'ondemand' AND key = 'config'").Scan(&odRaw)
	if strings.Contains(odRaw, `"delivery_mode":"download"`) {
		t.Fatalf("the simulated write failure did not take effect: %s", odRaw)
	}
	if code == http.StatusOK {
		t.Fatalf("save reported success although the delivery mode was not changed: %v", body)
	}
	if after := savedGeneralSettings(t, dbm)["delivery_mode"]; after == "download" {
		t.Fatalf("general delivery_mode was left at %v after a failed save", after)
	}
}
