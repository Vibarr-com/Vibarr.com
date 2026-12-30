package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestDeleteBlocklistReportsWhatHappened(t *testing.T) {
	ctx := context.Background()
	srv, dbm, _, _ := newWatchIndexTestServer(t)
	var id int64
	if err := dbm.Main.QueryRowContext(ctx,
		"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES ('Bad.Release.2020.1080p-GRP', 'Idx', 'movie', 'failed', ?) RETURNING id",
		time.Now().UTC().Format(time.RFC3339Nano)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	del := func(rowID int64) int {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/blocklist/"+strconv.FormatInt(rowID, 10), nil)
		req.SetPathValue("id", strconv.FormatInt(rowID, 10))
		rec := httptest.NewRecorder()
		srv.handleDeleteBlocklist(rec, req)
		return rec.Code
	}
	rowsLeft := func() int {
		var n int
		if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM release_blocklist WHERE id = ?", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if _, err := dbm.Main.ExecContext(ctx, "CREATE TRIGGER blocklist_delete_fails BEFORE DELETE ON release_blocklist BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END"); err != nil {
		t.Fatal(err)
	}
	if code := del(id); code != http.StatusInternalServerError || rowsLeft() != 1 {
		t.Errorf("failed write: status %d with %d row(s) left, want 500 and the row kept", code, rowsLeft())
	}
	if _, err := dbm.Main.ExecContext(ctx, "DROP TRIGGER blocklist_delete_fails"); err != nil {
		t.Fatal(err)
	}

	if code := del(id + 1000); code != http.StatusNotFound {
		t.Errorf("unknown id: status %d, want 404", code)
	}
	if code := del(id); code != http.StatusOK || rowsLeft() != 0 {
		t.Errorf("delete: status %d with %d row(s) left, want 200 and no row", code, rowsLeft())
	}
	if code := del(id); code != http.StatusNotFound {
		t.Errorf("second delete: status %d, want 404", code)
	}
}
