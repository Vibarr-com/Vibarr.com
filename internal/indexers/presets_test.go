package indexers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
)

func TestBuiltinPresetsContainsUsenetAndProxies(t *testing.T) {
	presets := indexers.BuiltinPresets()
	if len(presets) < 12 {
		t.Fatalf("expected at least 12 presets, got %d", len(presets))
	}
	seenUsenet := false
	seenProxy := false
	seenCustom := false
	for _, p := range presets {
		switch p.Group {
		case "usenet":
			seenUsenet = true
			if !strings.HasPrefix(p.BaseURL, "https://") {
				t.Fatalf("usenet preset %s missing https URL: %q", p.ID, p.BaseURL)
			}
		case "proxy":
			seenProxy = true
		case "custom":
			seenCustom = true
		}
	}
	if !seenUsenet || !seenProxy || !seenCustom {
		t.Fatalf("missing preset group: usenet=%v proxy=%v custom=%v", seenUsenet, seenProxy, seenCustom)
	}
}

func TestIndexerTestFeedCapsSuccessErrorAndHTML(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := indexers.NewService(dbm, nil)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("apikey")
		switch key {
		case "good-key":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><caps><server title="NZBgeek"/><categories><category id="2000"/><category id="5000"/></categories></caps>`))
		case "bad-key":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><error code="100" description="Incorrect user credentials"/>`))
		case "html-page":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>Login</body></html>`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	res, err := svc.TestFeed(context.Background(), "newznab", srv.URL, "good-key")
	if err != nil || !res.OK || res.ServerTitle != "NZBgeek" || res.Categories != 2 {
		t.Fatalf("expected OK caps result, got res=%+v err=%v", res, err)
	}

	res, err = svc.TestFeed(context.Background(), "newznab", srv.URL, "bad-key")
	if err != nil || res.OK || !strings.Contains(res.Detail, "Incorrect user credentials") {
		t.Fatalf("expected XML error rejection, got res=%+v err=%v", res, err)
	}

	res, err = svc.TestFeed(context.Background(), "newznab", srv.URL, "html-page")
	if err != nil || res.OK || !strings.Contains(res.Detail, "HTML page") {
		t.Fatalf("expected HTML rejection, got res=%+v err=%v", res, err)
	}
}
