package api

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/requests"
)

// forwardTestApp connects a stand-in download app that counts the titles it is asked to add.
func forwardTestApp(t *testing.T, srv *Server, appType string) *atomic.Int32 {
	t.Helper()
	adds := &atomic.Int32{}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost:
			adds.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":7,"title":"Sintel"}`))
		case r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"path":"/media"}]`))
		case r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":1}]`))
		default:
			_, _ = w.Write([]byte(`[{"title":"Sintel","year":2010,"tmdbId":45745,"tvdbId":99,"seasons":[{"seasonNumber":1},{"seasonNumber":2}]}]`))
		}
	}))
	t.Cleanup(app.Close)
	forwardTestExec(t, srv, `INSERT INTO external_apps (app_type, name, base_url, api_key, enabled, status, created_at, updated_at) VALUES (?, 'Main', ?, '', 1, 'untested', '', '')`, appType, app.URL)
	return adds
}

func forwardTestExec(t *testing.T, srv *Server, query string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := srv.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func setForwardTestStack(t *testing.T, srv *Server, mode string) {
	t.Helper()
	forwardTestExec(t, srv, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'stack_mode', ?, '')
		ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`, `"`+mode+`"`)
}

func TestApprovedRequestIsHandledByOneDownloader(t *testing.T) {
	srv := newInternalTestServer(t)
	adds := forwardTestApp(t, srv, "radarr")
	send := func() int32 {
		adds.Store(0)
		srv.forwardApprovedRequestToApps(context.Background(), &requests.MediaRequest{MediaType: "movie", Title: "Sintel", Year: 2010, TMDBID: 45745})
		return adds.Load()
	}
	for _, mode := range []string{"vibarr", "mixed", "apps_only"} {
		setForwardTestStack(t, srv, mode)
		if n := send(); n != 1 {
			t.Errorf("%s without an indexer of its own: app got %d adds, want 1", mode, n)
		}
	}
	forwardTestExec(t, srv, `INSERT INTO indexers (name, base_url, enabled, created_at, updated_at) VALUES ('Own', 'http://127.0.0.1:1', 1, '', '')`)
	setForwardTestStack(t, srv, "mixed")
	if n := send(); n != 1 {
		t.Errorf("an indexer but nothing to download with: app got %d adds, want 1", n)
	}
	forwardTestExec(t, srv, `INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Own', 'vibarr_torrent', 'vibarr://torrent', 1, '', '')`)
	for mode, want := range map[string]int32{"vibarr": 0, "mixed": 0, "apps_only": 1} {
		setForwardTestStack(t, srv, mode)
		if n := send(); n != want {
			t.Errorf("%s with an indexer of its own: app got %d adds, want %d", mode, n, want)
		}
	}
}

// partRequestApp connects a stand-in Sonarr and records every change it is asked to make.
func partRequestApp(t *testing.T, srv *Server) func() []string {
	t.Helper()
	var mu sync.Mutex
	var writes []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			writes = append(writes, r.URL.Path+" "+string(body))
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":7,"title":"Sintel"}`)
			return
		}
		switch r.URL.Path {
		case "/api/v3/rootfolder":
			_, _ = io.WriteString(w, `[{"path":"/media"}]`)
		case "/api/v3/qualityprofile":
			_, _ = io.WriteString(w, `[{"id":1}]`)
		case "/api/v3/episode":
			_, _ = io.WriteString(w, `[{"id":11,"seasonNumber":1,"episodeNumber":1},{"id":12,"seasonNumber":1,"episodeNumber":2}]`)
		default:
			_, _ = io.WriteString(w, `[{"title":"Sintel","year":2010,"tmdbId":45745,"tvdbId":99,"seasons":[{"seasonNumber":1},{"seasonNumber":2}]}]`)
		}
	}))
	t.Cleanup(app.Close)
	forwardTestExec(t, srv, `INSERT INTO external_apps (app_type, name, base_url, api_key, enabled, status, created_at, updated_at) VALUES ('sonarr', 'Main', ?, '', 1, 'untested', '', '')`, app.URL)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := writes
		writes = nil
		return out
	}
}

