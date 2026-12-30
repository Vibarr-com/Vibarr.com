package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/exchange"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

// CatalogMediaForTest gives every video under dir its own title row, as an import would.
func CatalogMediaForTest(t *testing.T, main *sql.DB, dir string) {
	t.Helper()
	files, err := player.ScanLibraryAllowed(dir, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := main.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, f := range files {
		p := scanner.ParseFilename(f.Name, f.SizeBytes)
		kind := "movie"
		if p.Kind == scanner.KindEpisode {
			kind = "tv"
		}
		var id int64
		if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES (?, ?, ?, 'now', 'now') RETURNING id", kind, p.Title, p.Year).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if kind == "tv" {
			_, err = tx.Exec("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, created_at, updated_at) VALUES (?, ?, ?, 'available', ?, 'now', 'now')", id, p.Season, p.Episode, f.RelPath)
		} else {
			_, err = tx.Exec("INSERT INTO slots (title_id, label, status, file_path, created_at, updated_at) VALUES (?, 'Main', 'available', ?, 'now', 'now')", id, f.RelPath)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func setMediaDirForTest(t *testing.T, srv *Server, root string) {
	t.Helper()
	raw, _ := json.Marshal(root)
	if _, err := srv.db.Main.Exec(
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, 'now') ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json",
		string(raw)); err != nil {
		t.Fatal(err)
	}
}

func writeVideoForTest(t *testing.T, root, rel string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("VIDEO "+rel), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pairedPeerForTest registers a peer that may see movies and shows, and returns its access token.
func pairedPeerForTest(t *testing.T, srv *Server) string {
	t.Helper()
	ctx := context.Background()
	created, err := srv.exchange.CreatePass(ctx, exchange.CreatePassInput{ServerURL: "https://films.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	pass, err := exchange.DecodePass(created.PassCode)
	if err != nil {
		t.Fatal(err)
	}
	paired, err := srv.exchange.RedeemPass(ctx, exchange.RedeemRequest{Token: pass.Token, PeerUUID: "peer-uuid", PeerName: "Friend", ProtocolVersion: exchange.ProtocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	return paired.AccessToken
}

// Home videos, saved creator videos and other files that were never imported stay private, also
// when they lie in the same folder as an imported film.
func TestPeerSeesOnlyImportedFiles(t *testing.T) {
	srv := newInternalTestServer(t)
	root := t.TempDir()
	setMediaDirForTest(t, srv, root)
	const film = "Videos/Arrival (2016).mkv"
	writeVideoForTest(t, root, film)
	CatalogMediaForTest(t, srv.db.Main, root)
	private := []string{
		"Videos/Birthday.mp4",
		"Home Videos/Anna first bath.mp4",
		"Creators/chan/2026-01-02 - Clip [abc].mkv",
		"Home Videos/Trip S01E01.mp4",
	}
	for _, rel := range private {
		writeVideoForTest(t, root, rel)
	}
	token := pairedPeerForTest(t, srv)
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := get("/api/v1/exchange/v1/catalog")
	var cat exchange.RemoteCatalog
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("catalog = %d %s", rec.Code, rec.Body)
	}
	if len(cat.Items) != 1 || cat.Items[0].Name != "Arrival (2016).mkv" {
		t.Errorf("peer sees %+v, want only the imported film", cat.Items)
	}
	hash, err := srv.exchange.NewItemIDHasher(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rec := get("/api/v1/exchange/v1/stream?item=" + hash(film)); rec.Code != http.StatusOK {
		t.Errorf("stream of the imported film = %d, want 200", rec.Code)
	}
	for _, rel := range private {
		if rec := get("/api/v1/exchange/v1/stream?item=" + hash(rel)); rec.Code != http.StatusNotFound {
			t.Errorf("stream of %q = %d, want 404", rel, rec.Code)
		}
	}
}

// A library with more than 1000 movies must still offer its TV episodes to a TV-only peer, and
// every file to a peer that was granted both.
func TestPeerCatalogCoversLargeLibrary(t *testing.T) {
	srv := newInternalTestServer(t)
	root := t.TempDir()
	movies := filepath.Join(root, "Movies")
	if err := os.MkdirAll(movies, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1001; i++ {
		name := fmt.Sprintf("Film Number %04d (2001).mkv", i)
		if err := os.WriteFile(filepath.Join(movies, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tv := filepath.Join(root, "TV", "Some Show", "Season 01")
	if err := os.MkdirAll(tv, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("Some.Show.S01E%02d.mkv", i)
		if err := os.WriteFile(filepath.Join(tv, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setMediaDirForTest(t, srv, root)
	CatalogMediaForTest(t, srv.db.Main, root)
	req := httptest.NewRequest("GET", "http://127.0.0.1:9705/api/v1/exchange/v1/catalog", nil)

	tvOnly, _, _, err := srv.scanAllowedPeerLibrary(context.Background(), req, exchange.Peer{ShareTV: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(tvOnly) != 3 {
		t.Errorf("TV-only peer should see the 3 episodes, got %d items", len(tvOnly))
	}
	both, _, _, err := srv.scanAllowedPeerLibrary(context.Background(), req, exchange.Peer{ShareTV: true, ShareMovies: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(both) != 1004 {
		t.Errorf("peer with both shares should see all 1004 files, got %d", len(both))
	}
}

// Items with long descriptions must not push the catalog past the size a paired server reads.
func TestPeerCatalogStaysWithinSizeLimit(t *testing.T) {
	long := strings.Repeat("\u3042", 1200)
	scanned := make([]localPeerMedia, 4000)
	for i := range scanned {
		scanned[i].Item = exchange.RemoteItem{
			ItemID:    fmt.Sprintf("item-%04d", i),
			Name:      "Show.S01E01.mkv",
			MediaType: "tv",
			Title:     "Show",
			Overview:  long,
		}
	}
	items := fitPeerCatalog(scanned)
	raw, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 10<<20 {
		t.Fatalf("catalog is %d bytes, more than the 10 MiB a paired server reads", len(raw))
	}
	if len(items) < 2000 || len(items) >= len(scanned) {
		t.Fatalf("kept %d of %d items, want as many as fit", len(items), len(scanned))
	}
	if items[0].ItemID != "item-0000" {
		t.Fatalf("first item = %q, want the leading items kept in order", items[0].ItemID)
	}

	small := make([]localPeerMedia, peerCatalogMaxItems+3)
	for i := range small {
		small[i].Item = exchange.RemoteItem{ItemID: fmt.Sprintf("m-%d", i), Name: "Film.mkv", MediaType: "movie"}
	}
	if got := len(fitPeerCatalog(small)); got != peerCatalogMaxItems {
		t.Fatalf("kept %d small items, want %d", got, peerCatalogMaxItems)
	}
}

// Every seek of a paired viewer asks for the same file again, so a file the library index already
// knows is found there instead of by reading the whole library folder.
func TestPeerStreamAndSubtitleUseLibraryIndex(t *testing.T) {
	srv := newInternalTestServer(t)
	root := t.TempDir()
	setMediaDirForTest(t, srv, root)
	const film = "Movies/Arrival (2016)/Arrival (2016).mkv"
	writeVideoForTest(t, root, film)
	CatalogMediaForTest(t, srv.db.Main, root)
	const private = "Movies/Arrival (2016)/Birthday.mkv"
	writeVideoForTest(t, root, private)
	if err := os.WriteFile(filepath.Join(root, "Movies", "Arrival (2016)", "Arrival (2016).en.srt"), []byte("1\n00:00:01,000 --> 00:00:04,000\nHello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	token := pairedPeerForTest(t, srv)
	get := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	hash, err := srv.exchange.NewItemIDHasher(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stream := "/api/v1/exchange/v1/stream?item="
	subtitle := "/api/v1/exchange/v1/subtitle?sub=0&item="
	if a, b := get(stream+hash(film)), get(subtitle+hash(film)); a != http.StatusOK || b != http.StatusOK {
		t.Fatalf("before the index knows the film: stream %d, subtitle %d, want 200", a, b)
	}

	for _, rel := range []string{film, private} {
		srv.upsertPersistedWatchTarget(ctx, hash(rel), "", player.MediaFile{RelPath: rel, MediaType: "movie"})
	}
	before := srv.watchPersistedHits.Load()
	if a, b := get(stream+hash(film)), get(subtitle+hash(film)); a != http.StatusOK || b != http.StatusOK {
		t.Fatalf("indexed film: stream %d, subtitle %d, want 200", a, b)
	}
	if got := srv.watchPersistedHits.Load() - before; got != 2 {
		t.Errorf("index answered %d of 2 requests", got)
	}
	if a, b := get(stream+hash(private)), get(subtitle+hash(private)); a != http.StatusNotFound || b != http.StatusNotFound {
		t.Errorf("indexed file that was never imported: stream %d, subtitle %d, want 404", a, b)
	}
	if _, err := srv.db.Main.Exec("UPDATE exchange_peers SET share_movies = 0"); err != nil {
		t.Fatal(err)
	}
	if a, b := get(stream+hash(film)), get(subtitle+hash(film)); a != http.StatusNotFound || b != http.StatusNotFound {
		t.Errorf("movies no longer shared: stream %d, subtitle %d, want 404", a, b)
	}
}
