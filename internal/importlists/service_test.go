package importlists

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/netguard"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

type stubTMDBResolver struct {
	byTMDB  map[int64]ResolvedMedia
	byIMDb  map[string]ResolvedMedia
	byTitle map[string]ResolvedMedia
}

func (s *stubTMDBResolver) LookupByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*ResolvedMedia, error) {
	if m, ok := s.byTMDB[tmdbID]; ok && (m.MediaType == "" || m.MediaType == mediaType) {
		cp := m
		if cp.MediaType == "" {
			cp.MediaType = mediaType
		}
		return &cp, nil
	}
	return nil, nil
}

func (s *stubTMDBResolver) FindByIMDbID(ctx context.Context, imdbID string, preferredMediaType string) (*ResolvedMedia, error) {
	if m, ok := s.byIMDb[imdbID]; ok {
		cp := m
		if cp.MediaType == "" {
			cp.MediaType = preferredMediaType
		}
		return &cp, nil
	}
	return nil, nil
}

func (s *stubTMDBResolver) SearchByTitleYear(ctx context.Context, mediaType string, title string, year int) (*ResolvedMedia, error) {
	key := strings.ToLower(strings.TrimSpace(title))
	if m, ok := s.byTitle[key]; ok {
		if year > 0 && m.Year > 0 && (m.Year-year > 1 || year-m.Year > 1) {
			return nil, nil
		}
		cp := m
		if cp.MediaType == "" {
			cp.MediaType = mediaType
		}
		return &cp, nil
	}
	return nil, nil
}

func openTestImportListsEnv(t *testing.T, resolver TMDBResolver) (*Service, *requests.Service, *db.Manager) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	now := time.Now().UTC().Format(time.RFC3339)
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, e := tx.Exec(`INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'hash', 'owner', ?)`, now)
		return e
	}); err != nil {
		t.Fatalf("seed owner: %v", err)
	}

	movieSvc := movies.NewService(dbm)
	tvSvc := tv.NewService(dbm)
	reqSvc := requests.NewService(dbm, movieSvc, tvSvc)
	reqSvc.LookupTitle = func(ctx context.Context, mediaType string, tmdbID int64) (string, int, bool, error) {
		hit, err := resolver.LookupByTMDBID(ctx, mediaType, tmdbID)
		if err != nil || hit == nil {
			return "", 0, false, err
		}
		return hit.Title, hit.Year, true, nil
	}
	svc := NewService(dbm, reqSvc, resolver)
	return svc, reqSvc, dbm
}

func newLoopbackFeedClient(ts *httptest.Server) *http.Client {
	c := netguard.NewHTTPClient(netguard.ClientConfig{
		Timeout:                FetchTimeout,
		ResponseHeaderTimeout:  10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		AllowLoopback:          true,
		HTTPSOnly:              true,
		MaxRedirects:           MaxRedirects,
	})
	c.Transport.(*http.Transport).TLSClientConfig = ts.Client().Transport.(*http.Transport).TLSClientConfig
	return c
}

