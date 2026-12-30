package api

import (
	"bytes"
	"context"
	"fmt"
	"hash/crc32"
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/ondemand"
)

// oneArticleFetcher serves the same article for every request; onFetch, when set, runs first.
type oneArticleFetcher struct {
	body    []byte
	onFetch func()
}

func (f *oneArticleFetcher) Stat(context.Context, string) (bool, error) { return true, nil }

func (f *oneArticleFetcher) FetchBody(context.Context, string) ([]byte, error) {
	if f.onFetch != nil {
		f.onFetch()
	}
	return f.body, nil
}

type kidStreamFixture struct {
	*cfFixture
	fetcher *oneArticleFetcher
	nzb     []byte
	titles  map[string]int64
	picks   map[string]int64
}

func newKidStreamFixture(t *testing.T) *kidStreamFixture {
	t.Helper()
	f := &kidStreamFixture{cfFixture: newCloudflareFixture(t), titles: map[string]int64{}, picks: map[string]int64{}}
	ctx := context.Background()

	data := bytes.Repeat([]byte{0x1a, 0x45, 0xdf, 0xa3}, 1024)
	encoded := make([]byte, len(data))
	for i, b := range data {
		encoded[i] = b + 42
	}
	var art bytes.Buffer
	fmt.Fprintf(&art, "=ybegin part=1 total=1 line=%d size=%d name=film.mkv\r\n=ypart begin=1 end=%d\r\n", len(data), len(data), len(data))
	art.Write(encoded)
	fmt.Fprintf(&art, "\r\n=yend size=%d part=1 pcrc32=%08x\r\n", len(data), crc32.ChecksumIEEE(data))
	f.fetcher = &oneArticleFetcher{body: art.Bytes()}
	f.nzb = []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><nzb><file subject="film.mkv"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="%d" number="1">p1@test.local</segment></segments></file></nzb>`, art.Len()))

	root := t.TempDir()
	mgr, err := ondemand.NewManager(ondemand.ManagerDeps{
		DB:               f.s.db,
		ResolveCacheRoot: func() string { return root },
		UsenetFetcher:    func(context.Context) (ondemand.ArticleFetcher, error) { return f.fetcher, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Shutdown)
	f.s.ondemand = mgr
	// The test stream is not a real film, so keep the installed ffprobe from inspecting it.
	t.Setenv("PATH", "")

	for i, name := range []string{"Removed Film", "Kept Film"} {
		tmdb := int64(9100 + i)
		var id int64
		if err := f.s.db.Main.QueryRowContext(ctx, `INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
			VALUES ('movie', ?, ?, 2008, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z') RETURNING id`, tmdb, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		pick, err := f.s.auth.AddKidsAllowlist(ctx, f.ids["kid"], "movie", tmdb, name, 2008, "", f.ids["owner"])
		if err != nil {
			t.Fatal(err)
		}
		f.titles[name], f.picks[name] = id, pick.ID
	}
	f.s.syncKidTitlesFromPicks(ctx, f.ids["kid"])
	return f
}

func (f *kidStreamFixture) stream(role, title string) (*ondemand.ActiveSession, error) {
	id := f.titles[title]
	return f.s.ondemand.OpenSession(context.Background(), ondemand.StartParams{
		UserID: f.ids[role], Username: role + "one", CanStream: true, SkipHealthProbe: true, NZBBytes: f.nzb,
		Source: ondemand.StreamSource{ID: id, MediaType: "movie", TitleID: id, Protocol: "usenet"},
	})
}

func (f *kidStreamFixture) mustStream(role, title string) string {
	f.t.Helper()
	sess, err := f.stream(role, title)
	if err != nil {
		f.t.Fatalf("open %s stream of %q: %v", role, title, err)
	}
	return sess.ID
}

func (f *kidStreamFixture) playing(id string) bool {
	_, err := f.s.ondemand.GetSessionAny(id)
	return err == nil
}

func (f *kidStreamFixture) remove(path string) {
	f.t.Helper()
	if rec := f.do(http.MethodDelete, path, "", "127.0.0.1:50000", f.owner, nil); rec.Code != http.StatusOK {
		f.t.Fatalf("DELETE %s = %d: %s", path, rec.Code, rec.Body.String())
	}
}

func TestRemovingAChildsTitleStopsItsStream(t *testing.T) {
	for _, list := range []string{"pick", "library title"} {
		t.Run(list, func(t *testing.T) {
			f := newKidStreamFixture(t)
			removed := f.mustStream("kid", "Removed Film")
			kept := f.mustStream("kid", "Kept Film")
			other := f.mustStream("member", "Removed Film")

			path := fmt.Sprintf("/api/v1/users/%d/allowlist/%d", f.ids["kid"], f.picks["Removed Film"])
			if list == "library title" {
				path = fmt.Sprintf("/api/v1/users/%d/title-allowlist/%d", f.ids["kid"], f.titles["Removed Film"])
			}
			f.remove(path)

			if f.playing(removed) {
				t.Error("the stream of the removed title keeps playing for the child")
			}
			if !f.playing(kept) {
				t.Error("the child's stream of a title still on the list was stopped")
			}
			if !f.playing(other) {
				t.Error("another account's stream of the same title was stopped")
			}
		})
	}
}

func TestRemovingAChildsTitleStopsAStreamStillOpening(t *testing.T) {
	f := newKidStreamFixture(t)
	removed := false
	f.fetcher.onFetch = func() {
		if !removed {
			removed = true
			f.remove(fmt.Sprintf("/api/v1/users/%d/allowlist/%d", f.ids["kid"], f.picks["Removed Film"]))
		}
	}
	if sess, err := f.stream("kid", "Removed Film"); err == nil {
		t.Fatalf("stream %s opened after its title was removed", sess.ID)
	}
	if !removed {
		t.Fatal("the title was never removed while the stream was opening")
	}
}

// The list only limits child accounts, so clearing an entry of another account stops nothing.
func TestRemovingATitleEntryOfANonChildStopsNothing(t *testing.T) {
	f := newKidStreamFixture(t)
	id := f.mustStream("member", "Kept Film")
	f.remove(fmt.Sprintf("/api/v1/users/%d/title-allowlist/%d", f.ids["member"], f.titles["Kept Film"]))
	if !f.playing(id) {
		t.Fatal("a member's stream was stopped by a change to a list that does not apply to members")
	}
}
