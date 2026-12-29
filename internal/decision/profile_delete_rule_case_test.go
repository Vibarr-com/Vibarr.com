package decision

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestStripProfileFromCSVIgnoresLetterCase(t *testing.T) {
	got, changed := stripProfileFromCSV("MyProf, any", "myprof")
	if got != "any" || !changed {
		t.Fatalf("stripProfileFromCSV = (%q, %v), want (any, true)", got, changed)
	}
}

// Cleanup matches profile names without regard to letter case, so a rule that
// spells the deleted profile differently must be cleaned up the same way.
func TestForceDeletePausesCleanupRuleNamingProfileInOtherCase(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	store := NewStore(dbm)
	if _, err := store.Create(ctx, IntentProfile{
		ID:           "myprof",
		Name:         "My profile",
		PreferredRes: "1080p",
		AllowedRes:   []string{"1080p"},
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	ts := "2026-01-01T00:00:00Z"
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO cleanup_rules (name, enabled, dry_run, media_scope, match_profiles_csv, created_at, updated_at)
			 VALUES ('Mixed case', 1, 0, 'both', 'MyProf', ?, ?)`, ts, ts)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := store.Delete(ctx, "myprof", true); err != nil {
		t.Fatalf("force Delete: %v", err)
	}

	var csv string
	var enabled, dryRun int
	if err := dbm.Main.QueryRowContext(ctx,
		"SELECT match_profiles_csv, enabled, dry_run FROM cleanup_rules WHERE name = 'Mixed case'",
	).Scan(&csv, &enabled, &dryRun); err != nil {
		t.Fatal(err)
	}
	if csv != "" || enabled != 0 || dryRun != 1 {
		t.Fatalf("rule must lose the deleted profile and be paused, got csv=%q enabled=%d dry_run=%d", csv, enabled, dryRun)
	}
}
