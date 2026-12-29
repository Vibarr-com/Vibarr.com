package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/requests"
)

func seedHealthMovie(t *testing.T, e *mediaHealthTestEnv, title, rel string) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	var tid, sid int64
	if err := e.s.db.Main.QueryRowContext(ctx,
		`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at)
		 VALUES ('movie', ?, 2024, 0, ?, ?) RETURNING id`,
		title, now, now,
	).Scan(&tid); err != nil {
		t.Fatal(err)
	}
	if err := e.s.db.Main.QueryRowContext(ctx,
		`INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, last_searched_at, created_at, updated_at)
		 VALUES (?, 'Primary', 'any', 'available', ?, 1048576, ?, ?, ?) RETURNING id`,
		tid, rel, now, now, now,
	).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	return tid, sid
}

// An issue filed against one movie with another movie's file path must only ever act on the
// movie it names.
func TestReplaceIssueIgnoresPathOfAnotherTitle(t *testing.T) {
	e := newMediaHealthTestEnv(t)
	ctx := context.Background()
	titleA, slotA := seedHealthMovie(t, e, "First Film", "Movies/First Film/First.mkv")
	titleB, slotB := seedHealthMovie(t, e, "Second Film", "Movies/Second Film/Second.mkv")

	issue, err := e.s.requests.CreateIssue(ctx, e.memberID, "alice", requests.CreateIssueInput{
		MediaType: "movie",
		TitleID:   titleA,
		RelPath:   "Movies/Second Film/Second.mkv",
		TitleName: "First Film",
		Category:  "playback",
	})
	if err != nil {
		t.Fatal(err)
	}

	_, gotTitle, gotSlot, _, gotRel, _ := e.s.lookupIssueFileAndTarget(ctx, issue)
	if gotTitle != titleA || gotSlot != slotA {
		t.Errorf("target = title %d slot %d, want title %d slot %d", gotTitle, gotSlot, titleA, slotA)
	}
	if gotRel != "Movies/First Film/First.mkv" {
		t.Errorf("target file = %q, want the named movie's own file", gotRel)
	}

	rec := e.do(http.MethodPost, fmt.Sprintf("/api/v1/issues/%d/replace", issue.ID), "", e.owner)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST replace = %d: %s", rec.Code, rec.Body.String())
	}
	var monitored int
	var searched string
	if err := e.s.db.Main.QueryRowContext(ctx,
		`SELECT t.monitored, COALESCE(s.last_searched_at, '') FROM titles t JOIN slots s ON s.title_id = t.id WHERE t.id = ? AND s.id = ?`,
		titleB, slotB).Scan(&monitored, &searched); err != nil {
		t.Fatal(err)
	}
	if monitored != 0 || searched == "" {
		t.Errorf("the other movie was touched: monitored=%d last_searched_at=%q", monitored, searched)
	}
}

// A path-only issue (no title given) still resolves to the file's own title.
func TestReplaceIssueResolvesPathOnlyIssue(t *testing.T) {
	e := newMediaHealthTestEnv(t)
	ctx := context.Background()
	titleB, slotB := seedHealthMovie(t, e, "Second Film", "Movies/Second Film/Second.mkv")
	_, gotTitle, gotSlot, _, gotRel, _ := e.s.lookupIssueFileAndTarget(ctx, requests.MediaIssue{
		MediaType: "movie",
		RelPath:   "Movies/Second Film/Second.mkv",
	})
	if gotTitle != titleB || gotSlot != slotB || gotRel != "Movies/Second Film/Second.mkv" {
		t.Errorf("target = title %d slot %d file %q", gotTitle, gotSlot, gotRel)
	}
}

// A movie with two versions: the issue acts on the version whose file was reported.
func TestReplaceIssueTargetsReportedVersion(t *testing.T) {
	e := newMediaHealthTestEnv(t)
	ctx := context.Background()
	title, _ := seedHealthMovie(t, e, "Two Versions", "Movies/Two Versions/HD.mkv")
	now := time.Now().UTC().Format(time.RFC3339)
	var second int64
	if err := e.s.db.Main.QueryRowContext(ctx,
		`INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, created_at, updated_at)
		 VALUES (?, '4K', 'any', 'available', 'Movies/Two Versions/4K.mkv', 1048576, ?, ?) RETURNING id`,
		title, now, now,
	).Scan(&second); err != nil {
		t.Fatal(err)
	}
	_, _, gotSlot, _, gotRel, _ := e.s.lookupIssueFileAndTarget(ctx, requests.MediaIssue{
		MediaType: "movie", TitleID: title, RelPath: "Movies/Two Versions/4K.mkv",
	})
	if gotSlot != second || gotRel != "Movies/Two Versions/4K.mkv" {
		t.Errorf("target = slot %d file %q, want slot %d", gotSlot, gotRel, second)
	}
}

// A movie that was removed and added again has a new entry; an older issue still finds it by its file.
func TestReplaceIssueFindsTitleAddedAgain(t *testing.T) {
	e := newMediaHealthTestEnv(t)
	ctx := context.Background()
	title, slot := seedHealthMovie(t, e, "Added Again", "Movies/Added Again/Film.mkv")
	_, gotTitle, gotSlot, _, gotRel, _ := e.s.lookupIssueFileAndTarget(ctx, requests.MediaIssue{
		MediaType: "movie", TitleID: title + 100, RelPath: "Movies/Added Again/Film.mkv",
	})
	if gotTitle != title || gotSlot != slot || gotRel != "Movies/Added Again/Film.mkv" {
		t.Errorf("target = title %d slot %d file %q, want title %d slot %d", gotTitle, gotSlot, gotRel, title, slot)
	}
}
