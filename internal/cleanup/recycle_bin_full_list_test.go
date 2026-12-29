package cleanup

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
)

func TestRecycleBinListsEveryFile(t *testing.T) {
	dbm, svc, _ := openRecycleBinService(t)
	ctx := context.Background()
	const files = 201
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for i := 1; i <= files; i++ {
			if _, err := tx.Exec(
				`INSERT INTO library_trash (original_rel_path, trash_rel_path, title_id, episode_id, slot_id, media_type, title_name, size_bytes, reason, rule_id, trashed_at, expires_at)
				 VALUES (?, ?, 1, ?, 0, 'tv', 'Long Show', 1, 'cleanup', 0, '2026-01-01T00:00:00Z', '2026-01-08T00:00:00Z')`,
				fmt.Sprintf("TV/Long Show/%d.mkv", i), fmt.Sprintf("%s/%d.mkv", TrashDirName, i), i,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	items, err := svc.ListTrash(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != files {
		t.Fatalf("the recycle bin lists %d files, want %d", len(items), files)
	}
	if oldest := items[len(items)-1].OriginalRelPath; oldest != "TV/Long Show/1.mkv" {
		t.Fatalf("last listed file = %q, want the oldest one", oldest)
	}
}
