package decision_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/movies"
)

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func TestValidateProfileRules(t *testing.T) {
	base := decision.IntentProfile{
		ID:               "anime-720p",
		Name:             "Anime 720p Compact",
		Description:      "Fast direct play anime",
		PreferredRes:     "720p",
		AllowedRes:       []string{"720p", "1080p"},
		PreferredSources: []string{"web-dl", "bluray"},
		MaxSizeGB:        4.5,
		HardRejectFlags:  []string{"cam", "ts"},
	}
	clean, err := decision.Validate(base)
	if err != nil {
		t.Fatalf("expected valid profile, got %v", err)
	}
	// Canonical resolution ordering (1080p before 720p) and sample locked on!
	if len(clean.AllowedRes) != 2 || clean.AllowedRes[0] != "1080p" || clean.AllowedRes[1] != "720p" {
		t.Fatalf("expected canonical res order [1080p 720p], got %v", clean.AllowedRes)
	}
	hasSample := false
	for _, f := range clean.HardRejectFlags {
		if f == "sample" {
			hasSample = true
		}
	}
	if !hasSample {
		t.Fatalf("expected sample forced into hard_reject_flags, got %v", clean.HardRejectFlags)
	}

	badCases := []struct {
		name string
		mod  func(*decision.IntentProfile)
	}{
		{"uppercase id", func(p *decision.IntentProfile) { p.ID = "Anime-720p" }},
		{"1 char id", func(p *decision.IntentProfile) { p.ID = "a" }},
		{"double hyphen", func(p *decision.IntentProfile) { p.ID = "a--b" }},
		{"trailing hyphen", func(p *decision.IntentProfile) { p.ID = "anime-" }},
		{"builtin id", func(p *decision.IntentProfile) { p.ID = "1080p-direct" }},
		{"empty name", func(p *decision.IntentProfile) { p.Name = "   " }},
		{"invalid preferred res", func(p *decision.IntentProfile) { p.AllowedRes = nil; p.PreferredRes = "999p" }},
		{"preferred outside allowed", func(p *decision.IntentProfile) { p.PreferredRes = "2160p" }},
		{"cam preferred source", func(p *decision.IntentProfile) { p.PreferredSources = []string{"cam"} }},
		{"nan max size", func(p *decision.IntentProfile) { p.MaxSizeGB = math.NaN() }},
		{"too small max size", func(p *decision.IntentProfile) { p.MaxSizeGB = 0.1 }},
		{"too large max size", func(p *decision.IntentProfile) { p.MaxSizeGB = 999 }},
		{"repack as reject flag", func(p *decision.IntentProfile) { p.HardRejectFlags = []string{"repack"} }},
	}
	for _, tc := range badCases {
		p := base
		tc.mod(&p)
		if _, err := decision.Validate(p); err == nil {
			t.Errorf("case %q: expected validation error", tc.name)
		}
	}
}

func TestStoreCRUDUsageForceDeleteAndScoring(t *testing.T) {
	dbm := openTestDB(t)
	st := decision.NewStore(dbm)
	mov := movies.NewService(dbm)
	ctx := context.Background()

	// Built-ins immutable
	if _, err := st.Update(ctx, "1080p-direct", decision.ProfilePatch{}); !errors.Is(err, decision.ErrBuiltinProfile) {
		t.Fatalf("expected ErrBuiltinProfile on update, got %v", err)
	}
	if _, err := st.Delete(ctx, "1080p-direct", true); !errors.Is(err, decision.ErrBuiltinProfile) {
		t.Fatalf("expected ErrBuiltinProfile on delete, got %v", err)
	}

	// Create 720p-only custom profile
	created, err := st.Create(ctx, decision.IntentProfile{
		ID:               "travel-720p",
		Name:             "Travel 720p",
		PreferredRes:     "720p",
		AllowedRes:       []string{"720p"},
		PreferredSources: []string{"web-dl"},
		MaxSizeGB:        3.0,
		HardRejectFlags:  []string{"cam"},
	})
	if err != nil || created.Builtin {
		t.Fatalf("Create: %+v err=%v", created, err)
	}
	// Duplicate ID -> ErrProfileExists
	if _, err := st.Create(ctx, created); !errors.Is(err, decision.ErrProfileExists) {
		t.Fatalf("expected ErrProfileExists, got %v", err)
	}

	// Custom profile actually affects scoring: rejects 2160p, accepts 720p!
	resolved, ok := decision.Resolve(ctx, dbm, "travel-720p")
	if !ok {
		t.Fatal("Resolve failed for custom profile")
	}
	v4k := decision.Evaluate(decision.Parse("Dune.2021.2160p.WEB-DL.HEVC", 12.0), resolved)
	v720 := decision.Evaluate(decision.Parse("Dune.2021.720p.WEB-DL.HEVC", 1.8), resolved)
	if v4k.Accepted || !v720.Accepted {
		t.Fatalf("expected 4k rejected & 720p accepted: v4k=%v v720=%v", v4k.Accepted, v720.Accepted)
	}

	// Update max_size_gb
	newMax := 6.0
	upd, err := st.Update(ctx, "travel-720p", decision.ProfilePatch{MaxSizeGB: &newMax})
	if err != nil || upd.MaxSizeGB != 6.0 {
		t.Fatalf("Update: %+v err=%v", upd, err)
	}

	// Seed a slot referencing travel-720p -> Delete without force returns ErrProfileInUse with count=1!
	_, err = mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2021,
		Slots: []movies.SlotInput{{Label: "Travel", Profile: "travel-720p"}},
	})
	if err != nil {
		t.Fatalf("AddMovie: %v", err)
	}
	usage, err := st.Delete(ctx, "travel-720p", false)
	if !errors.Is(err, decision.ErrProfileInUse) || usage.Slots != 1 {
		t.Fatalf("expected ErrProfileInUse with slots=1, got usage=%+v err=%v", usage, err)
	}

	// Force delete succeeds, and ResolveOr gracefully falls back to 1080p-direct!
	if _, err := st.Delete(ctx, "travel-720p", true); err != nil {
		t.Fatalf("force Delete: %v", err)
	}
	fb := decision.ResolveOr(ctx, dbm, "travel-720p", "1080p-direct")
	if fb.ID != "1080p-direct" {
		t.Fatalf("expected fallback 1080p-direct, got %q", fb.ID)
	}

	// Sanity check unused sql import guard not needed
	var _ *sql.DB = dbm.Main
}

