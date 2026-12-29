package indexers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIndexerRequestsSendVibarrUserAgentAndAccept(t *testing.T) {
	var seenUA, seenAccept string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		seenAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><caps><server title="TestNab"/><categories><category id="2000" name="Movies"/></categories></caps>`))
	}))
	defer ts.Close()

	svc := NewService(nil, nil)
	res, err := svc.TestFeed(context.Background(), "newznab", ts.URL, "k1")
	if err != nil || !res.OK {
		t.Fatalf("TestFeed failed: res=%+v err=%v", res, err)
	}
	if !strings.HasPrefix(seenUA, "Vibarr/") {
		t.Errorf("expected Vibarr User-Agent, got %q", seenUA)
	}
	if !strings.Contains(seenAccept, "application/xml") {
		t.Errorf("expected XML Accept header, got %q", seenAccept)
	}
}
