package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestExternalPlayerLinkHugeLifetimeIsCappedNotShrunk(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)
	mint := eh.doJSON(eh.memberCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{
		"path":  eh.allowedRel,
		"ttl_s": int64(1) << 40,
	})
	if mint.Code != http.StatusOK {
		t.Fatalf("mint = %d %s", mint.Code, mint.Body.String())
	}
	var out struct {
		TTL int64 `json:"ttl_s"`
	}
	if err := json.Unmarshal(mint.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if want := int64(externalPlayerMaxTTL.Seconds()); out.TTL != want {
		t.Fatalf("ttl_s for an oversized request = %d, want the %d second maximum", out.TTL, want)
	}
}
