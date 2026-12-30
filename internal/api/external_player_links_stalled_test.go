package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A paused player stops reading, so the server sits in a blocked write that only a deadline can end.
func TestExternalPlayerStalledStreamEndsWhenAccessIsTakenAway(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)
	if err := os.Truncate(filepath.Join(eh.mediaDir, filepath.FromSlash(eh.allowedRel)), 256<<20); err != nil {
		t.Fatal(err)
	}
	prev := externalPlayerRecheckEvery
	t.Cleanup(func() { externalPlayerRecheckEvery = prev })

	cases := []struct {
		name    string
		recheck time.Duration
		revoke  func(t *testing.T)
	}{
		{"signed out", 50 * time.Millisecond, func(t *testing.T) {
			if err := eh.authSvc.RevokeSession(context.Background(), eh.memberCookie.Value); err != nil {
				t.Fatal(err)
			}
		}},
		{"disabled", time.Hour, func(t *testing.T) {
			rec := eh.doJSON(eh.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", eh.kid.ID), map[string]any{"disabled": true})
			if rec.Code != http.StatusOK {
				t.Fatalf("disable = %d %s", rec.Code, rec.Body.String())
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			externalPlayerRecheckEvery = tc.recheck
			cookie := eh.memberCookie
			if tc.name == "disabled" {
				cookie = eh.kidCookie
			}
			mint := eh.doJSON(cookie, http.MethodPost, "/api/v1/player/external-link", map[string]any{"path": eh.allowedRel})
			var links struct {
				StreamURL string `json:"stream_url"`
			}
			if err := json.Unmarshal(mint.Body.Bytes(), &links); err != nil || links.StreamURL == "" {
				t.Fatalf("mint = %d %s", mint.Code, mint.Body.String())
			}

			ended := make(chan struct{})
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(ended)
				eh.h.ServeHTTP(w, r)
			}))
			defer ts.Close()
			resp, err := ts.Client().Get(ts.URL + links.StreamURL)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("external-stream = %d", resp.StatusCode)
			}

			// Long enough for the unread socket to fill and the server's write to block.
			select {
			case <-ended:
				t.Fatal("stream ended before access was taken away")
			case <-time.After(500 * time.Millisecond):
			}
			tc.revoke(t)
			select {
			case <-ended:
			case <-time.After(3 * time.Second):
				t.Fatal("a paused outside player still holds its stream 3 seconds after access was taken away")
			}
		})
	}
}