func TestApprovedSeasonOrEpisodeRequestSendsOnlyThatPart(t *testing.T) {
	srv := newInternalTestServer(t)
	writes := partRequestApp(t, srv)
	setForwardTestStack(t, srv, "apps_only")
	send := func(targets ...requests.RequestTarget) (string, string) {
		req := &requests.MediaRequest{MediaType: "tv", Title: "Sintel", Year: 2010, TMDBID: 45745, Targets: targets}
		srv.forwardApprovedRequestToApps(context.Background(), req)
		return strings.Join(writes(), "\n"), req.Notes
	}
	for _, wholeSeriesAllowed := range []bool{true, false} {
		if _, err := srv.requests.SaveOptions(context.Background(), requests.OptionsPatch{AllowTVAllSeasons: &wholeSeriesAllowed}); err != nil {
			t.Fatal(err)
		}
		got, notes := send(requests.RequestTarget{Scope: "season", SeasonNumber: 2})
		if !strings.Contains(got, `{"monitored":false,"seasonNumber":1},{"monitored":true,"seasonNumber":2}`) || strings.Contains(got, `"monitor":"all"`) {
			t.Errorf("season 2 (whole series allowed: %v) sent %s", wholeSeriesAllowed, got)
		}
		if !strings.Contains(notes, "[Main: forwarded]") {
			t.Errorf("season request note = %q", notes)
		}
		got, _ = send(requests.RequestTarget{Scope: "episode", SeasonNumber: 1, EpisodeNumber: 2})
		if strings.Contains(got, `"monitor":"all"`) || !strings.Contains(got, `/api/v3/command {"episodeIds":[12],"name":"EpisodeSearch"}`) {
			t.Errorf("one episode (whole series allowed: %v) sent %s", wholeSeriesAllowed, got)
		}
	}
	if got, _ := send(); !strings.Contains(got, `"monitor":"all"`) {
		t.Errorf("whole-series request approved by the owner sent %s", got)
	}
}

func TestForwardOutcomeIsNotedWhenTheCallerStopsWaiting(t *testing.T) {
	srv := newInternalTestServer(t)
	setForwardTestStack(t, srv, "apps_only")
	rq, err := srv.requests.Create(context.Background(), "member", requests.CreateInput{MediaType: "tv", TMDBID: 45745, Title: "Sintel", Year: 2010})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(app.Close)
	forwardTestExec(t, srv, `INSERT INTO external_apps (app_type, name, base_url, api_key, enabled, status, created_at, updated_at) VALUES ('sonarr', 'Main', ?, '', 1, 'untested', '', '')`, app.URL)
	srv.forwardApprovedRequestToApps(ctx, &rq)
	var notes string
	if err := srv.db.Main.QueryRow("SELECT notes FROM requests WHERE id = ?", rq.ID).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes, "[Main: forwarding failed") {
		t.Errorf("stored notes = %q, want the failure", notes)
	}
}

// With adding on approval switched off nothing of Vibarr's own searches for the title, so the app must get it.
func TestApprovedRequestStillReachesTheAppWhenNothingIsAdded(t *testing.T) {
	srv := newInternalTestServer(t)
	adds := forwardTestApp(t, srv, "radarr")
	setForwardTestStack(t, srv, "mixed")
	forwardTestExec(t, srv, `INSERT INTO indexers (name, base_url, enabled, created_at, updated_at) VALUES ('Own', 'http://127.0.0.1:1', 1, '', '')`)
	forwardTestExec(t, srv, `INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Own', 'vibarr_torrent', 'vibarr://torrent', 1, '', '')`)
	for _, autoAdd := range []bool{false, true} {
		if _, err := srv.requests.SaveOptions(context.Background(), requests.OptionsPatch{AutoAddOnApprove: &autoAdd}); err != nil {
			t.Fatal(err)
		}
		adds.Store(0)
		srv.forwardApprovedRequestToApps(context.Background(), &requests.MediaRequest{MediaType: "movie", Title: "Sintel", Year: 2010, TMDBID: 45745})
		want := int32(1)
		if autoAdd {
			want = 0
		}
		if n := adds.Load(); n != want {
			t.Errorf("add on approval %v: app got %d adds, want %d", autoAdd, n, want)
		}
	}
}
