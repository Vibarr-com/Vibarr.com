package ondemand

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

// openSessionWithMissing builds a 40-article video, removes the listed articles (1-based) and opens it.
func openSessionWithMissing(t *testing.T, gone []int) (*UsenetSession, []byte) {
	t.Helper()
	const segSize = 16 << 10
	video := make([]byte, 40*segSize)
	copy(video[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})
	for i := 4; i < len(video); i++ {
		video[i] = byte((i*17+5)&0xff) | 1
	}
	articles := map[string][]byte{}
	nzbXML := buildTestNZB([]struct {
		name string
		data []byte
	}{{name: "episode.mkv", data: video}}, segSize, articles)
	for _, n := range gone {
		delete(articles, fmt.Sprintf("f0-p%d@test.local", n))
	}
	cache, err := NewChunkCache(ChunkCacheOptions{Dir: filepath.Join(t.TempDir(), "c")})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := OpenUsenetSession(context.Background(), nzbXML, &mockNNTPFetcher{articles: articles}, cache)
	if err != nil {
		t.Fatalf("OpenUsenetSession: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess, video
}

func readWholeSession(t *testing.T, sess *UsenetSession) ([]byte, error) {
	t.Helper()
	r, err := sess.OpenReader(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	return io.ReadAll(r)
}

func TestUsenetSessionStopsWhenMostArticlesAreMissing(t *testing.T) {
	var gone []int
	for n := 2; n <= 39; n++ {
		gone = append(gone, n)
	}
	sess, video := openSessionWithMissing(t, gone)
	var notified atomic.Int32
	sess.SetOnMissingArticles(func() { notified.Add(1) })

	got, err := readWholeSession(t, sess)
	if !errors.Is(err, ErrMissingArticles) {
		t.Fatalf("read %d of %d bytes with err=%v; want ErrMissingArticles", len(got), len(video), err)
	}
	if !sess.MissingArticlesExceeded() {
		t.Error("session does not report that too many articles are missing")
	}
	if _, err := readWholeSession(t, sess); !errors.Is(err, ErrMissingArticles) {
		t.Errorf("second read err=%v; want ErrMissingArticles again", err)
	}
	if n := notified.Load(); n != 1 {
		t.Errorf("missing-articles callback ran %d times; want 1", n)
	}
}

func TestUsenetSessionStopsOnLongRunOfMissingArticles(t *testing.T) {
	sess, _ := openSessionWithMissing(t, []int{10, 11, 12, 13})
	if _, err := readWholeSession(t, sess); !errors.Is(err, ErrMissingArticles) {
		t.Fatalf("err=%v; want ErrMissingArticles for four adjacent missing articles", err)
	}
}

func TestUsenetSessionStopsWhenScatteredMissingArticlesAddUp(t *testing.T) {
	var gone []int
	for n := 2; n <= 39; n += 2 {
		gone = append(gone, n)
	}
	if len(gone) <= usenetMaxZeroFillTotal {
		t.Fatalf("test needs more than %d missing articles, has %d", usenetMaxZeroFillTotal, len(gone))
	}
	sess, _ := openSessionWithMissing(t, gone)
	if _, err := readWholeSession(t, sess); !errors.Is(err, ErrMissingArticles) {
		t.Fatalf("err=%v; want ErrMissingArticles for %d scattered missing articles", err, len(gone))
	}
}

func TestUsenetSessionPlaysThroughAFewMissingArticles(t *testing.T) {
	sess, video := openSessionWithMissing(t, []int{5, 6, 20, 30})
	var notified atomic.Int32
	sess.SetOnMissingArticles(func() { notified.Add(1) })

	got, err := readWholeSession(t, sess)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if len(got) != len(video) {
		t.Fatalf("read %d bytes; want %d", len(got), len(video))
	}
	const segSize = 16 << 10
	if zero := bytes.Count(got, []byte{0}); zero != 4*segSize {
		t.Errorf("%d zero bytes; want exactly the 4 missing articles (%d)", zero, 4*segSize)
	}
	// A second pass must not use up the allowance again.
	if _, err := readWholeSession(t, sess); err != nil {
		t.Fatalf("second read failed: %v", err)
	}
	if sess.MissingArticlesExceeded() || notified.Load() != 0 {
		t.Error("a few missing articles must not stop the session")
	}
}

func TestManagerMarksSourceDeadWhenPlaybackRunsOutOfArticles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	var titleID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at)
			 VALUES ('movie', 4242, 'Gaps', 2026, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`,
		).Scan(&titleID)
	}); err != nil {
		t.Fatal(err)
	}

	const segSize = 16 << 10
	video := make([]byte, 40*segSize)
	copy(video[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})
	articles := map[string][]byte{}
	nzbXML := buildTestNZB([]struct {
		name string
		data []byte
	}{{name: "movie.mkv", data: video}}, segSize, articles)
	for n := 2; n <= 39; n++ {
		delete(articles, fmt.Sprintf("f0-p%d@test.local", n))
	}

	mgr, err := NewManager(ManagerDeps{
		DB:               dbm,
		ResolveCacheRoot: func() string { return dir },
		UsenetFetcher: func(context.Context) (ArticleFetcher, error) {
			return &mockNNTPFetcher{articles: articles}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)
	src, err := mgr.store.UpsertSource(ctx, StreamSource{
		MediaType: "movie", TitleID: titleID, Protocol: "usenet",
		ReleaseTitle: "Gaps.2026.1080p", SourceURI: "https://indexer.example/nzb/1", HealthStatus: "healthy",
	})
	if err != nil {
		t.Fatal(err)
	}

	sess, err := mgr.openUsenetSession(ctx, "feedfacefeedfacefeedfacefeedface", filepath.Join(dir, "cache"), mgr.Config(ctx),
		StartParams{UserID: 1, IsOwner: true, Source: src, NZBBytes: nzbXML, SkipHealthProbe: true})
	if err != nil {
		t.Fatalf("openUsenetSession: %v", err)
	}
	t.Cleanup(sess.Close)
	r, err := sess.OpenReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(r)
	_ = r.Close()
	if !errors.Is(err, ErrMissingArticles) {
		t.Fatalf("read err=%v; want ErrMissingArticles", err)
	}
	got, err := mgr.store.GetSource(ctx, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HealthStatus != "dead" {
		t.Errorf("source health = %q after playback ran out of articles; want dead", got.HealthStatus)
	}
}
