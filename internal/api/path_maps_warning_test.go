package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPatchSettingsWarnsWhenPathMapLocalOutsideStaging(t *testing.T) {
	srv, _, _, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	inside := filepath.Join(staging, "complete")
	outside := filepath.Join(root, "other_downloads")
	for _, d := range []string{staging, inside, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	patch := func(body string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(ownerCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// Saving a mapping whose local path is outside staging_dir succeeds with a non-blocking warning.
	code, out := patch(fmt.Sprintf(`{"staging_dir":%q,"remote_path_maps":[{"remote":"/downloads/complete","local":%q}]}`, staging, outside))
	if code != http.StatusOK {
		t.Fatalf("PATCH settings outside staging = %d %v, want 200", code, out)
	}
	warns, _ := out["warnings"].([]any)
	if len(warns) == 0 {
		t.Fatalf("expected non-empty warnings when mapping local path is outside staging_dir, got %v", out)
	}

	// Saving a mapping inside staging_dir returns no warnings.
	code2, out2 := patch(fmt.Sprintf(`{"staging_dir":%q,"remote_path_maps":[{"remote":"/downloads/complete","local":%q}]}`, staging, inside))
	if code2 != http.StatusOK {
		t.Fatalf("PATCH settings inside staging = %d %v, want 200", code2, out2)
	}
	if w2, _ := out2["warnings"].([]any); len(w2) != 0 {
		t.Fatalf("expected no warnings when mapping local path is inside staging_dir, got %v", w2)
	}
}