func TestParseFeedIMDbLetterboxdAtomAndJSON(t *testing.T) {
	imdbRSS := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>IMDb Watchlist</title>
    <item>
      <title>Inception (2010)</title>
      <link>https://www.imdb.com/title/tt1375666/</link>
      <guid>http://www.imdb.com/title/tt1375666/</guid>
    </item>
  </channel>
</rss>`)
	cands, err := ParseFeed(imdbRSS, "imdb_rss")
	if err != nil || len(cands) != 1 {
		t.Fatalf("ParseFeed IMDb RSS = %+v, err=%v", cands, err)
	}
	if cands[0].IMDbID != "tt1375666" || cands[0].Title != "Inception" || cands[0].Year != 2010 {
		t.Fatalf("unexpected IMDb candidate: %+v", cands[0])
	}

	letterboxdRSS := []byte(`<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:letterboxd="https://letterboxd.com" xmlns:tmdb="https://themoviedb.org">
  <channel>
    <item>
      <title>Dune: Part Two, 2024 - ★★★★½</title>
      <letterboxd:filmTitle>Dune: Part Two</letterboxd:filmTitle>
      <letterboxd:filmYear>2024</letterboxd:filmYear>
      <tmdb:movieId>693134</tmdb:movieId>
    </item>
    <item>
      <title>Arrival, 2016 - ★★★★★</title>
    </item>
  </channel>
</rss>`)
	cands, err = ParseFeed(letterboxdRSS, "letterboxd_rss")
	if err != nil || len(cands) != 2 {
		t.Fatalf("ParseFeed Letterboxd RSS = %+v, err=%v", cands, err)
	}
	if cands[0].TMDBID != 693134 || cands[0].Title != "Dune: Part Two" || cands[0].Year != 2024 {
		t.Fatalf("unexpected Letterboxd[0]: %+v", cands[0])
	}
	if cands[1].Title != "Arrival" || cands[1].Year != 2016 {
		t.Fatalf("unexpected Letterboxd[1] title fallback: %+v", cands[1])
	}

	tmdbJSON := []byte(`{
		"items": [
			{"id": 603, "media_type": "movie", "title": "The Matrix", "release_date": "1999-03-30"},
			{"imdb_id": "tt0816692", "title": "Interstellar", "year": 2014}
		]
	}`)
	cands, err = ParseFeed(tmdbJSON, "tmdb_json")
	if err != nil || len(cands) != 2 {
		t.Fatalf("ParseFeed TMDB JSON = %+v, err=%v", cands, err)
	}
	if cands[0].TMDBID != 603 || cands[0].Year != 1999 || cands[1].IMDbID != "tt0816692" {
		t.Fatalf("unexpected JSON candidates: %+v", cands)
	}
}

func TestValidationClampingRedactionAndGzipBombSafety(t *testing.T) {
	resolver := &stubTMDBResolver{
		byTMDB: map[int64]ResolvedMedia{
			27205:  {TMDBID: 27205, MediaType: "movie", Title: "Inception", Year: 2010},
			157336: {TMDBID: 157336, MediaType: "movie", Title: "Interstellar", Year: 2014},
			693134: {TMDBID: 693134, MediaType: "movie", Title: "Dune: Part Two", Year: 2024},
		},
		byIMDb: map[string]ResolvedMedia{
			"tt1375666": {TMDBID: 27205, MediaType: "movie", Title: "Inception", Year: 2010},
		},
		byTitle: map[string]ResolvedMedia{
			"interstellar": {TMDBID: 157336, MediaType: "movie", Title: "Interstellar", Year: 2014},
		},
	}
	svc, reqSvc, _ := openTestImportListsEnv(t, resolver)

	// Reject plain HTTP, userinfo, and private IPs when loopback test mode is off.
	for _, bad := range []string{
		"http://example.com/list.rss",
		"https://user:secret@example.com/list.rss",
		"https://192.168.1.50/list.rss",
		"https://169.254.169.254/latest/meta-data/",
		"https://example.com/" + strings.Repeat("x", 1030),
	} {
		if _, err := svc.Create(context.Background(), CreateInput{Name: "Bad", URL: bad}); err == nil {
			t.Fatalf("Create(%q) succeeded, want validation error", bad)
		}
	}

	// Build a TLS test server serving a normal feed and a 3 MiB gzip bomb.
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/watchlist.rss":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?>
<rss version="2.0"><channel>
  <item><title>Spoofed Ignored Title (2010)</title><link>https://www.imdb.com/title/tt1375666/</link></item>
  <item><title>Interstellar (2014)</title></item>
  <item><tmdb_id>693134</tmdb_id><title>Dune 2</title></item>
</channel></rss>`))
		case "/bomb.rss":
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			chunk := bytes.Repeat([]byte("A"), 64<<10)
			for i := 0; i < 48; i++ { // 3 MiB > 2 MiB cap
				_, _ = gz.Write(chunk)
			}
			_ = gz.Close()
		}
	}))
	defer ts.Close()

	svc.SetHTTPClientForTests(newLoopbackFeedClient(ts), true)

	// Verify max_per_sync clamping (0 -> 20 default; update -5 -> 1; 999 -> 50) and sync_interval_min clamping (<15 -> 15) + URL redaction.
	autoApprove := false
	created, err := svc.Create(context.Background(), CreateInput{
		Name:            "My Watchlist",
		Kind:            "imdb_rss",
		URL:             ts.URL + "/watchlist.rss?token=super_secret_feed_token_9999",
		MediaType:       "movie",
		AutoApprove:     &autoApprove,
		MaxPerSync:      999,
		SyncIntervalMin: 3,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.MaxPerSync != MaxMaxPerSync {
		t.Fatalf("MaxPerSync = %d, want clamped %d", created.MaxPerSync, MaxMaxPerSync)
	}
	if created.SyncIntervalMin != MinSyncIntervalMin {
		t.Fatalf("SyncIntervalMin = %d, want clamped %d", created.SyncIntervalMin, MinSyncIntervalMin)
	}
	if strings.Contains(created.URL, "super_secret_feed_token_9999") {
		t.Fatalf("raw token leaked in returned URL: %q", created.URL)
	}

	// Clamp max_per_sync to 2 and preserve stored URL when redacted URL is submitted on Update.
	two := 2
	redactedCopy := created.URL
	updated, err := svc.Update(context.Background(), created.ID, UpdateInput{
		MaxPerSync: &two,
		URL:        &redactedCopy,
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.MaxPerSync != 2 {
		t.Fatalf("updated MaxPerSync = %d, want 2", updated.MaxPerSync)
	}

	// Sync should add at most 2 items (clamped max_per_sync=2) as pending requests with canonical TMDB titles.
	syncRes, err := svc.SyncList(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("SyncList: %v", err)
	}
	if syncRes.AddedCount != 2 {
		t.Fatalf("AddedCount = %d, want 2 (respecting max_per_sync)", syncRes.AddedCount)
	}

	reqs, err := reqSvc.List(context.Background())
	if err != nil || len(reqs) != 2 {
		t.Fatalf("requests list = %+v, err=%v", reqs, err)
	}
	for _, r := range reqs {
		if r.Status != "pending" {
			t.Errorf("expected pending request when auto_approve=false, got %q", r.Status)
		}
		if r.Title == "Spoofed Ignored Title" {
			t.Errorf("unverified feed title was trusted instead of canonical TMDB title")
		}
	}

	// Re-syncing with auto_approve=true should skip the 2 open requests and auto-approve the 3rd!
	autoOn := true
	if _, err := svc.Update(context.Background(), created.ID, UpdateInput{AutoApprove: &autoOn}); err != nil {
		t.Fatalf("Update auto_approve=true: %v", err)
	}
	syncRes2, err := svc.SyncList(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("second SyncList: %v", err)
	}
	if syncRes2.AddedCount != 1 || syncRes2.SkippedOpen != 2 {
		t.Fatalf("second sync = %+v, want AddedCount=1 SkippedOpen=2", syncRes2)
	}
	reqs2, _ := reqSvc.List(context.Background())
	foundApproved := false
	for _, r := range reqs2 {
		if r.TMDBID == 693134 && r.Status == "approved" {
			foundApproved = true
		}
	}
	if !foundApproved {
		t.Fatalf("expected 3rd item (693134) to be auto-approved, got %+v", reqs2)
	}

	// Gzip bomb (> 2 MiB decompressed) must fail closed and redact secret token in last_error!
	bombList, err := svc.Create(context.Background(), CreateInput{
		Name: "Bomb Feed",
		Kind: "rss",
		URL:  ts.URL + "/bomb.rss?api_key=secret_key_never_show_12345",
	})
	if err != nil {
		t.Fatalf("Create bomb list: %v", err)
	}
	_, berr := svc.SyncList(context.Background(), bombList.ID)
	if berr == nil {
		t.Fatal("expected gzip bomb sync to fail")
	}
	afterBomb, _ := svc.Get(context.Background(), bombList.ID)
	if strings.Contains(afterBomb.LastError, "secret_key_never_show_12345") || strings.Contains(berr.Error(), "secret_key_never_show_12345") {
		t.Fatalf("secret query token leaked in error: last_error=%q err=%q", afterBomb.LastError, berr.Error())
	}
	if !errors.Is(ErrFeedTooLarge, ErrFeedTooLarge) || !strings.Contains(afterBomb.LastError, "2 MiB") {
		t.Fatalf("expected 2 MiB cap error in last_error, got %q", afterBomb.LastError)
	}
}

func TestRunLoopPollsDueEnabledLists(t *testing.T) {
	resolver := &stubTMDBResolver{
		byTMDB: map[int64]ResolvedMedia{
			603: {TMDBID: 603, MediaType: "movie", Title: "The Matrix", Year: 1999},
		},
	}
	svc, _, _ := openTestImportListsEnv(t, resolver)

	var hits atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tmdb_id": 603, "title": "The Matrix", "year": 1999}]`))
	}))
	defer ts.Close()

	svc.SetHTTPClientForTests(newLoopbackFeedClient(ts), true)
	svc.SetScheduleForTests(15*time.Millisecond, 25*time.Millisecond, nil)

	disabled := false
	if _, err := svc.Create(context.Background(), CreateInput{
		Name:    "Disabled Feed",
		Kind:    "json",
		URL:     ts.URL + "/disabled.json",
		Enabled: &disabled,
	}); err != nil {
		t.Fatal(err)
	}
	enabledList, err := svc.Create(context.Background(), CreateInput{
		Name: "Due Feed",
		Kind: "json",
		URL:  ts.URL + "/due.json",
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.RunLoop(ctx)
	}()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ := svc.Get(context.Background(), enabledList.ID); got.LastSyncedAt != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	if hits.Load() != 1 {
		t.Fatalf("expected exactly 1 due enabled list fetch, got %d", hits.Load())
	}
	got, _ := svc.Get(context.Background(), enabledList.ID)
	if got.LastAddedCount != 1 || got.LastSyncedAt == "" {
		t.Fatalf("expected LastAddedCount=1 and LastSyncedAt set, got %+v", got)
	}
}
