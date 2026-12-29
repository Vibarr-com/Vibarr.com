package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBridgeClientBlocksMetadataDialAndHTTPSDowngrade(t *testing.T) {
	svc := NewService(nil, nil, nil)

	// 1. Dial to AWS/GCP/Azure metadata IP must be blocked at socket dial time.
	rep, err := svc.TestConnection(context.Background(), MigrateInput{
		App:     "radarr",
		BaseURL: "http://169.254.169.254:80",
		APIKey:  "secret-test-key",
	})
	if err != nil {
		t.Fatalf("TestConnection returned unexpected hard error: %v", err)
	}
	if rep.OK {
		t.Fatalf("expected metadata bridge test to fail, got OK=true")
	}
	if !strings.Contains(rep.Detail, "dial blocked") {
		t.Fatalf("expected dial blocked detail, got %q", rep.Detail)
	}
	if strings.Contains(rep.Detail, "secret-test-key") {
		t.Fatalf("expected API key redacted in error detail, got %q", rep.Detail)
	}

	// 2. HTTPS -> HTTP redirect downgrade must be refused.
	prevReq, _ := http.NewRequest(http.MethodGet, "https://radarr.local/api/v3/system/status", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "http://radarr.local/api/v3/system/status", nil)
	if err := svc.client.CheckRedirect(nextReq, []*http.Request{prevReq}); err == nil {
		t.Fatalf("expected https->http redirect downgrade to be refused")
	}

	// 3. Loopback *arr server must continue to connect normally.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/system/status") {
			_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.12.0"}`))
			return
		}
		_, _ = w.Write([]byte(`[{"title":"Arrival","year":2016,"tmdbId":329865}]`))
	}))
	defer srv.Close()

	okRep, err := svc.TestConnection(context.Background(), MigrateInput{
		App:     "radarr",
		BaseURL: srv.URL,
		APIKey:  "ok-key",
	})
	if err != nil {
		t.Fatalf("TestConnection loopback error: %v", err)
	}
	if !okRep.OK || okRep.Version != "5.12.0" || okRep.ItemCount != 1 {
		t.Fatalf("expected loopback Radarr bridge test OK, got %+v", okRep)
	}
}
