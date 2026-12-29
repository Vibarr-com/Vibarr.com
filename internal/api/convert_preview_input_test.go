package api_test

import (
	"net/http"
	"testing"
)

func TestConvertPreviewRejectsBadOverride(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	for _, body := range []string{`{"target_preset":`, `{"target_preset":"no-such-preset"}`} {
		rec := doAs(h, http.MethodPost, "/api/v1/media/convert-rules/preview", body, "", ownerC, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("preview with %s = %d %s, want 400", body, rec.Code, rec.Body.String())
		}
	}
}
