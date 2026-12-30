package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExternalPlayerStreamEndsWhenSignInIsRevokedMidPlay(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)

	big := make([]byte, 1<<20)
	if err := os.WriteFile(filepath.Join(eh.mediaDir, filepath.FromSlash(eh.allowedRel)), big, 0o644); err != nil {
		t.Fatal(err)
	}
	mint := eh.doJSON(eh.memberCookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{"path": eh.allowedRel})
	if mint.Code != http.StatusOK {
		t.Fatalf("mint = %d %s", mint.Code, mint.Body.String())
	}
	var links struct {
		StreamURL string `json:"stream_url"`
	}
	if err := json.Unmarshal(mint.Body.Bytes(), &links); err != nil {
		t.Fatal(err)
	}

	prev := externalPlayerRecheckEvery
	externalPlayerRecheckEvery = 10 * time.Millisecond
	t.Cleanup(func() { externalPlayerRecheckEvery = prev })

	rec := &firstWriteHook{ResponseRecorder: httptest.NewRecorder()}
	rec.hook = func() {
		if err := eh.authSvc.RevokeSession(context.Background(), eh.memberCookie.Value); err != nil {
			t.Error(err)
		}
		time.Sleep(400 * time.Millisecond)
	}
	eh.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705"+links.StreamURL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("external-stream = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() >= len(big) {
		t.Fatalf("stream delivered the whole %d-byte file after the viewer signed out mid-play", len(big))
	}
}
