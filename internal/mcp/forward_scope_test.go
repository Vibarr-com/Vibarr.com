package mcp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/requests"
)

func TestApprovedSeasonRequestAsksSonarrForThatSeasonOnly(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	var added string
	sonarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			added += string(body)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":7}`)
		case r.URL.Path == "/api/v3/rootfolder":
			_, _ = io.WriteString(w, `[{"path":"/tv"}]`)
		case r.URL.Path == "/api/v3/qualityprofile":
			_, _ = io.WriteString(w, `[{"id":1}]`)
		default:
			_, _ = io.WriteString(w, `[{"title":"Show","year":2020,"tmdbId":20,"tvdbId":10,"seasons":[{"seasonNumber":1},{"seasonNumber":2}]}]`)
		}
	}))
	t.Cleanup(sonarr.Close)
	appSvc := apps.NewService(dbm)
	if _, err := appSvc.Create(ctx, apps.CreateInput{AppType: "sonarr", Name: "S", BaseURL: sonarr.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	h := &Handler{deps: Deps{Apps: appSvc}}
	h.forwardApprovedMCPRequest(ctx, &requests.MediaRequest{
		MediaType: "tv", TMDBID: 20, Title: "Show", Year: 2020,
		Targets: []requests.RequestTarget{{Scope: "season", SeasonNumber: 2}},
	})
	if !strings.Contains(added, `{"monitored":false,"seasonNumber":1},{"monitored":true,"seasonNumber":2}`) || strings.Contains(added, `"monitor":"all"`) {
		t.Fatalf("sent %s", added)
	}
}
