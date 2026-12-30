package mcp

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestScannerScanFindsNewFilesBehindImportedOnes(t *testing.T) {
	ctx := context.Background()
	dbm := openGuardDB(t)
	mainDir, secondDir := t.TempDir(), t.TempDir()
	write := func(dir, rel string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, rel), []byte("not really a movie"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const now = "2026-01-01T00:00:00Z"
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Known', 2020, ?, ?) RETURNING id", now, now).Scan(&id); err != nil {
			return err
		}
		for i := 0; i < 250; i++ {
			rel := fmt.Sprintf("a%03d.mkv", i)
			write(mainDir, rel)
			if _, err := tx.Exec("INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, ?, '1080p', 'Standard', 'available', ?, 18, ?, ?)",
				id, rel, rel, now, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	write(mainDir, "z.mkv")
	write(secondDir, "new.mkv")

	h := NewHandler(Deps{
		DB: dbm,
		LibraryRoots: func(context.Context) []LibraryRoot {
			return []LibraryRoot{
				{ID: "main", Label: "Main", Path: mainDir, IsMain: true},
				{ID: "second", Label: "Second", Path: secondDir},
			}
		},
	})
	scan := func(args string) (map[string]any, []string) {
		sc := structured(t, callTool(t, h, guardOwner, "scanner_scan", args))
		var got []string
		for _, c := range sc["candidates"].([]any) {
			m := c.(map[string]any)
			rel, _ := m["rel_path"].(map[string]any)
			got = append(got, fmt.Sprintf("%v:%v", m["root_id"], rel["untrusted_text"]))
		}
		return sc, got
	}

	sc, got := scan(`{}`)
	if fmt.Sprint(got) != "[main:z.mkv second:new.mkv]" {
		t.Fatalf("candidates (%d) = %v, want only the two new files", len(got), got)
	}
	if sc["candidates_truncated"] != false {
		t.Fatalf("candidates_truncated = %v, want false", sc["candidates_truncated"])
	}

	// The list is capped, but every folder is still counted and the cut is reported.
	for i := 0; i < 120; i++ {
		write(mainDir, fmt.Sprintf("n%03d.mkv", i))
	}
	sc, got = scan(`{}`)
	if len(got) != 100 || sc["candidates_truncated"] != true {
		t.Fatalf("listed = %d, candidates_truncated = %v, want 100 and true", len(got), sc["candidates_truncated"])
	}
	roots := sc["roots"].([]any)
	if a, b := roots[0].(map[string]any)["candidates"], roots[1].(map[string]any)["candidates"]; a != float64(121) || b != float64(1) {
		t.Fatalf("new files per folder = %v and %v, want 121 and 1", a, b)
	}
	if sc, got = scan(`{"max_files":5}`); len(got) != 5 || sc["candidates_truncated"] != true {
		t.Fatalf("max_files 5 listed %d, candidates_truncated = %v", len(got), sc["candidates_truncated"])
	}
}
