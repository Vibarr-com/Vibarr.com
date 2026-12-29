package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestExternalPlayerRevokedKeyMessageNamesTheRightLink(t *testing.T) {
	eh := newExternalPlayerTestHarness(t)
	tok, err := eh.srv.signExternalPlayerClaims(context.Background(), externalPlayerClaims{
		UserID:   eh.member.ID,
		Method:   "api_key",
		APIKeyID: 987654,
		RelPath:  eh.allowedRel,
		Purpose:  externalPlayerPurpose,
		Exp:      time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	eh.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9705/api/v1/player/external-stream?tok="+url.QueryEscape(tok), nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("external-stream with a revoked key = %d, want 401", rec.Code)
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "cast") {
		t.Fatalf("message talks about casting for an external playback link: %s", rec.Body.String())
	}
}
