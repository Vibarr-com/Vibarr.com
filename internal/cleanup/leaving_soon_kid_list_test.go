package cleanup_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"
)

func TestLeavingSoonListForKidsDoesNotBlockOtherReads(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	kid := seedUser(t, dbm, "kid1", "kid")
	created := now.Format(time.RFC3339)
	allowed, _ := seedMovieSlot(t, dbm, mediaDir, "Allowed", "Allowed.mkv", "1080p", "1080p-direct", 1, false, created)
	hidden, _ := seedMovieSlot(t, dbm, mediaDir, "Hidden", "Hidden.mkv", "1080p", "1080p-direct", 2, false, created)
	if err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		for title, id := range map[string]int64{"Allowed": allowed, "Hidden": hidden} {
			if _, err := tx.Exec(`INSERT INTO cleanup_leaving_soon (rule_id, kind, item_id, title_id, rel_path, title_name, first_flagged_at, delete_after_at, updated_at)
				VALUES (1, 'slot', ?, ?, ?, ?, '2026-12-11T12:00:00Z', '2026-12-18T12:00:00Z', '2026-12-11T12:00:00Z')`, id, id, title+".mkv", title); err != nil {
				return err
			}
		}
		_, err := tx.Exec("INSERT INTO kids_title_allowlist (kid_user_id, title_id, created_at) VALUES (?, ?, '2026-12-11T12:00:00Z')", kid, allowed)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for c := 0; c < 4; c++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				items, err := svc.ListLeavingSoon(ctx, kid)
				if err != nil {
					t.Errorf("list for a kid profile: %v", err)
					return
				}
				if len(items) != 1 || items[0].TitleName != "Allowed" {
					t.Errorf("kid profile sees %+v, want only the allowed title", items)
					return
				}
			}
		}()
	}
	wg.Wait()
}