func TestProfileDeleteCleansOverridesCleanupRulesAndCorruptRows(t *testing.T) {
	dbm := openTestDB(t)
	st := decision.NewStore(dbm)
	ctx := context.Background()

	_, err := st.Create(ctx, decision.IntentProfile{
		ID:               "custom-web",
		Name:             "Custom Web",
		PreferredRes:     "1080p",
		AllowedRes:       []string{"1080p"},
		PreferredSources: []string{"web-dl"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Reference the custom profile in both requests override_rules and cleanup_rules.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('requests', 'override_rules', ?, '2026-01-01T00:00:00Z')
			 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json`,
			`[{"id":"r1","name":"Rule 1","enabled":true,"media_type":"movie","role":"member","profile_id":"custom-web"}]`,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO cleanup_rules (name, enabled, media_scope, match_profiles_csv, created_at, updated_at)
			 VALUES ('Prune Custom', 1, 'movie', 'custom-web,1080p-direct', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		)
		return err
	}); err != nil {
		t.Fatalf("seed references: %v", err)
	}

	// Non-forced delete must count both override_rules and cleanup_rules and refuse deletion.
	usage, err := st.Delete(ctx, "custom-web", false)
	if !errors.Is(err, decision.ErrProfileInUse) {
		t.Fatalf("expected ErrProfileInUse, got err=%v usage=%+v", err, usage)
	}
	if usage.OverrideRules != 1 || usage.CleanupRules != 1 {
		t.Fatalf("expected override_rules=1 cleanup_rules=1, got %+v", usage)
	}

	// Forced delete must scrub both cleanup_rules.match_profiles_csv and requests/override_rules.
	if _, err := st.Delete(ctx, "custom-web", true); err != nil {
		t.Fatalf("force Delete: %v", err)
	}
	var csv string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT match_profiles_csv FROM cleanup_rules WHERE name = 'Prune Custom'").Scan(&csv); err != nil {
		t.Fatalf("query cleanup_rules: %v", err)
	}
	if csv != "1080p-direct" {
		t.Fatalf("expected cleanup_rules csv scrubbed to 1080p-direct, got %q", csv)
	}
	var rawOverrides string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'requests' AND key = 'override_rules'").Scan(&rawOverrides); err != nil {
		t.Fatalf("query override_rules: %v", err)
	}
	var rules []map[string]any
	if err := json.Unmarshal([]byte(rawOverrides), &rules); err != nil || len(rules) != 1 {
		t.Fatalf("parse updated override_rules: %v %s", err, rawOverrides)
	}
	if _, exists := rules[0]["profile_id"]; exists {
		t.Fatalf("expected deleted profile_id removed from override rule, got %+v", rules[0])
	}

	// Corrupt custom profile row can still be deleted cleanly.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, 'corrupt-prof', '{invalid-json', '2026-01-01T00:00:00Z')`,
			decision.ProfilesNamespace,
		)
		return err
	}); err != nil {
		t.Fatalf("insert corrupt row: %v", err)
	}
	if _, err := st.Delete(ctx, "corrupt-prof", false); err != nil {
		t.Fatalf("expected corrupt custom profile to delete cleanly, got %v", err)
	}

	// ResolveOrStrict must surface database errors instead of silently falling back to "any".
	closedDB := openTestDB(t)
	_ = closedDB.Close()
	if _, err := decision.ResolveOrStrict(ctx, closedDB, "custom-missing", "any"); err == nil {
		t.Fatalf("expected ResolveOrStrict to return error on closed DB")
	} else if strings.TrimSpace(err.Error()) == "" {
		t.Fatalf("expected non-empty error message")
	}
}
