package api_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// When the files were already moved to the recycle bin and removing the title then fails, the
// answer must say where the files went.
func TestDeleteMovieWithFilesSaysFilesMovedWhenTitleDeleteFails(t *testing.T) {
	dbm, ts := newSetupTestServer(t)
	h := newAccountHouseholdOn(t, ts)
	mediaDir := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if st, body := h.do(h.owner, "PATCH", "/api/v1/settings", fmt.Sprintf(`{"media_dir":%q}`, mediaDir)); st != http.StatusOK {
		t.Fatalf("set media_dir: %d %s", st, body)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rel := "Movies/Sintel (2010)/Sintel (2010).mkv"
	full := filepath.Join(mediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Sintel', 2010, ?, ?) RETURNING id", now, now).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'available', ?, 16, ?, ?)", id, rel, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.Exec("CREATE TRIGGER title_delete_fails BEFORE DELETE ON titles BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END"); err != nil {
		t.Fatal(err)
	}
	st, body := h.do(h.owner, "DELETE", fmt.Sprintf("/api/v1/movies/%d?delete_files=true", id), "")
	if _, err := os.Stat(full); err == nil {
		t.Fatalf("the file was expected to be moved to the recycle bin before the title delete failed: %d %s", st, body)
	}
	if st != http.StatusInternalServerError {
		t.Fatalf("a failed title delete must answer 500, got %d %s", st, body)
	}
	if !strings.Contains(body, `"title_delete_failed"`) || !strings.Contains(strings.ToLower(body), "recycle bin") || !strings.Contains(body, `"moved":1`) {
		t.Fatalf("the answer does not say the files are in the recycle bin: %s", body)
	}

	if _, err := dbm.Main.Exec("DROP TRIGGER title_delete_fails"); err != nil {
		t.Fatal(err)
	}
	if st, body := h.do(h.owner, "DELETE", fmt.Sprintf("/api/v1/movies/%d?delete_files=true", id), ""); st != http.StatusOK {
		t.Fatalf("deleting again must finish the job: %d %s", st, body)
	}
}
