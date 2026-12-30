package decision_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/vibarr/vibarr/internal/decision"
)

// A live cleanup rule that names only the deleted profile must not be left
// switched on with an empty profile list, because an empty list matches every profile.
func TestForceDeleteOnlyProfilePausesLiveCleanupRule(t *testing.T) {
	dbm := openTestDB(t)
	st := decision.NewStore(dbm)
	ctx := context.Background()

	if _, err := st.Create(ctx, decision.IntentProfile{
		ID:               "scratch-720p",
		Name:             "Scratch 720p",
		PreferredRes:     "720p",
		AllowedRes:       []string{"720p"},
		PreferredSources: []string{"web-dl"},
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO cleanup_rules (name, enabled, dry_run, media_scope, match_profiles_csv, created_at, updated_at) VALUES
			 ('Only scratch', 1, 0, 'both', ' scratch-720p ', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'),
			 ('Scratch and direct', 1, 0, 'both', 'scratch-720p,1080p-direct', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'),
			 ('Every profile', 1, 0, 'both', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		)
		return err
	}); err != nil {
		t.Fatalf("seed cleanup rules: %v", err)
	}

	if _, err := st.Delete(ctx, "scratch-720p", true); err != nil {
		t.Fatalf("force Delete: %v", err)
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

	if got := read("Only scratch"); got.csv != "" || got.enabled != 0 || got.dryRun != 1 {
		t.Fatalf("rule that named only the deleted profile must be switched off and back to dry-run, got %+v", got)
	}
	if got := read("Scratch and direct"); got.csv != "1080p-direct" || got.enabled != 1 || got.dryRun != 0 {
		t.Fatalf("rule with another profile left must stay live on that profile, got %+v", got)
	}
	if got := read("Every profile"); got.csv != "" || got.enabled != 1 || got.dryRun != 0 {
		t.Fatalf("rule that never named the profile must be untouched, got %+v", got)
	}
}
