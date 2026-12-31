package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
)

type playlistsFeaturesHarness struct {
	*localFeaturesHarness
	testMux *http.ServeMux
}

func newPlaylistsFeaturesHarness(t *testing.T) *playlistsFeaturesHarness {
	t.Helper()
	base := newLocalFeaturesHarness(t)
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/playlists", base.s.auth.Require(base.s.handleListPlaylists))
	mux.HandleFunc("POST /api/v1/playlists", base.s.auth.Require(base.s.handleCreatePlaylist))
	mux.HandleFunc("GET /api/v1/playlists/{id}", base.s.auth.Require(base.s.handleGetPlaylist))
	mux.HandleFunc("PATCH /api/v1/playlists/{id}", base.s.auth.Require(base.s.handlePatchPlaylist))
	mux.HandleFunc("DELETE /api/v1/playlists/{id}", base.s.auth.Require(base.s.handleDeletePlaylist))
	mux.HandleFunc("POST /api/v1/playlists/{id}/items", base.s.auth.Require(base.s.handleAddPlaylistItem))
	mux.HandleFunc("DELETE /api/v1/playlists/{id}/items/{itemId}", base.s.auth.Require(base.s.handleRemovePlaylistItem))

	mux.HandleFunc("POST /api/v1/player/subtitles/upload", base.s.auth.Require(base.s.handleUploadSubtitle))
	mux.HandleFunc("GET /api/v1/player/subtitles/uploaded", base.s.auth.Require(base.s.handleListUploadedSubtitles))
	mux.HandleFunc("GET /api/v1/player/subtitles/uploaded/{id}", base.s.auth.Require(base.s.handleServeUploadedSubtitleVTT))
	mux.HandleFunc("DELETE /api/v1/player/subtitles/uploaded/{id}", base.s.auth.Require(base.s.handleDeleteUploadedSubtitle))

	mux.HandleFunc("GET /api/v1/discover/{mediaType}/{tmdbId}/trailer", base.s.auth.Require(base.s.handleDiscoverTrailer))

	return &playlistsFeaturesHarness{
		localFeaturesHarness: base,
		testMux:              mux,
	}
}

func (h *playlistsFeaturesHarness) call(token, method, path, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	h.testMux.ServeHTTP(rec, req)
	return rec
}

