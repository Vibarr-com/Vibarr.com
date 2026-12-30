package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
)

func TestDeleteTitleWithItsFilesIsOwnerOnlyOptInAndStaysInTheLibrary(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 0, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	h := newAccountHouseholdOn(t, ts)

	mediaDir := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if st, body := h.do(h.owner, "PATCH", "/api/v1/settings", fmt.Sprintf(`{"media_dir":%q}`, mediaDir)); st != http.StatusOK {
		t.Fatalf("set media_dir: %d %s", st, body)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	seed := func(kind, name, rel string) (int64, string) {
		full := filepath.Join(mediaDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte("0123456789abcdef"), 0o644); err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
			if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES (?, ?, 2010, ?, ?) RETURNING id", kind, name, now, now).Scan(&id); err != nil {
				return err
			}
			if kind == "tv" {
				_, err := tx.Exec("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, 1, 'available', ?, 16, ?, ?)", id, rel, now, now)
				return err
			}
			_, err := tx.Exec("INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'available', ?, 16, ?, ?)", id, rel, now, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id, full
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	titleExists := func(id int64) bool {
		var n int
		_ = dbm.Main.QueryRow("SELECT COUNT(*) FROM titles WHERE id = ?", id).Scan(&n)
		return n == 1
	}

	movie, movieFile := seed("movie", "Sintel", "Movies/Sintel (2010)/Sintel (2010).mkv")
	for name, c := range map[string]*http.Cookie{"member": h.member, "kid": h.kid, "anonymous": nil} {
		st, _ := h.do(c, "DELETE", fmt.Sprintf("/api/v1/movies/%d?delete_files=true", movie), "")
		if st != http.StatusForbidden && st != http.StatusUnauthorized {
			t.Fatalf("%s delete with files = %d, want 401/403", name, st)
		}
		if !exists(movieFile) || !titleExists(movie) {
			t.Fatalf("%s request touched the title or its file", name)
		}
	}

	plain, plainFile := seed("movie", "Plain", "Movies/Plain (2010)/Plain (2010).mkv")
	if st, body := h.do(h.owner, "DELETE", fmt.Sprintf("/api/v1/movies/%d", plain), ""); st != http.StatusOK {
		t.Fatalf("plain delete: %d %s", st, body)
	}
	if !exists(plainFile) {
		t.Fatal("a plain delete must keep the files on disk")
	}

	st, body := h.do(h.owner, "DELETE", fmt.Sprintf("/api/v1/movies/%d?delete_files=true", movie), "")
	if st != http.StatusOK {
		t.Fatalf("owner delete with files: %d %s", st, body)
	}
	var out struct {
		Deleted bool `json:"deleted"`
		Files   struct {
			Moved int `json:"moved"`
		} `json:"files"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	if !out.Deleted || out.Files.Moved != 1 || exists(movieFile) || titleExists(movie) {
		t.Fatalf("owner delete with files: %s (file still there: %v)", body, exists(movieFile))
	}
	if entries, _ := os.ReadDir(filepath.Join(mediaDir, ".vibarr-trash")); len(entries) != 1 {
		t.Fatalf("the file must go to the recycle bin, found %d entries", len(entries))
	}

	show, showFile := seed("tv", "Show", "TV/Show/Season 01/Show - S01E01.mkv")
	if st, _ := h.do(h.owner, "DELETE", fmt.Sprintf("/api/v1/movies/%d?delete_files=true", show), ""); st != http.StatusNotFound || !exists(showFile) {
		t.Fatalf("a series id on the movie route = %d and must not touch its files", st)
	}
	outside := t.TempDir()
	secret := filepath.Join(outside, "keep.mkv")
	_ = os.WriteFile(secret, []byte("keep"), 0o644)
	if err := os.Symlink(outside, filepath.Join(mediaDir, "Linked")); err != nil {
		t.Skip("symlinks unavailable")
	}
	_ = dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, 2, 'available', 'Linked/keep.mkv', 4, ?, ?)", show, now, now)
		return err
	})
	st, body = h.do(h.owner, "DELETE", fmt.Sprintf("/api/v1/tv/%d?delete_files=true", show), "")
	if st != http.StatusConflict {
		t.Fatalf("a file outside the library must block the delete: %d %s", st, body)
	}
	if !titleExists(show) || !exists(showFile) || !exists(secret) {
		t.Fatal("a refused delete must leave the series and every file in place")
	}
}
