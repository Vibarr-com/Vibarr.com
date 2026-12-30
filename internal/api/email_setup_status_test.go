package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestEmailTestUnconfiguredReturnsBadRequest(t *testing.T) {
	_, ts := newTestServer(t)
	cl, ownerCookies := setupOwnerClient(t, ts.URL)

	res := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/email/test", `{"to":"owner@example.com"}`)
	defer res.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request when SMTP is unconfigured, got %d (%v)", res.StatusCode, body)
	}
	if body["detail"] != "SMTP host and From address must be configured" {
		t.Fatalf("expected clean setup detail, got %v", body["detail"])
	}
}
