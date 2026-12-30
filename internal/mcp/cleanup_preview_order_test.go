package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestCleanupPreviewListsFilesAtRiskBeforeProtectedOnes(t *testing.T) {
	ctx := context.Background()
	dbm := openGuardDB(t)
	dir := t.TempDir()
	const old = "2020-01-01T00:00:00Z"
	raw, _ := json.Marshal(dir)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)", string(raw), old); err != nil {
			return err
		}
		for i := 0; i < 153; i++ {
			rel := fmt.Sprintf("Movie %03d.mkv", i)
			if err := os.WriteFile(filepath.Join(dir, rel), []byte("0123456789abcdef"), 0o644); err != nil {
				return err
			}
			pinned := 1
			if i >= 150 {
				pinned = 0
			}
			var id int64
			if err := tx.QueryRow("INSERT INTO titles (media_type, title, year, pinned, created_at, updated_at) VALUES ('movie', ?, 2020, ?, ?, ?) RETURNING id",
				fmt.Sprintf("Movie %03d", i), pinned, old, old).Scan(&id); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 'HD', '1080p', 'Standard', 'available', ?, 16, ?, ?)",
				id, rel, old, old); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	svc := cleanup.NewService(dbm)
	off := false
	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name: "Old movies", MediaScope: "movie", RequireWatched: &off, KeepLastCopy: &off,
	})
	if err != nil {
		t.Fatal(err)
	}

	preview := func(h *Handler) (map[string]any, int) {
		sc := structured(t, callTool(t, h, guardOwner, "cleanup_preview", fmt.Sprintf(`{"rule_id":%d}`, rule.ID)))
		n := 0
		for _, it := range sc["items"].([]any) {
			if it.(map[string]any)["action"] == "would_delete" {
				n++
			}
		}
		return sc, n
	}
	h := NewHandler(Deps{DB: dbm, Cleanup: svc})
	sc, listed := preview(h)
	if listed != 3 {
		t.Fatalf("would_delete items listed = %d, want 3 (run %+v)", listed, sc["run"])
	}
	if sc["truncated"] != true || sc["would_delete_omitted"] != float64(0) {
		t.Fatalf("truncated = %v, would_delete_omitted = %v", sc["truncated"], sc["would_delete_omitted"])
	}

	// More files at risk than the reply can hold: the rest are counted.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE titles SET pinned = 0")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	limit := 120
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{MaxItemsPerRun: &limit}); err != nil {
		t.Fatal(err)
	}
	sc, listed = preview(h)
	if listed != 100 || sc["would_delete_omitted"] != float64(20) {
		t.Fatalf("listed = %d, would_delete_omitted = %v, want 100 and 20", listed, sc["would_delete_omitted"])
	}
}
