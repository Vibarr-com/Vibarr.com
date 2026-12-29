package decision_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

// Force-deleting a profile moves its library items to "any". A live cleanup rule
// that lists "any" never covered those items, so it must drop back to dry-run
// instead of starting to delete them.
func TestForceDeleteProfileWithItemsPausesLiveRulesOnDefaultProfile(t *testing.T) {
	dbm := openTestDB(t)
	st := decision.NewStore(dbm)
	ctx := context.Background()
	ts := "2026-01-01T00:00:00Z"

	for _, id := range []string{"keep-forever", "unused-one"} {
		if _, err := st.Create(ctx, decision.IntentProfile{
			ID:               id,
			Name:             id,
			PreferredRes:     "2160p",
			AllowedRes:       []string{"2160p"},
			PreferredSources: []string{"web-dl"},
		}); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var titleID int64
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('movie', 'Example', 2025, ?, ?) RETURNING id`,
			ts, ts,
		).Scan(&titleID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO slots (title_id, label, profile, status, created_at, updated_at) VALUES (?, '4K', 'keep-forever', 'available', ?, ?)`,
			titleID, ts, ts,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO cleanup_rules (name, enabled, dry_run, media_scope, match_profiles_csv, created_at, updated_at) VALUES
			 ('Live any', 1, 0, 'both', '1080p-direct, Any', ?, ?),
			 ('Live other', 1, 0, 'both', '1080p-direct', ?, ?)`,
			ts, ts, ts, ts,
		)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	type state struct {
		csv             string
		enabled, dryRun int
	}
	read := func(name string) state {
		t.Helper()
		var s state
		if err := dbm.Main.QueryRowContext(ctx,
			"SELECT match_profiles_csv, enabled, dry_run FROM cleanup_rules WHERE name = ?", name,
		).Scan(&s.csv, &s.enabled, &s.dryRun); err != nil {
			t.Fatalf("read rule %q: %v", name, err)
		}
		return s
	}

	// A profile with nothing on it moves nothing, so no rule changes.
	if _, err := st.Delete(ctx, "unused-one", true); err != nil {
		t.Fatalf("force Delete unused: %v", err)
	}
	if got := read("Live any"); got.dryRun != 0 {
		t.Fatalf("deleting an unused profile must not touch cleanup rules, got %+v", got)
	}

	usage, err := st.Delete(ctx, "keep-forever", true)
	if err != nil {
		t.Fatalf("force Delete: %v", err)
	}
	if got := read("Live any"); got.dryRun != 1 || got.csv != "1080p-direct, Any" {
		t.Fatalf("live rule listing the default profile must go back to dry-run with its list intact, got %+v", got)
	}
	if got := read("Live other"); got.dryRun != 0 || got.enabled != 1 {
		t.Fatalf("rule that does not list the default profile must stay live, got %+v", got)
	}
	if usage.CleanupRulesPaused != 1 {
		t.Fatalf("CleanupRulesPaused = %d, want 1", usage.CleanupRulesPaused)
	}
}
