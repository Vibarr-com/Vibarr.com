package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestCreateIssueRejectsPathOfAnotherTitle(t *testing.T) {
	e := newMediaHealthTestEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	seed := func(title, rel string) int64 {
		var tid int64
		if err := e.s.db.Main.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, title, year, monitored, created_at, updated_at)
			 VALUES ('movie', ?, 2024, 0, ?, ?) RETURNING id`, title, now, now).Scan(&tid); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.db.Main.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, profile, status, file_path, file_size_bytes, created_at, updated_at)
			 VALUES (?, 'Primary', 'any', 'available', ?, 1024, ?, ?)`, tid, rel, now, now); err != nil {
			t.Fatal(err)
		}
		return tid
	}
	a := seed("Alpha", "Movies/Alpha (2024)/Alpha.mkv")
	b := seed("Bravo", "Movies/Bravo (2024)/Bravo.mkv")

	body := fmt.Sprintf(`{"media_type":"movie","title_id":%d,"rel_path":"Movies/Bravo (2024)/Bravo.mkv","category":"playback"}`, a)
	if rec := e.do(http.MethodPost, "/api/v1/issues", body, e.member); rec.Code != http.StatusBadRequest {
		t.Fatalf("title A with B's file = %d %s, want 400", rec.Code, rec.Body.String())
	}

	// A path alone is tied to the title that owns it, whatever name was typed.
	rec := e.do(http.MethodPost, "/api/v1/issues",
		`{"media_type":"movie","title_name":"Alpha","rel_path":"/Movies/Bravo (2024)/Bravo.mkv","category":"playback"}`, e.member)
	if rec.Code != http.StatusCreated {
		t.Fatalf("path only = %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		TitleID   int64  `json:"title_id"`
		TitleName string `json:"title_name"`
		RelPath   string `json:"rel_path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.TitleID != b || got.TitleName != "Bravo" {
		t.Fatalf("path-only issue = %+v, want title %d Bravo", got, b)
	}

	// The title's own file, and a file name that is not in the library, are both accepted.
	for _, rel := range []string{"Movies/Alpha (2024)/Alpha.mkv", "Alpha.2024.stream.mkv"} {
		body = fmt.Sprintf(`{"media_type":"movie","title_id":%d,"rel_path":%q,"category":"playback"}`, a, rel)
		rec = e.do(http.MethodPost, "/api/v1/issues", body, e.member)
		if rec.Code != http.StatusCreated {
			t.Fatalf("path %q = %d %s", rel, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.TitleID != a || got.RelPath != rel {
			t.Fatalf("path %q issue = %+v", rel, got)
		}
	}
}
