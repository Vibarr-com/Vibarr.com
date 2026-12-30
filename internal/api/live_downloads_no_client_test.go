package api_test

import (
	"net/http"
	"testing"
)

func TestLiveDownloadActionsWithoutClientsAreConflicts(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	for path, body := range map[string]string{
		"/api/v1/downloads/live/speed-limit": `{"limit_kbps":0}`,
		"/api/v1/downloads/live/bulk":        `{"action":"pause_all"}`,
	} {
		rec := doAs(h, http.MethodPost, path, body, "", ownerC, nil)
		if rec.Code != http.StatusConflict {
			t.Errorf("%s with no clients = %d %s, want 409", path, rec.Code, rec.Body.String())
		}
	}
}