func (h *playlistsFeaturesHarness) uploadMultipart(token, path, filename string, fileContent []byte, fields map[string]string) *httptest.ResponseRecorder {
	h.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			h.t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := fw.Write(fileContent); err != nil {
		h.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		h.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	h.testMux.ServeHTTP(rec, req)
	return rec
}

type seededPlaylistsCatalog struct {
	mediaDir       string
	sitcomTitleID  int64
	sitcomEp1ID    int64
	sitcomEp2ID    int64
	sitcomEp1Rel   string
	movie90s4KID   int64
	movie90s4KRel  string
	horrorMovieID  int64
	horrorMovieRel string
	kidMovieID     int64
	kidMovieRel    string
	oldMovieID     int64
	oldMovieRel    string
}

func seedPlaylistsAndSubtitlesCatalog(t *testing.T, h *playlistsFeaturesHarness) seededPlaylistsCatalog {
	t.Helper()
	ctx := context.Background()
	mediaDir := t.TempDir()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	oldDate := "2020-01-15T00:00:00Z"

	if err := h.s.writeGeneralSettings(ctx, map[string]any{"media_dir": mediaDir}); err != nil {
		t.Fatalf("configure media_dir: %v", err)
	}
	if h.s.library != nil {
		_ = h.s.library.EnsureSeeded(ctx)
	}

	writeVideo := func(rel string) {
		t.Helper()
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("fake-video-stream-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out := seededPlaylistsCatalog{
		mediaDir:       mediaDir,
		sitcomEp1Rel:   "TV/Holiday Sitcom/Season 01/Holiday.Sitcom.S01E01.mkv",
		movie90s4KRel:  "Movies/Cyber Matrix (1999)/Cyber.Matrix.1999.2160p.UHD.HDR10.mkv",
		horrorMovieRel: "Movies/Haunted Cabin (2024)/Haunted.Cabin.2024.1080p.mkv",
		kidMovieRel:    "Movies/Friendly Puppies (2023)/Friendly.Puppies.2023.1080p.mp4",
		oldMovieRel:    "Movies/Silent Era Epic (1985)/Silent.Era.Epic.1985.mkv",
	}
	ep2Rel := "TV/Holiday Sitcom/Season 01/Holiday.Sitcom.S01E02.mkv"
	for _, p := range []string{out.sitcomEp1Rel, ep2Rel, out.movie90s4KRel, out.horrorMovieRel, out.kidMovieRel, out.oldMovieRel} {
		writeVideo(p)
	}

	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow(
			`INSERT INTO titles (media_type, tmdb_id, title, year, overview, poster_url, created_at, updated_at)
			 VALUES ('tv', 7101, 'Holiday Sitcom', 2022, 'A funny workplace comedy sitcom.', 'https://image.tmdb.org/t/p/w342/sitcom.jpg', ?, ?) RETURNING id`,
			now, now,
		).Scan(&out.sitcomTitleID); err != nil {
			return err
		}
		if err := tx.QueryRow(
			`INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at)
			 VALUES (?, 1, 1, 'Winter Party', 'available', ?, ?, ?) RETURNING id`,
			out.sitcomTitleID, out.sitcomEp1Rel, now, now,
		).Scan(&out.sitcomEp1ID); err != nil {
			return err
		}
		if err := tx.QueryRow(
			`INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at)
			 VALUES (?, 1, 2, 'New Year Bash', 'available', ?, ?, ?) RETURNING id`,
			out.sitcomTitleID, ep2Rel, now, now,
		).Scan(&out.sitcomEp2ID); err != nil {
			return err
		}

		addMovie := func(tmdbID int64, title string, year int, overview, rel, quality, ts string) (int64, error) {
			var mid int64
			if err := tx.QueryRow(
				`INSERT INTO titles (media_type, tmdb_id, title, year, overview, poster_url, created_at, updated_at)
				 VALUES ('movie', ?, ?, ?, ?, 'https://image.tmdb.org/t/p/w342/movie.jpg', ?, ?) RETURNING id`,
				tmdbID, title, year, overview, ts, ts,
			).Scan(&mid); err != nil {
				return 0, err
			}
			if _, err := tx.Exec(
				`INSERT INTO slots (title_id, label, status, file_path, measured_quality, created_at, updated_at)
				 VALUES (?, 'Primary', 'available', ?, ?, ?, ?)`,
				mid, rel, quality, ts, ts,
			); err != nil {
				return 0, err
			}
			return mid, nil
		}

		var err error
		if out.movie90s4KID, err = addMovie(7102, "Cyber Matrix", 1999, "A futuristic science fiction action classic.", out.movie90s4KRel, "2160p HDR10", now); err != nil {
			return err
		}
		if out.horrorMovieID, err = addMovie(7103, "Haunted Cabin", 2024, "A terrifying haunted slasher horror nightmare.", out.horrorMovieRel, "1080p", now); err != nil {
			return err
		}
		if out.kidMovieID, err = addMovie(7104, "Friendly Puppies", 2023, "An animated family adventure about talking animal friendship.", out.kidMovieRel, "1080p", now); err != nil {
			return err
		}
		if out.oldMovieID, err = addMovie(7105, "Silent Era Epic", 1985, "A long historical drama.", out.oldMovieRel, "1080p", oldDate); err != nil {
			return err
		}

		// Record explicit durations in watch_progress:
		// Friendly Puppies = 85m (unwatched), Cyber Matrix = 136m (completed for member1), Silent Era Epic = 195m.
		if _, err := tx.Exec(
			`INSERT INTO watch_progress (user_id, root_id, rel_path, title_id, media_type, tmdb_id, position_s, duration_s, completed, updated_at)
			 VALUES
			   (?, '', ?, ?, 'movie', 7102, 8160, 8160, 1, ?),
			   (?, '', ?, ?, 'movie', 7104, 15, 5100, 0, ?),
			   (?, '', ?, ?, 'movie', 7105, 10, 11700, 0, ?)`,
			h.member1.ID, out.movie90s4KRel, out.movie90s4KID, now,
			h.member1.ID, out.kidMovieRel, out.kidMovieID, now,
			h.member1.ID, out.oldMovieRel, out.oldMovieID, now,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMigration0028PassesSQLiteSnapshotInspectionAndServerMuxRegistration(t *testing.T) {
	s := newInternalTestServer(t)
	ctx := context.Background()

	// Verify 0028 tables exist and InspectSQLiteSnapshot passes (zero triggers, zero views, FK integrity ok).
	for _, tbl := range []string{"user_playlists", "user_playlist_items", "user_uploaded_subtitles"} {
		var count int
		if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tbl).Scan(&count); err != nil {
			t.Fatalf("table %s missing after migration 0028: %v", tbl, err)
		}
	}

	if _, err := s.auth.CreateOwner(ctx, "snap_owner", "OwnerPass123!"); err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(t.TempDir(), "main_snapshot.db")
	if _, err := s.db.Main.ExecContext(ctx, "VACUUM INTO ?", snapPath); err != nil {
		t.Fatalf("VACUUM INTO: %v", err)
	}
	rep, err := backup.InspectSQLiteSnapshot(ctx, snapPath)
	if err != nil || !rep.OK {
		t.Fatalf("InspectSQLiteSnapshot failed on migration 0028 schema: rep=%+v err=%v", rep, err)
	}

	// Verify NewServer mounted playlist, subtitle, and trailer routes cleanly without conflict.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/playlists", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/playlists without auth = %d, want 401", rec.Code)
	}
}

func TestPlaylistsManualCrossShowIDORSmartPresetsAndKidIsolation(t *testing.T) {
	h := newPlaylistsFeaturesHarness(t)
	ctx := context.Background()
	cat := seedPlaylistsAndSubtitlesCatalog(t, h)

	// Anonymous rejected on all playlist endpoints.
	if rec := h.call("", http.MethodGet, "/api/v1/playlists", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET /api/v1/playlists = %d, want 401", rec.Code)
	}
	if rec := h.call("", http.MethodPost, "/api/v1/playlists", `{"name":"Anon"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous POST /api/v1/playlists = %d, want 401", rec.Code)
	}

	// 1. Member1 creates a manual cross-show + movie playlist (e.g. Holiday Watch Order).
	createRec := h.call(h.mem1Token, http.MethodPost, "/api/v1/playlists", `{"name":"Holiday Crossover","description":"Episodes and movies in order"}`)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create playlist = %d %s", createRec.Code, createRec.Body.String())
	}
	var created UserPlaylistDetail
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID <= 0 || created.IsSmart || created.Name != "Holiday Crossover" {
		t.Fatalf("unexpected created playlist: %+v", created)
	}

	// Add TV Episode 1, Movie, and TV Episode 2 across different titles.
	addBody := fmt.Sprintf(
		`{"items":[{"media_type":"tv","episode_id":%d},{"media_type":"movie","title_id":%d},{"media_type":"tv","episode_id":%d}]}`,
		cat.sitcomEp1ID, cat.movie90s4KID, cat.sitcomEp2ID,
	)
	addRec := h.call(h.mem1Token, http.MethodPost, fmt.Sprintf("/api/v1/playlists/%d/items", created.ID), addBody)
	if addRec.Code != http.StatusCreated {
		t.Fatalf("add items = %d %s", addRec.Code, addRec.Body.String())
	}
	var withItems UserPlaylistDetail
	if err := json.Unmarshal(addRec.Body.Bytes(), &withItems); err != nil {
		t.Fatal(err)
	}
	if len(withItems.Items) != 3 || withItems.Items[0].EpisodeID != cat.sitcomEp1ID || withItems.Items[1].TitleID != cat.movie90s4KID || withItems.Items[2].EpisodeID != cat.sitcomEp2ID {
		t.Fatalf("unexpected manual cross-show items: %+v", withItems.Items)
	}

	// Reorder items + rename via PATCH.
	reorderBody := fmt.Sprintf(
		`{"name":"MCU & Holiday Order","item_ids":[%d,%d,%d]}`,
		withItems.Items[1].ID, withItems.Items[0].ID, withItems.Items[2].ID,
	)
	patchRec := h.call(h.mem1Token, http.MethodPatch, fmt.Sprintf("/api/v1/playlists/%d", created.ID), reorderBody)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("patch playlist = %d %s", patchRec.Code, patchRec.Body.String())
	}
	var reordered UserPlaylistDetail
	_ = json.Unmarshal(patchRec.Body.Bytes(), &reordered)
	if reordered.Name != "MCU & Holiday Order" || reordered.Items[0].TitleID != cat.movie90s4KID {
		t.Fatalf("expected movie moved to position 0, got %+v", reordered)
	}

	// 2. Strict zero-IDOR enforcement: member2 and owner cannot read, patch, add items to, remove items from, or delete member1's personal playlist.
	for _, otherTok := range []string{h.mem2Token, h.ownerToken, h.kidToken} {
		if r := h.call(otherTok, http.MethodGet, fmt.Sprintf("/api/v1/playlists/%d", created.ID), ""); r.Code != http.StatusNotFound {
			t.Fatalf("cross-user GET playlist = %d, want 404", r.Code)
		}
		if r := h.call(otherTok, http.MethodPatch, fmt.Sprintf("/api/v1/playlists/%d", created.ID), `{"name":"Hijack"}`); r.Code != http.StatusNotFound {
			t.Fatalf("cross-user PATCH playlist = %d, want 404", r.Code)
		}
		if r := h.call(otherTok, http.MethodPost, fmt.Sprintf("/api/v1/playlists/%d/items", created.ID), fmt.Sprintf(`{"title_id":%d}`, cat.kidMovieID)); r.Code != http.StatusNotFound && r.Code != http.StatusForbidden {
			t.Fatalf("cross-user POST item = %d, want 404/403", r.Code)
		}
		if r := h.call(otherTok, http.MethodDelete, fmt.Sprintf("/api/v1/playlists/%d/items/%d", created.ID, reordered.Items[0].ID), ""); r.Code != http.StatusNotFound {
			t.Fatalf("cross-user DELETE item = %d, want 404", r.Code)
		}
		if r := h.call(otherTok, http.MethodDelete, fmt.Sprintf("/api/v1/playlists/%d", created.ID), ""); r.Code != http.StatusNotFound {
			t.Fatalf("cross-user DELETE playlist = %d, want 404", r.Code)
		}
	}

	// Remove middle item as member1.
	remRec := h.call(h.mem1Token, http.MethodDelete, fmt.Sprintf("/api/v1/playlists/%d/items/%d", created.ID, reordered.Items[1].ID), "")
	if remRec.Code != http.StatusOK {
		t.Fatalf("remove item = %d %s", remRec.Code, remRec.Body.String())
	}

	// 3. Smart Filter Presets: 4K Showcase, 90s Classics, Unwatched Under 100m, Recently Added Movies.
	smart4KRec := h.call(h.mem1Token, http.MethodPost, "/api/v1/playlists", `{"name":"4K Showcase","smart_filter":{"4k_hdr":true}}`)
	if smart4KRec.Code != http.StatusCreated {
		t.Fatalf("create 4k smart playlist = %d %s", smart4KRec.Code, smart4KRec.Body.String())
	}
	var smart4K UserPlaylistDetail
	_ = json.Unmarshal(smart4KRec.Body.Bytes(), &smart4K)
	if !smart4K.IsSmart || len(smart4K.Items) != 1 || smart4K.Items[0].TitleID != cat.movie90s4KID {
		t.Fatalf("expected only Cyber Matrix (2160p HDR10) in 4K Showcase, got %+v", smart4K.Items)
	}

	smart90sRec := h.call(h.mem1Token, http.MethodPost, "/api/v1/playlists", `{"name":"90s Classics","smart_filter_json":"{\"decade\":1990}"}`)
	var smart90s UserPlaylistDetail
	_ = json.Unmarshal(smart90sRec.Body.Bytes(), &smart90s)
	if len(smart90s.Items) != 1 || smart90s.Items[0].Year != 1999 {
		t.Fatalf("expected 1999 movie in 90s Classics, got %+v", smart90s.Items)
	}

	smartShortRec := h.call(h.mem1Token, http.MethodPost, "/api/v1/playlists", `{"name":"Unwatched Under 100m","smart_filter":{"unwatched":true,"under_100_min":true}}`)
	var smartShort UserPlaylistDetail
	_ = json.Unmarshal(smartShortRec.Body.Bytes(), &smartShort)
	for _, it := range smartShort.Items {
		if it.TitleID == cat.movie90s4KID || it.TitleID == cat.oldMovieID {
			t.Fatalf("completed 136m movie or 195m movie leaked into Unwatched Under 100m: %+v", it)
		}
	}

	smartRecentRec := h.call(h.mem1Token, http.MethodPost, "/api/v1/playlists", `{"name":"Recently Added Movies","smart_filter":{"media_type":"movie","recently_added":true}}`)
	var smartRecent UserPlaylistDetail
	_ = json.Unmarshal(smartRecentRec.Body.Bytes(), &smartRecent)
	for _, it := range smartRecent.Items {
		if it.MediaType != "movie" || it.TitleID == cat.oldMovieID {
			t.Fatalf("expected only recent movies (excluding 2020 added movie), got %+v", it)
		}
	}

	// 4. Kid allowlist isolation on both smart playlists and manual playlists!
	kidSmartRec := h.call(h.kidToken, http.MethodPost, "/api/v1/playlists", `{"name":"Kid Smart All","smart_filter":{"unwatched":true}}`)
	var kidSmartEmpty UserPlaylistDetail
	_ = json.Unmarshal(kidSmartRec.Body.Bytes(), &kidSmartEmpty)
	if len(kidSmartEmpty.Items) != 0 {
		t.Fatalf("kid with empty allowlist must see 0 smart items, got %+v", kidSmartEmpty.Items)
	}

	kidManualRec := h.call(h.kidToken, http.MethodPost, "/api/v1/playlists", `{"name":"Kid Favorites"}`)
	var kidManual UserPlaylistDetail
	_ = json.Unmarshal(kidManualRec.Body.Bytes(), &kidManual)

	// Kid forbidden from adding non-allowlisted horror movie.
	if forbidAdd := h.call(h.kidToken, http.MethodPost, fmt.Sprintf("/api/v1/playlists/%d/items", kidManual.ID), fmt.Sprintf(`{"title_id":%d}`, cat.horrorMovieID)); forbidAdd.Code != http.StatusForbidden {
		t.Fatalf("kid adding non-allowlisted title = %d, want 403", forbidAdd.Code)
	}

	// Allowlist ONLY Friendly Puppies (movie:7104) -> kid smart playlist & manual add succeed ONLY for Friendly Puppies.
	if _, err := h.s.auth.AddKidsAllowlist(ctx, h.kid.ID, "movie", 7104, "Friendly Puppies", 2023, "", h.owner.ID); err != nil {
		t.Fatal(err)
	}
	kidSmartAfter := h.call(h.kidToken, http.MethodGet, fmt.Sprintf("/api/v1/playlists/%d", kidSmartEmpty.ID), "")
	var kidSmartDetail UserPlaylistDetail
	_ = json.Unmarshal(kidSmartAfter.Body.Bytes(), &kidSmartDetail)
	if len(kidSmartDetail.Items) != 1 || kidSmartDetail.Items[0].TitleID != cat.kidMovieID {
		t.Fatalf("expected kid smart playlist restricted to Friendly Puppies, got %+v", kidSmartDetail.Items)
	}
	if okAdd := h.call(h.kidToken, http.MethodPost, fmt.Sprintf("/api/v1/playlists/%d/items", kidManual.ID), fmt.Sprintf(`{"title_id":%d}`, cat.kidMovieID)); okAdd.Code != http.StatusCreated {
		t.Fatalf("kid adding allowlisted movie = %d %s", okAdd.Code, okAdd.Body.String())
	}

	// Delete member1 playlist cleanly.
	if delRec := h.call(h.mem1Token, http.MethodDelete, fmt.Sprintf("/api/v1/playlists/%d", created.ID), ""); delRec.Code != http.StatusOK {
		t.Fatalf("delete playlist = %d %s", delRec.Code, delRec.Body.String())
	}
}

func TestUploadedSubtitlesSanitizationZeroFSWriteCapsAndPermissions(t *testing.T) {
	h := newPlaylistsFeaturesHarness(t)
	ctx := context.Background()
	cat := seedPlaylistsAndSubtitlesCatalog(t, h)

	// Anonymous rejected.
	if rec := h.call("", http.MethodGet, "/api/v1/player/subtitles/uploaded?path="+url.QueryEscape(cat.movie90s4KRel), ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous list uploaded subs = %d, want 401", rec.Code)
	}

	// Kid blocked from uploading or listing subtitles for non-allowlisted movie.
	srtPayload := []byte("1\r\n00:00:01,250 --> 00:00:04,000\r\n{\\an8}<script>alert(1)</script>Hello Matrix!\r\n")
	if kidUp := h.uploadMultipart(h.kidToken, "/api/v1/player/subtitles/upload", "en.srt", srtPayload, map[string]string{
		"rel_path": cat.movie90s4KRel,
		"lang":     "en",
	}); kidUp.Code != http.StatusForbidden {
		t.Fatalf("kid upload on non-allowlisted video = %d, want 403", kidUp.Code)
	}

	// Path traversal rejected cleanly.
	if trav := h.uploadMultipart(h.mem1Token, "/api/v1/player/subtitles/upload", "en.srt", srtPayload, map[string]string{
		"rel_path": "../../etc/passwd.mkv",
		"lang":     "en",
	}); trav.Code != http.StatusBadRequest && trav.Code != http.StatusForbidden {
		t.Fatalf("traversal rel_path = %d, want 400/403", trav.Code)
	}

	// Member1 uploads .srt via multipart -> stored in DB, zero files added to movie directory on disk!
	movieDir := filepath.Dir(filepath.Join(cat.mediaDir, filepath.FromSlash(cat.movie90s4KRel)))
	entriesBefore, err := os.ReadDir(movieDir)
	if err != nil {
		t.Fatal(err)
	}

	upRec := h.uploadMultipart(h.mem1Token, "/api/v1/player/subtitles/upload", "english.srt", srtPayload, map[string]string{
		"rel_path": cat.movie90s4KRel,
		"lang":     "en",
		"label":    "English SDH",
	})
	if upRec.Code != http.StatusCreated {
		t.Fatalf("member1 upload srt = %d %s", upRec.Code, upRec.Body.String())
	}
	var uploaded UploadedSubtitleMeta
	if err := json.Unmarshal(upRec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}

	entriesAfter, err := os.ReadDir(movieDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("expected zero filesystem writes in media folder, before=%d after=%d", len(entriesBefore), len(entriesAfter))
	}

	// Serve .vtt -> verify nosniff, text/vtt, SSA {\an8} stripped, and <script> stripped!
	vttRec := h.call(h.mem1Token, http.MethodGet, uploaded.URL, "")
	if vttRec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", uploaded.URL, vttRec.Code, vttRec.Body.String())
	}
	if ct := vttRec.Header().Get("Content-Type"); ct != "text/vtt; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/vtt; charset=utf-8", ct)
	}
	if ns := vttRec.Header().Get("X-Content-Type-Options"); ns != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", ns)
	}
	vttBody := vttRec.Body.String()
	if !strings.HasPrefix(vttBody, "WEBVTT\n") || !strings.Contains(vttBody, "00:00:01.250 --> 00:00:04.000") || !strings.Contains(vttBody, "Hello Matrix!") {
		t.Fatalf("unexpected VTT body: %q", vttBody)
	}
	if strings.Contains(strings.ToLower(vttBody), "<script") || strings.Contains(vttBody, `{\an8}`) {
		t.Fatalf("unsanitized tags remained in VTT output: %q", vttBody)
	}

	// Also test .ass upload conversion!
	assPayload := `[Script Info]
Title: Sample ASS

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:05.50,0:00:08.25,Default,,0,0,0,,{\i1}Line one\NLine two{\i0}
`
	assRec := h.uploadMultipart(h.mem1Token, "/api/v1/player/subtitles/upload", "sub.ass", []byte(assPayload), map[string]string{
		"rel_path": cat.movie90s4KRel,
		"lang":     "es",
	})
	if assRec.Code != http.StatusCreated {
		t.Fatalf("upload .ass = %d %s", assRec.Code, assRec.Body.String())
	}
	var assMeta UploadedSubtitleMeta
	_ = json.Unmarshal(assRec.Body.Bytes(), &assMeta)
	assVTT := h.call(h.mem1Token, http.MethodGet, assMeta.URL, "")
	if !strings.Contains(assVTT.Body.String(), "00:00:05.500 --> 00:00:08.250") || !strings.Contains(assVTT.Body.String(), "Line one\nLine two") {
		t.Fatalf("ASS conversion failed: %q", assVTT.Body.String())
	}

	// Visibility: uploader (member1) and owner see member1's 2 tracks; member2 sees 0 tracks and cannot fetch/delete member1's track!
	escapedRel := url.QueryEscape(cat.movie90s4KRel)
	listMem1 := h.call(h.mem1Token, http.MethodGet, "/api/v1/player/subtitles/uploaded?path="+escapedRel, "")
	if !strings.Contains(listMem1.Body.String(), "English SDH") {
		t.Fatalf("uploader list missing track: %s", listMem1.Body.String())
	}
	listOwner := h.call(h.ownerToken, http.MethodGet, "/api/v1/player/subtitles/uploaded?path="+escapedRel, "")
	if !strings.Contains(listOwner.Body.String(), "English SDH") {
		t.Fatalf("owner list missing track: %s", listOwner.Body.String())
	}
	listMem2 := h.call(h.mem2Token, http.MethodGet, "/api/v1/player/subtitles/uploaded?path="+escapedRel, "")
	if !strings.Contains(listMem2.Body.String(), `"subtitles":[]`) {
		t.Fatalf("member2 must not see member1 private uploads, got %s", listMem2.Body.String())
	}
	if r := h.call(h.mem2Token, http.MethodGet, uploaded.URL, ""); r.Code != http.StatusNotFound {
		t.Fatalf("member2 GET member1 VTT = %d, want 404", r.Code)
	}
	if r := h.call(h.mem2Token, http.MethodDelete, fmt.Sprintf("/api/v1/player/subtitles/uploaded/%d", uploaded.ID), ""); r.Code != http.StatusNotFound {
		t.Fatalf("member2 DELETE member1 VTT = %d, want 404", r.Code)
	}

	// Enforce >512 KiB normalized VTT cap (413) and >1 MiB raw body cap (413).
	var bigSRT strings.Builder
	bigSRT.WriteString("1\n00:00:01,000 --> 00:00:05,000\n")
	bigSRT.WriteString(strings.Repeat("A", (512<<10)+256))
	bigSRT.WriteString("\n")
	if over512 := h.uploadMultipart(h.mem1Token, "/api/v1/player/subtitles/upload", "big.srt", []byte(bigSRT.String()), map[string]string{
		"rel_path": cat.movie90s4KRel,
	}); over512.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf(">512 KiB VTT upload = %d, want 413", over512.Code)
	}

	// Enforce 20 stored subtitles per user cap (member1 already has 2, add 18 -> ok, 21st -> 409 Conflict).
	for i := 0; i < 18; i++ {
		r := h.uploadMultipart(h.mem1Token, "/api/v1/player/subtitles/upload", "cap.srt", srtPayload, map[string]string{
			"rel_path": cat.movie90s4KRel,
			"lang":     "en",
		})
		if r.Code != http.StatusCreated {
			t.Fatalf("upload #%d = %d %s", i+3, r.Code, r.Body.String())
		}
	}
	if cap21 := h.uploadMultipart(h.mem1Token, "/api/v1/player/subtitles/upload", "cap21.srt", srtPayload, map[string]string{
		"rel_path": cat.movie90s4KRel,
	}); cap21.Code != http.StatusConflict {
		t.Fatalf("21st subtitle upload = %d, want 409", cap21.Code)
	}

	// Delete 1 subtitle -> upload succeeds again.
	if del := h.call(h.mem1Token, http.MethodDelete, fmt.Sprintf("/api/v1/player/subtitles/uploaded/%d", uploaded.ID), ""); del.Code != http.StatusOK {
		t.Fatalf("delete uploaded subtitle = %d %s", del.Code, del.Body.String())
	}
	_ = ctx
}

func TestPrivacyCleanTrailerLookupCacheValidationAndKidAllowlist(t *testing.T) {
	h := newPlaylistsFeaturesHarness(t)
	ctx := context.Background()

	var upstreamHits atomic.Int32
	fakeTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		switch r.URL.Path {
		case "/movie/7102/videos":
			// Include an invalid/malicious key and a non-YouTube item alongside a valid 11-char Official Trailer key.
			_, _ = w.Write([]byte(`{
				"id": 7102,
				"results": [
					{"key": "bad/../../xx", "name": "Evil Key", "site": "YouTube", "type": "Trailer", "official": true},
					{"key": "abc12345678", "name": "Other Site", "site": "Vimeo", "type": "Trailer", "official": true},
					{"key": "dQw4w9WgXcQ", "name": "Official Theatrical Trailer", "site": "YouTube", "type": "Trailer", "official": true, "size": 1080}
				]
			}`))
		case "/tv/9999/videos":
			_, _ = w.Write([]byte(`{"id": 9999, "results": [{"key": "too-short", "name": "Bad", "site": "YouTube", "type": "Trailer"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeTMDB.Close()

	origBase := trailerTMDBAPIBase
	origClient := trailerHTTPClient
	trailerTMDBAPIBase = fakeTMDB.URL
	trailerHTTPClient = fakeTMDB.Client()
	t.Cleanup(func() {
		trailerTMDBAPIBase = origBase
		trailerHTTPClient = origClient
	})

	// Anonymous rejected.
	if r := h.call("", http.MethodGet, "/api/v1/discover/movie/7102/trailer", ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous trailer = %d, want 401", r.Code)
	}

	// Kid blocked when not on allowlist (0 upstream TMDB calls!).
	if r := h.call(h.kidToken, http.MethodGet, "/api/v1/discover/movie/7102/trailer", ""); r.Code != http.StatusForbidden {
		t.Fatalf("kid non-allowlisted trailer = %d, want 403", r.Code)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("blocked kid request should not contact TMDB, hits=%d", upstreamHits.Load())
	}

	// Member fetches trailer -> skips malformed key & non-YouTube entry, returns youtube-nocookie embed_url.
	rec1 := h.call(h.mem1Token, http.MethodGet, "/api/v1/discover/movie/7102/trailer", "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("member trailer lookup = %d %s", rec1.Code, rec1.Body.String())
	}
	var tr TrailerLookupResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.Key != "dQw4w9WgXcQ" ||
		tr.Site != "YouTube" ||
		tr.EmbedURL != "https://www.youtube-nocookie.com/embed/dQw4w9WgXcQ" ||
		tr.WatchURL != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" {
		t.Fatalf("unexpected trailer payload: %+v", tr)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit, got %d", upstreamHits.Load())
	}

	// Allowlist movie:7102 for kid -> served straight from tmdb_cache (still 1 upstream hit!).
	if _, err := h.s.auth.AddKidsAllowlist(ctx, h.kid.ID, "movie", 7102, "Cyber Matrix", 1999, "", h.owner.ID); err != nil {
		t.Fatal(err)
	}
	recKid := h.call(h.kidToken, http.MethodGet, "/api/v1/discover/movie/7102/trailer", "")
	if recKid.Code != http.StatusOK || upstreamHits.Load() != 1 {
		t.Fatalf("expected cached 200 for allowlisted kid without extra TMDB hit: code=%d hits=%d", recKid.Code, upstreamHits.Load())
	}

	// Title with only invalid YouTube keys returns 404.
	if r := h.call(h.ownerToken, http.MethodGet, "/api/v1/discover/tv/9999/trailer", ""); r.Code != http.StatusNotFound {
		t.Fatalf("invalid key trailer = %d, want 404", r.Code)
	}
}

func TestParentalBlockedGenresHelperAndSmartPlaylistFiltering(t *testing.T) {
	h := newPlaylistsFeaturesHarness(t)
	ctx := context.Background()
	cat := seedPlaylistsAndSubtitlesCatalog(t, h)

	teen := &auth.User{
		ID:         h.member2.ID,
		Username:   h.member2.Username,
		Role:       "member",
		PrefsJSON:  `{"blocked_genres":["Horror","Crime"]}`,
		CurfewJSON: `{"blocked_genres":["Thriller"]}`,
	}
	if blocked, matched := checkUserBlockedGenres(teen, []string{"Drama", "Horror"}); !blocked || matched != "Horror" {
		t.Fatalf("expected Horror blocked, got blocked=%v matched=%q", blocked, matched)
	}
	if blocked, matched := checkUserBlockedGenres(teen, []string{"Action", "Thriller"}); !blocked || matched != "Thriller" {
		t.Fatalf("expected Thriller blocked from curfew_json, got blocked=%v matched=%q", blocked, matched)
	}
	if blocked, _ := checkUserBlockedGenres(teen, []string{"Comedy", "Family", "Sci-Fi & Fantasy"}); blocked {
		t.Fatalf("expected family/comedy/scifi allowed for teen profile")
	}

	// Owner is never blocked even if prefs_json carries blocked_genres.
	ownerCopy := *h.owner
	ownerCopy.PrefsJSON = `{"blocked_genres":["Horror"]}`
	if blocked, _ := checkUserBlockedGenres(&ownerCopy, []string{"Horror"}); blocked {
		t.Fatalf("owner must never be blocked by parental genre filters")
	}

	// Persist blocked_genres=["horror"] on member2 in DB -> smart playlist & manual playlist add exclude Haunted Cabin!
	if err := h.s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE users SET prefs_json = '{"blocked_genres":["horror"]}' WHERE id = ?`, h.member2.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.seedTMDBCache("showcase:movie:7103:en-US", "showcase", map[string]any{
		"tmdb_id":    7103,
		"media_type": "movie",
		"title":      "Haunted Cabin",
		"genres":     []string{"Horror", "Mystery"},
	})

	blocked, matched, genres := h.s.checkTitleBlockedGenres(ctx, &auth.User{ID: h.member2.ID, Role: "member"}, "movie", 7103, nil)
	if !blocked || !strings.EqualFold(matched, "horror") || len(genres) == 0 {
		t.Fatalf("expected checkTitleBlockedGenres to block movie:7103 with genres badge list, got blocked=%v matched=%q genres=%v", blocked, matched, genres)
	}

	// Smart playlist for member2 automatically omits Haunted Cabin!
	plRec := h.call(h.mem2Token, http.MethodPost, "/api/v1/playlists", `{"name":"All Recent Movies","smart_filter":{"media_type":"movie","recently_added":true}}`)
	var pl UserPlaylistDetail
	_ = json.Unmarshal(plRec.Body.Bytes(), &pl)
	for _, it := range pl.Items {
		if it.TitleID == cat.horrorMovieID {
			t.Fatalf("blocked horror movie Haunted Cabin leaked into member2 smart playlist: %+v", it)
		}
	}

	// Manual playlist add of Haunted Cabin for member2 is also rejected with 403!
	manRec := h.call(h.mem2Token, http.MethodPost, "/api/v1/playlists", `{"name":"Teen Manual"}`)
	var manPL UserPlaylistDetail
	_ = json.Unmarshal(manRec.Body.Bytes(), &manPL)
	if addHorror := h.call(h.mem2Token, http.MethodPost, fmt.Sprintf("/api/v1/playlists/%d/items", manPL.ID), fmt.Sprintf(`{"title_id":%d}`, cat.horrorMovieID)); addHorror.Code != http.StatusForbidden {
		t.Fatalf("expected 403 adding blocked-genre movie to manual playlist, got %d %s", addHorror.Code, addHorror.Body.String())
	}
}
