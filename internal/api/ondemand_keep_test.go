package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/importer"
	"github.com/vibarr/vibarr/internal/nntp/nntptest"
	"github.com/vibarr/vibarr/internal/ondemand"
)

const keptRelease = "Moon.2009.1080p.WEB-DL.H264-GRP"

type keepFixture struct {
	*cfFixture
	srv    *nntptest.Server
	media  string
	client downloads.ClientConfig
}

func newKeepFixture(t *testing.T) *keepFixture {
	t.Helper()
	f := &keepFixture{cfFixture: newCloudflareFixture(t), srv: nntptest.New()}
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	f.media = filepath.Join(dir, "media")
	for key, path := range map[string]string{"staging_dir": staging, "media_dir": f.media} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(path)
		f.exec("INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, ?, 't')", key, string(raw))
	}
	f.exec("INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'disk_floor_gb', '0', 't')")

	matroska := make([]byte, 32)
	copy(matroska, "\x1a\x45\xdf\xa3\x9f\x42\x82\x88matroska")
	copy(matroska[24:], "\x18\x53\x80\x67\xff")
	f.srv.User, f.srv.Pass = "user", "pass"
	f.srv.AddSet("moon", []nntptest.File{{Name: keptRelease + ".mkv", Size: importer.MinPlayableVideoBytes + 4096, SegSize: 64 << 10, Seed: 7, Prefix: matroska}})
	addr, err := f.srv.Start("127.0.0.1:0", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.s.downloads.SetNativeAllowLoopbackForTest(true)
	t.Cleanup(func() {
		f.s.ShutdownOnDemand()
		f.s.downloads.Close()
		f.srv.Close()
	})
	f.client, err = f.s.downloads.AddClient(context.Background(), downloads.AddClientInput{
		Name: "Built-In", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntp://" + addr + "?conns=2", Username: "user", Secret: "pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	// The test stream is not a real film, so keep the installed ffprobe from inspecting it.
	t.Setenv("PATH", "")
	return f
}

func (f *keepFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.s.db.Main.Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *keepFixture) insert(q string, args ...any) (id int64) {
	f.t.Helper()
	if err := f.s.db.Main.QueryRow(q+" RETURNING id", args...).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *keepFixture) title(mediaType string) int64 {
	return f.insert(`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
		VALUES (?, 17431, 'Moon', 2009, 1, 't', 't')`, mediaType)
}

func (f *keepFixture) slot(titleID int64, label, status string) int64 {
	return f.insert("INSERT INTO slots (title_id, label, status, created_at, updated_at) VALUES (?, ?, ?, 't', 't')", titleID, label, status)
}

// keep streams the release for the title as the owner and presses Download & Keep.
func (f *keepFixture) keep(src ondemand.StreamSource) (int, string) {
	f.t.Helper()
	src.Protocol, src.ReleaseTitle = "usenet", keptRelease
	sess, err := f.s.ondemand.OpenSession(context.Background(), ondemand.StartParams{
		UserID: f.ids["owner"], Username: "owner", IsOwner: true, SkipHealthProbe: true, NZBBytes: f.srv.NZB("moon", ""), Source: src,
	})
	if err != nil {
		f.t.Fatalf("open stream: %v", err)
	}
	rec := f.do(http.MethodPost, "/api/v1/ondemand/sessions/"+sess.ID+"/keep", "", "127.0.0.1:50000", f.owner, nil)
	return rec.Code, rec.Body.String()
}

func (f *keepFixture) status(table string, id int64) (status, path string) {
	f.t.Helper()
	if err := f.s.db.Main.QueryRow("SELECT status, file_path FROM "+table+" WHERE id = ?", id).Scan(&status, &path); err != nil {
		f.t.Fatal(err)
	}
	return status, path
}

func (f *keepFixture) downloadRows() int {
	f.t.Helper()
	var n int
	if err := f.s.db.Main.QueryRow("SELECT COUNT(*) FROM downloads").Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestKeptStreamReachesTheLibrary(t *testing.T) {
	f := newKeepFixture(t)
	ctx := context.Background()
	title := f.title("movie")
	have := f.slot(title, "4K", "available")
	want := f.slot(title, "1080p", "missing")

	code, body := f.keep(ondemand.StreamSource{MediaType: "movie", TitleID: title})
	if code != http.StatusOK {
		t.Fatalf("keep = %d %s", code, body)
	}
	if n := f.downloadRows(); n != 1 {
		t.Fatalf("keeping a stream recorded %d downloads, want 1", n)
	}
	var id, gotTitle, gotSlot, gotClient int64
	var ext string
	if err := f.s.db.Main.QueryRow("SELECT id, title_id, slot_id, client_id, external_id FROM downloads").Scan(&id, &gotTitle, &gotSlot, &gotClient, &ext); err != nil {
		t.Fatal(err)
	}
	if gotTitle != title || gotSlot != want || gotClient != f.client.ID || ext == "" {
		t.Fatalf("download record: title %d slot %d client %d job %q", gotTitle, gotSlot, gotClient, ext)
	}
	if !strings.Contains(body, fmt.Sprintf(`"download_id":%d`, id)) {
		t.Errorf("answer does not name download %d: %s", id, body)
	}
	if st, _ := f.status("slots", want); st != "grabbed" && st != "available" {
		t.Errorf("the version being kept is still %q, so it would be searched and downloaded again", st)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := f.s.importer.Sweep(ctx); err != nil && !errors.Is(err, importer.ErrSweepRunning) {
			t.Fatal(err)
		}
		if st, path := f.status("slots", want); st == "available" {
			if _, err := os.Stat(filepath.Join(f.media, filepath.FromSlash(path))); err != nil {
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(deadline) {
			d, _ := f.s.downloads.GetDownload(ctx, id)
			t.Fatalf("the kept film never reached the library: %+v", d)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st, path := f.status("slots", have); st != "available" || path != "" {
		t.Errorf("the other version changed to %q %q", st, path)
	}
}

func TestKeptEpisodeIsRecordedForItsEpisode(t *testing.T) {
	f := newKeepFixture(t)
	title := f.title("tv")
	ep := f.insert("INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, 1, 'Pilot', 'missing', 't', 't')", title)
	if code, body := f.keep(ondemand.StreamSource{MediaType: "tv", TitleID: title, EpisodeID: ep}); code != http.StatusOK {
		t.Fatalf("keep = %d %s", code, body)
	}
	var got int64
	if err := f.s.db.Main.QueryRow("SELECT COALESCE(MAX(episode_id), 0) FROM downloads").Scan(&got); err != nil || got != ep {
		t.Fatalf("download is recorded for episode %d, want %d (err %v)", got, ep, err)
	}
	if st, _ := f.status("episodes", ep); st == "missing" {
		t.Error("the episode being kept is still missing, so it would be searched and downloaded again")
	}
}

func TestKeepNeverReplacesAFileInTheLibrary(t *testing.T) {
	f := newKeepFixture(t)
	title := f.title("movie")
	f.slot(title, "1080p", "available")
	code, body := f.keep(ondemand.StreamSource{MediaType: "movie", TitleID: title})
	if code != http.StatusConflict || !strings.Contains(body, "already") {
		t.Errorf("keep of a movie that has its file = %d %s, want 409 with the reason", code, body)
	}
	if n := f.downloadRows(); n != 0 {
		t.Errorf("%d downloads were started for a movie that has its file", n)
	}
	if q := f.s.downloads.NativeEngineRunning(); q {
		t.Error("the downloader was started for a refused release")
	}
}
