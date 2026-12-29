package decision

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestForceDeleteProfileReassignsDependentRowsToDefault(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	store := NewStore(dbm)
	created, err := store.Create(ctx, IntentProfile{
		ID:           "custom-cinema",
		Name:         "Custom Cinema",
		Description:  "Test custom profile",
		PreferredRes: "2160p",
		AllowedRes:   []string{"2160p", "1080p"},
		MaxSizeGB:    45,
	})
	if err != nil {
		t.Fatalf("Create profile: %v", err)
	}

	ts := "2026-01-01T00:00:00Z"
	var slotID, eventTitleID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var titleID int64
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Example', 2025, ?, ?) RETURNING id`,
			ts, ts,
		).Scan(&titleID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO slots (title_id, label, profile, status, created_at, updated_at) VALUES (?, '4K', ?, 'missing', ?, ?) RETURNING id`,
			titleID, created.ID, ts, ts,
		).Scan(&slotID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('event', 'Main Event', 2026, ?, ?) RETURNING id`,
			ts, ts,
		).Scan(&eventTitleID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sports_events (title_id, sport, league, event_date, profile_id, status) VALUES (?, 'mma', 'UFC', '2026-05-01', ?, 'upcoming')`,
			eventTitleID, created.ID,
		); err != nil {
			return err
		}
		raw, _ := json.Marshal(created.ID)
		_, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('requests', 'default_movie_profile', ?, ?)`,
			string(raw), ts,
		)
		return err
	}); err != nil {
		t.Fatalf("seed references: %v", err)
	}

	if _, err := store.Delete(ctx, created.ID, true); err != nil {
		t.Fatalf("force Delete: %v", err)
	}

	var slotProf, eventProf, reqDefRaw string
	if err := dbm.Main.QueryRowContext(ctx, `SELECT profile FROM slots WHERE id = ?`, slotID).Scan(&slotProf); err != nil {
		t.Fatal(err)
	}
	if slotProf != DefaultProfileID {
		t.Fatalf("slot profile after force delete = %q, want %s", slotProf, DefaultProfileID)
	}
	if err := dbm.Main.QueryRowContext(ctx, `SELECT profile_id FROM sports_events WHERE title_id = ?`, eventTitleID).Scan(&eventProf); err != nil {
		t.Fatal(err)
	}
	if eventProf != DefaultProfileID {
		t.Fatalf("sports_event profile_id after force delete = %q, want %s", eventProf, DefaultProfileID)
	}
	if err := dbm.Main.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE namespace='requests' AND key='default_movie_profile'`).Scan(&reqDefRaw); err != nil {
		t.Fatal(err)
	}
	var reqDef string
	_ = json.Unmarshal([]byte(reqDefRaw), &reqDef)
	if reqDef != DefaultProfileID {
		t.Fatalf("requests default_movie_profile after force delete = %q, want %s", reqDef, DefaultProfileID)
	}
}
