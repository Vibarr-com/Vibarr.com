package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExternalPlayerLinkNeverHandsOutALinkThatCannotPlay(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)

	for _, fill := range []string{"&", `"`} {
		seg := strings.Repeat(fill, 200)
		rel := strings.Join([]string{"Movies", seg, seg, seg, seg, "Film.mp4"}, "/")
		abs := filepath.Join(eh.mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Skipf("file system refuses the test path: %v", err)
		}
		if err := os.WriteFile(abs, eh.videoBytes, 0o644); err != nil {
			t.Fatal(err)
		}

		mint := eh.doJSON(eh.memberCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{"path": rel})
		if mint.Code == http.StatusBadRequest {
			continue
		}
		if mint.Code != http.StatusOK {
			t.Fatalf("mint for %q path = %d %s", fill, mint.Code, mint.Body.String())
		}
		var links struct {
			StreamURL string `json:"stream_url"`
		}
		if err := json.Unmarshal(mint.Body.Bytes(), &links); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		eh.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+links.StreamURL, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("mint for %q path answered 200 but the link it gave plays as %d %s", fill, rec.Code, rec.Body.String())
		}
	}
}
