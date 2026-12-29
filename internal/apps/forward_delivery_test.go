package apps

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func newFakeRadarr(t *testing.T, posts *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"path":"/movies"}]`))
		case r.URL.Path == "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":1}]`))
		case r.URL.Path == "/api/v3/movie/lookup/tmdb":
			_, _ = w.Write([]byte(`{"title":"Up","year":2009,"tmdbId":14160}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/movie":
			posts.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":5}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestForwardRequestSurvivesClosedBrowser(t *testing.T) {
	svc := newForwardTestService(t)
	var posts atomic.Int32
	srv := newFakeRadarr(t, &posts)
	if _, err := svc.Create(context.Background(), CreateInput{AppType: "radarr", Name: "Movies", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "movie", TMDBID: 14160, Title: "Up", Year: 2009})
	if posts.Load() != 1 || len(res) != 1 || !res[0].OK {
		t.Fatalf("posts = %d, results = %+v", posts.Load(), res)
	}
}

func TestForwardRequestKeepsCallerDeadline(t *testing.T) {
	logs := captureLogs(t)
	svc := newForwardTestService(t)
	var posts atomic.Int32
	srv := newFakeRadarr(t, &posts)
	if _, err := svc.Create(context.Background(), CreateInput{AppType: "radarr", Name: "Movies", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	svc.ForwardRequest(ctx, ForwardRequestInput{MediaType: "movie", TMDBID: 14160, Title: "Up", Year: 2009})
	if posts.Load() != 0 {
		t.Fatal("request was sent after the caller's deadline")
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("app list failure was not logged: %q", logs.String())
	}
}

func TestForwardRequestLogsFailureWithoutAddress(t *testing.T) {
	logs := captureLogs(t)
	svc := newForwardTestService(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := strings.TrimPrefix(srv.URL, "http://")
	srv.Close()
	if _, err := svc.Create(context.Background(), CreateInput{AppType: "radarr", Name: "Movies", BaseURL: srv.URL, APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	res := svc.ForwardRequest(context.Background(), ForwardRequestInput{MediaType: "movie", TMDBID: 14160, Title: "Up", Year: 2009})
	if len(res) != 1 || res[0].OK {
		t.Fatalf("results = %+v", res)
	}
	got := logs.String()
	if !strings.Contains(got, "level=WARN") || !strings.Contains(got, "Movies") || !strings.Contains(got, "refused") {
		t.Fatalf("failure was not logged with the app and reason: %q", got)
	}
	if strings.Contains(got, addr) {
		t.Fatalf("log exposes the app address: %q", got)
	}
}
